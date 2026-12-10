package server

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/queelius/ntmux/internal/config"
	"github.com/queelius/ntmux/internal/meta"
	"github.com/queelius/ntmux/internal/tmux"
)

func newAssetTestServer(t *testing.T) *Server {
	t.Helper()
	cfg := config.Default()
	client := tmux.NewClient(cfg, nil)
	client.Meta = meta.Open(filepath.Join(t.TempDir(), "meta.json"))
	return New(cfg, client)
}

func TestAcceptsGzip(t *testing.T) {
	cases := map[string]bool{
		"":                      false,
		"gzip":                  true,
		"gzip, deflate, br":     true,
		"br;q=1.0, gzip;q=0.8":  true,
		"gzip;q=0":              false,
		"GZIP":                  true,
		"x-gzip":                true,
		"*":                     true,
		"*;q=0":                 false,
		"identity":              false,
		"*, gzip;q=0":           false, // explicit gzip entry wins over wildcard
		"deflate, *;q=0.1":      true,
		"gzip ; q=0.000, *;q=1": false,
	}
	for header, want := range cases {
		if got := acceptsGzip(header); got != want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", header, got, want)
		}
	}
}

func TestETagMatches(t *testing.T) {
	const etag = `"abc123"`
	for header, want := range map[string]bool{
		`"abc123"`:             true,
		`W/"abc123"`:           true,
		`"zzz", "abc123"`:      true,
		`*`:                    true,
		`"zzz"`:                false,
		`"abc1234", W/"other"`: false,
	} {
		if got := etagMatches(header, etag); got != want {
			t.Errorf("etagMatches(%q) = %v, want %v", header, got, want)
		}
	}
}

func TestLastLines(t *testing.T) {
	in := "a\nb\nc\nd\n"
	for n, want := range map[int]string{0: "", 1: "d\n", 2: "c\nd\n", 4: in, 10: in} {
		if got := lastLines(in, n); got != want {
			t.Errorf("lastLines(%d) = %q, want %q", n, got, want)
		}
	}
	if got := lastLines("x\ny", 1); got != "y\n" {
		t.Errorf("lastLines without trailing newline = %q", got)
	}
}

func TestLoadAssetsVersionsIndexAndDropsCDN(t *testing.T) {
	set, err := loadAssets(webFS)
	if err != nil {
		t.Fatal(err)
	}
	if len(set.version) != 12 {
		t.Fatalf("unexpected version %q", set.version)
	}
	idx := string(set.index.body)
	if strings.Contains(idx, assetVersionToken) {
		t.Fatal("version token not substituted in index.html")
	}
	if strings.Contains(idx, "cdn.jsdelivr.net") || strings.Contains(idx, "unpkg.com") {
		t.Fatal("index.html still loads from a third-party CDN")
	}
	if !strings.Contains(idx, "/static/"+set.version+"/vendor/xterm.js") {
		t.Fatal("index.html does not reference versioned vendored xterm.js")
	}
	// Every versioned asset URL in index.html must resolve to an embedded asset.
	prefix := "/static/" + set.version + "/"
	for rest := idx; ; {
		i := strings.Index(rest, prefix)
		if i < 0 {
			break
		}
		rest = rest[i+len(prefix):]
		end := strings.IndexAny(rest, `"'`)
		if end == 0 {
			continue // the bare base URL (ASSET_BASE in JS), not a file
		}
		if _, ok := set.static[rest[:end]]; !ok {
			t.Errorf("index.html references missing asset %q", rest[:end])
		}
	}
	// KaTeX CSS resolves fonts relative to itself; they must be embedded too.
	if a := set.static["vendor/fonts/KaTeX_Main-Regular.woff2"]; a == nil {
		t.Fatal("KaTeX fonts not embedded")
	} else if a.gz != nil {
		t.Error("woff2 is already compressed and should not be gzipped")
	}
	if set.static["vendor/xterm.js"].gz == nil {
		t.Error("xterm.js should have a gzip variant")
	}
}

func TestStaticAssetServing(t *testing.T) {
	srv := newAssetTestServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	// Use a transport that does not transparently decompress, to see raw encoding.
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}

	get := func(path string, hdr map[string]string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest("GET", ts.URL+path, nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	// Index: gzip when accepted, revalidated every load.
	res := get("/", map[string]string{"Accept-Encoding": "gzip"})
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip index, got %q", res.Header.Get("Content-Encoding"))
	}
	if res.Header.Get("Cache-Control") != cacheRevalidate {
		t.Fatalf("index Cache-Control = %q", res.Header.Get("Cache-Control"))
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := io.ReadAll(zr)
	if !bytes.Equal(plain, srv.assets.index.body) {
		t.Fatal("gzip index does not decompress to the original")
	}
	etag := res.Header.Get("ETag")

	// Index without gzip support is served plain.
	res = get("/", nil)
	plain2, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.Header.Get("Content-Encoding") != "" || !bytes.Equal(plain2, srv.assets.index.body) {
		t.Fatal("expected identity-encoded index without Accept-Encoding")
	}

	// Conditional request returns 304 with no body.
	res = get("/", map[string]string{"If-None-Match": etag})
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusNotModified || len(body) != 0 {
		t.Fatalf("expected empty 304, got %d (%d bytes)", res.StatusCode, len(body))
	}

	// Current-version static asset is immutable; a stale version is still served but revalidated.
	res = get("/static/"+srv.assets.version+"/vendor/xterm.js", nil)
	res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Cache-Control") != cacheImmutable {
		t.Fatalf("versioned asset: %d %q", res.StatusCode, res.Header.Get("Cache-Control"))
	}
	if ct := res.Header.Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Fatalf("xterm.js Content-Type = %q", ct)
	}
	res = get("/static/oldversion/vendor/xterm.js", nil)
	res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Cache-Control") != cacheRevalidate {
		t.Fatalf("stale-version asset: %d %q", res.StatusCode, res.Header.Get("Cache-Control"))
	}

	res = get("/static/"+srv.assets.version+"/vendor/fonts/KaTeX_Main-Regular.woff2", map[string]string{"Accept-Encoding": "gzip"})
	res.Body.Close()
	if res.Header.Get("Content-Encoding") != "" || res.Header.Get("Content-Type") != "font/woff2" {
		t.Fatalf("woff2: encoding %q type %q", res.Header.Get("Content-Encoding"), res.Header.Get("Content-Type"))
	}

	for _, p := range []string{"/static/" + srv.assets.version + "/nope.js", "/static/" + srv.assets.version + "/index.html"} {
		res = get(p, nil)
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Fatalf("%s: expected 404, got %d", p, res.StatusCode)
		}
	}

	// Legacy /reader.js keeps working.
	res = get("/reader.js", nil)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("/reader.js: %d", res.StatusCode)
	}
}

func TestSPAViewRoutes(t *testing.T) {
	srv := newAssetTestServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	for _, p := range []string{"/", "/s/demo", "/s/train@gpu01", "/split", "/grid", "/dashboard"} {
		res, err := http.Get(ts.URL + p)
		if err != nil {
			t.Fatalf("GET %s: %v", p, err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK || !strings.Contains(res.Header.Get("Content-Type"), "text/html") {
			t.Fatalf("GET %s: expected 200 text/html, got %d %q", p, res.StatusCode, res.Header.Get("Content-Type"))
		}
	}
	res, err := http.Get(ts.URL + "/does-not-exist")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown route: expected 404, got %d", res.StatusCode)
	}
}

func TestWebUIRegressions(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	// Exercises the real inline script from web/index.html in a minimal DOM harness:
	// P1: dead /s/<id> link keeps URL and never attaches to a substitute session (plain / still picks default)
	// P2: stale /api/files response from previous session is discarded
	// P2: failed /send preserves composer draft and pending attachments
	// P3: changing one UI toggle stores only overridden keys so untouched toggles still follow server defaults
	script := `
const fs = require('fs');
const vm = require('vm');
const assert = require('assert');

const html = fs.readFileSync('web/index.html', 'utf8');
const matches = [...html.matchAll(/<script>([\s\S]*?)<\/script>/g)];
assert(matches.length > 0, 'inline script not found');
const inlineJS = matches[matches.length - 1][1];

function makeEl(id = '') {
  const listeners = {};
  const classes = new Set();
  const el = {
    id, value: '', textContent: '', innerHTML: '', style: {}, dataset: {},
    checked: false, disabled: false, scrollTop: 0, scrollHeight: 0, clientHeight: 100,
    classList: {
      add: (c) => classes.add(c),
      remove: (c) => classes.delete(c),
      toggle: (c, force) => { if (force === undefined) { classes.has(c) ? classes.delete(c) : classes.add(c); } else if (force) classes.add(c); else classes.delete(c); },
      contains: (c) => classes.has(c),
    },
    addEventListener: (ev, fn) => { (listeners[ev] ||= []).push(fn); },
    dispatch: (ev, obj = {}) => Promise.all((listeners[ev] || []).map((fn) => fn(obj))),
    querySelector: () => makeEl(),
    querySelectorAll: () => [],
    closest: () => null,
    focus: () => {},
    select: () => {},
    click: () => el.dispatch('click', { stopPropagation() {}, preventDefault() {} }),
    getBoundingClientRect: () => ({ left: 0, width: 800, height: 600 }),
  };
  return el;
}

function boot({ pathname, search = '', storageInit = {}, fetchImpl }) {
  const els = {};
  const getEl = (id) => (els[id] ||= makeEl(id));
  const store = new Map(Object.entries(storageInit));
  const wsURLs = [];
  const historyCalls = [];
  const winListeners = {};
  const pinnedCtxItems = ['open', 'spawn', 'repoint', 'unpin'].map((act) => {
    const item = makeEl('pctx_' + act);
    item.dataset.pctx = act;
    return item;
  });
  let xtermKeyHandler = null;
  const loc = { protocol: 'http:', host: '127.0.0.1:7682', pathname, search };
  const doc = {
    getElementById: getEl,
    querySelector: () => makeEl(),
    querySelectorAll: (sel) => (sel === '#pinnedCtxMenu [data-pctx]' ? pinnedCtxItems : []),
    addEventListener: () => {},
    body: makeEl('body'),
    documentElement: { style: { setProperty: () => {} } },
    head: { appendChild: () => {} },
    hidden: false,
    title: '',
  };
  function FakeWS(url) {
    wsURLs.push(url);
    this.readyState = 1;
    this.close = () => { this.readyState = 3; };
    this.send = () => {};
  }
  FakeWS.OPEN = 1;
  function FakeES() { this.addEventListener = () => {}; this.close = () => {}; }
  const ctx = {
    console, setTimeout, clearTimeout, setInterval: () => 1, clearInterval: () => {},
    URLSearchParams, JSON, Math, Date, Object, Array, Set, Map, Promise, Number, String, Boolean, Error,
    encodeURIComponent, decodeURIComponent, parseInt, parseFloat,
    document: doc,
    location: loc,
    localStorage: {
      getItem: (k) => (store.has(k) ? store.get(k) : null),
      setItem: (k, v) => store.set(k, String(v)),
      removeItem: (k) => store.delete(k),
    },
    history: {
      pushState: (_, __, u) => { const [p, q] = u.split('?'); loc.pathname = p; loc.search = q ? '?' + q : ''; historyCalls.push(u); },
      replaceState: (_, __, u) => { const [p, q] = u.split('?'); loc.pathname = p; loc.search = q ? '?' + q : ''; historyCalls.push(u); },
    },
    WebSocket: FakeWS,
    EventSource: FakeES,
    fetch: fetchImpl,
    confirm: () => { throw new Error('native confirm() must never be called'); },
    prompt: () => { throw new Error('native prompt() must never be called'); },
    alert: () => { throw new Error('native alert() must never be called'); },
    navigator: { clipboard: { writeText: async () => {} } },
    ResizeObserver: class { observe() {} },
    innerWidth: 1440,
    innerHeight: 840,
    window: null,
  };
  ctx.window = ctx;
  ctx.addEventListener = (ev, fn) => { (winListeners[ev] ||= []).push(fn); };
  ctx.dispatchWin = (ev, obj = {}) => Promise.all((winListeners[ev] || []).map((fn) => fn(obj)));
  ctx.Terminal = class {
    constructor() { this.cols = 120; this.rows = 36; this.parser = { registerOscHandler: () => {} }; this.options = {}; }
    open() {}
    reset() {}
    focus() {}
    write() {}
    loadAddon() {}
    onData() {}
    onResize() {}
    getSelection() { return ''; }
    attachCustomKeyEventHandler(fn) { xtermKeyHandler = fn; }
  };
  // Ensure pane elements have parentElement for xterm drag-drop listener wiring.
  getEl('terminal0').parentElement = makeEl('paneTerm0');
  getEl('terminal1').parentElement = makeEl('paneTerm1');
  // Expose internal helpers at the end of the IIFE for direct verification.
  const instrumented = inlineJS.replace('init();\n})();', 'window.__test = { state, setUIPref, loadPreviewFileList, selectSessionInPane, applySnapshot, parseNtmuxShortcut, visibleSidebarSessions, openPinnedContextMenu, closePopovers, buildPaletteItems, sessionsForPinnedDir, openPinnedDir, normalizeDirPath, sessionPath, parseRoute, buildRouteURL, renderDashboard }; init();\n})();');
  vm.runInNewContext(instrumented, ctx);
  return { ctx, els, store, wsURLs, loc, historyCalls, pinnedCtxItems, getXtermKeyHandler: () => xtermKeyHandler };
}

const jsonRes = (obj, status = 200) => Promise.resolve({ ok: status >= 200 && status < 300, status, json: async () => obj, text: async () => JSON.stringify(obj) });

(async () => {
  // 1. P1: Dead /s/ghost must NOT attach to 'alive' and must keep /s/ghost; plain / DOES attach to 'alive'.
  const baseFetch = (url) => {
    if (url === '/api/health') return jsonRes({ ok: true, auth_required: false, socket: 'default' });
    if (url === '/api/presets') return jsonRes({ presets: { shell: {} }, hosts: ['local'], ui: { composer: false, dashboard: false } });
    if (url === '/api/themes') return jsonRes({ themes: [{ id: 'gruvbox-dark', name: 'Gruvbox Dark', ui: {} }] });
    if (url === '/api/pinned-dirs') return jsonRes({ pinned_dirs: [] });
    if (url === '/api/sessions') return jsonRes({ sessions: [{ id: 'alive', name: 'alive', host: 'local', status: 'idle', cwd: '/tmp/a' }], host_errors: [] });
    return jsonRes({ ok: true });
  };

  const dead = boot({ pathname: '/s/ghost', fetchImpl: baseFetch });
  await new Promise((r) => setTimeout(r, 80));
  assert.strictEqual(dead.wsURLs.length, 0, 'dead /s/ghost must never open WS to substitute session');
  assert.strictEqual(dead.loc.pathname, '/s/ghost', 'dead /s/ghost URL must be preserved');
  assert(dead.els.emptyTitle.textContent.includes('ghost'), 'should indicate ghost is unavailable');

  // When 'ghost' later appears in a snapshot, it recovers automatically.
  dead.ctx.__test.applySnapshot({ sessions: [
    { id: 'alive', name: 'alive', host: 'local', status: 'idle', cwd: '/tmp/a' },
    { id: 'ghost', name: 'ghost', host: 'local', status: 'idle', cwd: '/tmp/g' },
  ], host_errors: [] });
  assert.strictEqual(dead.ctx.__test.state.panes[0].sessionId, 'ghost', 'should attach once ghost appears');

  // Plain / still picks the default session.
  const root = boot({ pathname: '/', fetchImpl: baseFetch });
  await new Promise((r) => setTimeout(r, 80));
  assert.strictEqual(root.ctx.__test.state.panes[0].sessionId, 'alive', 'plain / should auto-select default session');

  // 2. P2: Late /api/files response for session A must not overwrite session B's preview selection.
  let resolveA, resolveB;
  const raceFetch = (url) => {
    if (url.startsWith('/api/files?dir=%2Ftmp%2Fa')) return new Promise((r) => { resolveA = () => r(jsonRes({ files: [{ path: '/tmp/a/old.md', rel: 'old.md', ext: '.md', mtime: 1 }] })); });
    if (url.startsWith('/api/files?dir=%2Ftmp%2Fb')) return new Promise((r) => { resolveB = () => r(jsonRes({ files: [{ path: '/tmp/b/cur.md', rel: 'cur.md', ext: '.md', mtime: 2 }] })); });
    if (url === '/api/sessions') return jsonRes({ sessions: [
      { id: 'sessA', name: 'sessA', host: 'local', status: 'idle', cwd: '/tmp/a' },
      { id: 'sessB', name: 'sessB', host: 'local', status: 'idle', cwd: '/tmp/b' },
    ], host_errors: [] });
    return baseFetch(url);
  };
  const race = boot({ pathname: '/s/sessA', fetchImpl: raceFetch });
  await new Promise((r) => setTimeout(r, 80));
  const pA = race.ctx.__test.loadPreviewFileList(false);
  race.ctx.__test.selectSessionInPane(0, 'sessB');
  const pB = race.ctx.__test.loadPreviewFileList(false);
  resolveB();
  await pB;
  resolveA();
  await pA;
  assert.strictEqual(race.ctx.__test.state.previewPath, '/tmp/b/cur.md', 'stale session A files overwrote session B');

  // 3. P2: Failed /send must preserve composer draft and pending images.
  const failSendFetch = (url, opts) => {
    if (url.endsWith('/send')) return jsonRes({ error: 'network down' }, 502);
    return baseFetch(url, opts);
  };
  const draft = boot({ pathname: '/', fetchImpl: failSendFetch });
  await new Promise((r) => setTimeout(r, 80));
  draft.els.promptInput.value = 'keep my draft';
  draft.ctx.__test.state.pendingImages = [{ path: '/tmp/img.png', url: '/api/file?path=/tmp/img.png' }];
  await draft.els.promptForm.dispatch('submit', { preventDefault() {}, target: draft.els.promptForm });
  assert.strictEqual(draft.els.promptInput.value, 'keep my draft', 'failed send cleared draft text');
  assert.strictEqual(draft.ctx.__test.state.pendingImages.length, 1, 'failed send cleared attachments');

  // 4. P3: Toggling dashboard stores ONLY {dashboard: true}; reloading with server composer=true follows server.
  const prefs1 = boot({ pathname: '/', fetchImpl: baseFetch });
  await new Promise((r) => setTimeout(r, 80));
  prefs1.ctx.__test.setUIPref('dashboard', true);
  const stored = JSON.parse(prefs1.store.get('ntmux_ui_prefs'));
  assert.deepStrictEqual(stored, { dashboard: true }, 'localStorage should store only overridden key');

  const prefs2 = boot({
    pathname: '/',
    storageInit: { ntmux_ui_prefs: prefs1.store.get('ntmux_ui_prefs') },
    fetchImpl: (url) => {
      if (url === '/api/presets') return jsonRes({ presets: { shell: {} }, hosts: ['local'], ui: { composer: true, dashboard: false } });
      return baseFetch(url);
    },
  });
  await new Promise((r) => setTimeout(r, 80));
  assert.strictEqual(prefs2.ctx.__test.state.uiPrefs.dashboard, true, 'explicit dashboard override should persist');
  assert.strictEqual(prefs2.ctx.__test.state.uiPrefs.composer, true, 'untouched composer should follow updated server default');

  // 5. UI Polish: zero native alert/confirm/prompt in inline JS, title tooltip present.
  assert(!/\b(?:window\.)?(?:alert|confirm|prompt)\s*\(/.test(inlineJS), 'inline JS must not call native alert/confirm/prompt');
  assert(html.includes('id="activeTitle" title="Double-click to rename"'), 'activeTitle must carry Double-click to rename tooltip');

  // 6. UI Polish: Alt+Shift+1..9, Alt+Shift+[/], Alt+Shift+? navigation + xterm passthrough for plain Alt+<key>.
  const apiCalls = [];
  const navSessions = [
    { id: 'alpha', name: 'alpha', host: 'local', status: 'idle', cwd: '/tmp/alpha', project: 'proj-b' },
    { id: 'beta', name: 'beta', host: 'local', status: 'working', cwd: '/tmp/beta', project: 'proj-a' },
    { id: 'gamma', name: 'gamma', host: 'local', status: 'idle', cwd: '/tmp/gamma', project: 'proj-b' },
  ];
  const navPinned = [
    { dir: '/tmp/work', label: 'work', host: 'local', exists: true, tags: [], note: '' },
  ];
  const navFetch = (url, opts = {}) => {
    apiCalls.push({ url, method: opts.method || 'GET', body: opts.body || '' });
    if (url === '/api/sessions' && (!opts.method || opts.method === 'GET')) {
      return jsonRes({ sessions: navSessions, host_errors: [] });
    }
    if (url === '/api/sessions' && opts.method === 'POST') {
      return jsonRes({ session: { id: 'work-new', name: 'work-new', host: 'local', status: 'idle', cwd: '/tmp/work' } });
    }
    if (url === '/api/pinned-dirs' && (!opts.method || opts.method === 'GET')) {
      return jsonRes({ pinned_dirs: navPinned });
    }
    if (url.endsWith('/rename')) {
      return jsonRes({ session: { id: 'renamed-s', name: 'renamed-s', host: 'local', status: 'idle', cwd: '/tmp/beta' } });
    }
    return baseFetch(url, opts);
  };
  const nav = boot({ pathname: '/', fetchImpl: navFetch });
  await new Promise((r) => setTimeout(r, 80));
  assert.strictEqual(nav.ctx.__test.state.panes[0].sessionId, 'alpha', 'initial session should be alpha');

  // xterm custom key handler: plain Alt+<key> MUST return true (pass to tmux); Alt+Shift chrome MUST return false.
  const kh = nav.getXtermKeyHandler();
  assert(typeof kh === 'function', 'xterm custom key event handler should be attached');
  for (const plainAlt of [
    { type: 'keydown', altKey: true, shiftKey: false, ctrlKey: false, metaKey: false, key: '1', code: 'Digit1' },
    { type: 'keydown', altKey: true, shiftKey: false, ctrlKey: false, metaKey: false, key: '[', code: 'BracketLeft' },
    { type: 'keydown', altKey: true, shiftKey: false, ctrlKey: false, metaKey: false, key: ']', code: 'BracketRight' },
    { type: 'keydown', altKey: true, shiftKey: false, ctrlKey: false, metaKey: false, key: '/', code: 'Slash' },
    { type: 'keydown', altKey: true, shiftKey: false, ctrlKey: false, metaKey: false, key: 'm', code: 'KeyM' },
    { type: 'keydown', altKey: true, shiftKey: false, ctrlKey: false, metaKey: false, key: 'k', code: 'KeyK' },
  ]) {
    assert.strictEqual(kh(plainAlt), true, 'plain Alt+' + plainAlt.key + ' must pass untouched to tmux');
    assert.strictEqual(nav.ctx.__test.parseNtmuxShortcut(plainAlt), null, 'plain Alt+' + plainAlt.key + ' must not trigger chrome shortcut');
  }
  for (const chromeCombo of [
    { type: 'keydown', altKey: true, shiftKey: true, ctrlKey: false, metaKey: false, key: '!', code: 'Digit1' },
    { type: 'keydown', altKey: true, shiftKey: true, ctrlKey: false, metaKey: false, key: '(', code: 'Digit9' },
    { type: 'keydown', altKey: true, shiftKey: true, ctrlKey: false, metaKey: false, key: '{', code: 'BracketLeft' },
    { type: 'keydown', altKey: true, shiftKey: true, ctrlKey: false, metaKey: false, key: '}', code: 'BracketRight' },
    { type: 'keydown', altKey: true, shiftKey: true, ctrlKey: false, metaKey: false, key: '?', code: 'Slash' },
    { type: 'keydown', altKey: true, shiftKey: true, ctrlKey: false, metaKey: false, key: 'K', code: 'KeyK' },
    { type: 'keydown', altKey: true, shiftKey: true, ctrlKey: false, metaKey: false, key: 'C', code: 'KeyC' },
  ]) {
    assert.strictEqual(kh(chromeCombo), false, 'Alt+Shift+' + chromeCombo.key + ' must not be swallowed by xterm');
  }

  // Jump with Alt+Shift+2 (shifted key '@' + Digit2) -> beta; Alt+Shift+9 -> safe no-op.
  await nav.ctx.dispatchWin('keydown', { altKey: true, shiftKey: true, ctrlKey: false, metaKey: false, key: '@', code: 'Digit2', preventDefault() {} });
  assert.strictEqual(nav.ctx.__test.state.panes[0].sessionId, 'beta', 'Alt+Shift+2 should jump to beta');
  await nav.ctx.dispatchWin('keydown', { altKey: true, shiftKey: true, ctrlKey: false, metaKey: false, key: '(', code: 'Digit9', preventDefault() {} });
  assert.strictEqual(nav.ctx.__test.state.panes[0].sessionId, 'beta', 'out-of-range Alt+Shift+9 should keep current session');

  // Cycle next with Alt+Shift+] -> gamma -> wraps to alpha; prev with Alt+Shift+[ -> wraps to gamma.
  await nav.ctx.dispatchWin('keydown', { altKey: true, shiftKey: true, ctrlKey: false, metaKey: false, key: '}', code: 'BracketRight', preventDefault() {} });
  assert.strictEqual(nav.ctx.__test.state.panes[0].sessionId, 'gamma', 'Alt+Shift+] should advance to gamma');
  await nav.ctx.dispatchWin('keydown', { altKey: true, shiftKey: true, ctrlKey: false, metaKey: false, key: '}', code: 'BracketRight', preventDefault() {} });
  assert.strictEqual(nav.ctx.__test.state.panes[0].sessionId, 'alpha', 'Alt+Shift+] should wrap to alpha');
  await nav.ctx.dispatchWin('keydown', { altKey: true, shiftKey: true, ctrlKey: false, metaKey: false, key: '{', code: 'BracketLeft', preventDefault() {} });
  assert.strictEqual(nav.ctx.__test.state.panes[0].sessionId, 'gamma', 'Alt+Shift+[ should wrap backward to gamma');

  // Project-grouped sidebar order puts proj-a (beta) before proj-b (alpha, gamma).
  nav.ctx.__test.state.groupBy = 'project';
  assert.deepStrictEqual(Array.from(nav.ctx.__test.visibleSidebarSessions().map((s) => s.id)), ['beta', 'alpha', 'gamma'], 'project grouping order should match sidebar');
  await nav.ctx.dispatchWin('keydown', { altKey: true, shiftKey: true, ctrlKey: false, metaKey: false, key: '!', code: 'Digit1', preventDefault() {} });
  assert.strictEqual(nav.ctx.__test.state.panes[0].sessionId, 'beta', 'Alt+Shift+1 in project mode should select first visible grouped session');

  // 7. UI Polish: Shortcuts modal opened via Alt+Shift+? / Alt+Shift+/ / Settings / Command Palette, dismissed via Escape / close / backdrop.
  assert.strictEqual(nav.els.shortcutsModal.classList.contains('open'), false);
  await nav.ctx.dispatchWin('keydown', { altKey: true, shiftKey: true, ctrlKey: false, metaKey: false, key: '?', code: 'Slash', preventDefault() {} });
  assert.strictEqual(nav.els.shortcutsModal.classList.contains('open'), true, 'Alt+Shift+? should open shortcutsModal');
  await nav.ctx.dispatchWin('keydown', { key: 'Escape', preventDefault() {} });
  assert.strictEqual(nav.els.shortcutsModal.classList.contains('open'), false, 'Escape should close shortcutsModal');
  await nav.ctx.dispatchWin('keydown', { altKey: true, shiftKey: true, ctrlKey: false, metaKey: false, key: '/', code: 'Slash', preventDefault() {} });
  assert.strictEqual(nav.els.shortcutsModal.classList.contains('open'), true, 'Alt+Shift+/ should open shortcutsModal');
  await nav.els.btnCloseShortcuts.click();
  assert.strictEqual(nav.els.shortcutsModal.classList.contains('open'), false, 'close button should close shortcutsModal');
  await nav.els.btnShortcuts.click();
  assert.strictEqual(nav.els.shortcutsModal.classList.contains('open'), true, 'Settings Keyboard Shortcuts item should open shortcutsModal');
  await nav.els.shortcutsModal.dispatch('click', { target: nav.els.shortcutsModal });
  assert.strictEqual(nav.els.shortcutsModal.classList.contains('open'), false, 'backdrop click should close shortcutsModal');
  const palShortcuts = nav.ctx.__test.buildPaletteItems('shortcuts').find((it) => it.label.toLowerCase().includes('shortcuts'));
  assert(palShortcuts, 'Command Palette must include Keyboard Shortcuts entry');
  palShortcuts.run();
  assert.strictEqual(nav.els.shortcutsModal.classList.contains('open'), true, 'palette entry should open shortcutsModal');
  await nav.els.btnCloseShortcuts.click();

  // 8. UI Polish: Double-click #activeTitle opens themed promptDialog and renames active session.
  const renameP = nav.els.activeTitle.dispatch('dblclick', {});
  await new Promise((r) => setTimeout(r, 10));
  assert.strictEqual(nav.els.promptModal.classList.contains('open'), true, 'dblclick on activeTitle should open promptModal');
  nav.els.promptDialogInput.value = 'renamed-s';
  await nav.els.promptDialogForm.dispatch('submit', { preventDefault() {} });
  await renameP;
  assert(apiCalls.some((c) => c.url === '/api/sessions/beta/rename' && c.method === 'POST'), 'dblclick rename should POST to /rename');

  // 9. UI Polish: Pinned Dir right-click context menu (#pinnedCtxMenu): spawn, repoint, unpin.
  const [pOpen, pSpawn, pRepoint, pUnpin] = nav.pinnedCtxItems;
  nav.ctx.__test.openPinnedContextMenu(navPinned[0], 120, 240);
  assert.strictEqual(nav.els.pinnedCtxMenu.classList.contains('open'), true, 'pinnedCtxMenu should open');
  assert.strictEqual(nav.els.pctxSpawnItem.disabled, false, 'spawn should be enabled for existing dir');
  await pSpawn.click();
  await new Promise((r) => setTimeout(r, 20));
  assert.strictEqual(nav.els.pinnedCtxMenu.classList.contains('open'), false, 'clicking pinnedCtxMenu action should close menu');
  assert(apiCalls.some((c) => c.url === '/api/sessions' && c.method === 'POST' && c.body.includes('/tmp/work')), 'Open New Session should POST /api/sessions');

  nav.ctx.__test.openPinnedContextMenu(navPinned[0], 120, 240);
  const repointP = pRepoint.click();
  await new Promise((r) => setTimeout(r, 10));
  assert.strictEqual(nav.els.promptModal.classList.contains('open'), true, 'Re-point Path should open promptModal');
  nav.els.promptDialogInput.value = '/tmp/work-moved';
  await nav.els.promptDialogForm.dispatch('submit', { preventDefault() {} });
  await repointP;
  assert(apiCalls.some((c) => c.url === '/api/pinned-dirs/repoint' && c.method === 'POST' && c.body.includes('/tmp/work-moved')), 'Re-point Path should POST /api/pinned-dirs/repoint');

  nav.ctx.__test.openPinnedContextMenu(navPinned[0], 120, 240);
  await pUnpin.click();
  await new Promise((r) => setTimeout(r, 20));
  assert(apiCalls.some((c) => c.url === '/api/pinned-dirs?dir=%2Ftmp%2Fwork&host=local' && c.method === 'DELETE'), 'Unpin should DELETE /api/pinned-dirs');

  // Open/Focus on a pinned dir with a live session focuses that session without creating a new one.
  const openTarget = { dir: '/tmp/alpha', label: 'alpha', host: 'local', exists: true };
  nav.ctx.__test.openPinnedContextMenu(openTarget, 120, 240);
  await pOpen.click();
  assert.strictEqual(nav.ctx.__test.state.panes[0].sessionId, 'alpha', 'Open / Focus should focus live session for pinned dir');

  // 10. Pinned dir exact-path matching: subdirectories must NOT match, trailing slashes normalize (root '/' preserved).
  const pinApiCalls = [];
  const frodoPinned = { host: 'frodo', dir: '/home/spinoza', label: 'spinoza', exists: true, tags: [], note: '' };
  let pinSessions = [
    { id: 'test@frodo', name: 'test', host: 'frodo', status: 'idle', cwd: '/home/spinoza/test' },
  ];
  const pinFetch = (url, opts = {}) => {
    pinApiCalls.push({ url, method: opts.method || 'GET', body: opts.body || '' });
    if (url === '/api/sessions' && (!opts.method || opts.method === 'GET')) {
      return jsonRes({ sessions: pinSessions, host_errors: [] });
    }
    if (url === '/api/sessions' && opts.method === 'POST') {
      const created = { id: 'spinoza@frodo', name: 'spinoza', host: 'frodo', status: 'idle', cwd: '/home/spinoza' };
      pinSessions = [...pinSessions, created];
      return jsonRes({ session: created });
    }
    if (url === '/api/pinned-dirs' && (!opts.method || opts.method === 'GET')) {
      return jsonRes({ pinned_dirs: [frodoPinned] });
    }
    return baseFetch(url, opts);
  };
  const pinApp = boot({ pathname: '/', fetchImpl: pinFetch });
  await new Promise((r) => setTimeout(r, 80));

  // Subdirectory /home/spinoza/test on frodo must NOT match pinned /home/spinoza.
  assert.deepStrictEqual(
    Array.from(pinApp.ctx.__test.sessionsForPinnedDir(frodoPinned).map((s) => s.id)),
    [],
    'subdirectory session /home/spinoza/test must not match pinned /home/spinoza'
  );
  assert.strictEqual(pinApp.els.btnPinDir.classList.contains('active-tab'), false, 'subdirectory cwd must not be marked pinned');

  // Clicking the pinned dir creates a new session in /home/spinoza on frodo rather than focusing test@frodo.
  await pinApp.ctx.__test.openPinnedDir(frodoPinned);
  const createCall = pinApiCalls.find((c) => c.url === '/api/sessions' && c.method === 'POST');
  assert(createCall, 'clicking pinned dir with only subdirectory session must POST /api/sessions');
  const createBody = JSON.parse(createCall.body);
  assert.strictEqual(createBody.host, 'frodo', 'created session host should be frodo');
  assert.strictEqual(createBody.cwd, '/home/spinoza', 'created session cwd should be /home/spinoza');
  assert.strictEqual(pinApp.ctx.__test.state.panes[0].sessionId, 'spinoza@frodo', 'should focus newly created session');

  // Exact path /home/spinoza and trailing-slash /home/spinoza/ on frodo BOTH match.
  assert.deepStrictEqual(
    Array.from(pinApp.ctx.__test.sessionsForPinnedDir(frodoPinned).map((s) => s.id)),
    ['spinoza@frodo'],
    'exact /home/spinoza session should match pinned /home/spinoza'
  );
  pinApp.ctx.__test.applySnapshot({
    sessions: [
      { id: 'test@frodo', name: 'test', host: 'frodo', status: 'idle', cwd: '/home/spinoza/test' },
      { id: 'home-slash@frodo', name: 'home-slash', host: 'frodo', status: 'idle', cwd: '/home/spinoza/' },
      { id: 'home-local', name: 'home-local', host: 'local', status: 'idle', cwd: '/home/spinoza' },
    ],
    host_errors: [],
  });
  assert.deepStrictEqual(
    Array.from(pinApp.ctx.__test.sessionsForPinnedDir(frodoPinned).map((s) => s.id)),
    ['home-slash@frodo'],
    'trailing-slash /home/spinoza/ session on frodo should match pinned /home/spinoza'
  );
  // Active bar isDirPinned normalizes trailing slashes consistently.
  pinApp.ctx.__test.selectSessionInPane(0, 'home-slash@frodo');
  assert.strictEqual(pinApp.els.btnPinDir.classList.contains('active-tab'), true, 'trailing-slash cwd should match pinned dir in updateActiveBar');
  // Clicking pinned dir now focuses home-slash@frodo without creating another session.
  const postsBefore = pinApiCalls.filter((c) => c.url === '/api/sessions' && c.method === 'POST').length;
  pinApp.ctx.__test.selectSessionInPane(0, 'test@frodo');
  await pinApp.ctx.__test.openPinnedDir(frodoPinned);
  assert.strictEqual(pinApp.ctx.__test.state.panes[0].sessionId, 'home-slash@frodo', 'clicking pinned dir with matching session should focus it');
  assert.strictEqual(
    pinApiCalls.filter((c) => c.url === '/api/sessions' && c.method === 'POST').length,
    postsBefore,
    'clicking pinned dir with matching session must not create a new session'
  );
  // Root path '/' preserves '/' while stripping trailing slashes on non-root paths.
  assert.strictEqual(pinApp.ctx.__test.normalizeDirPath('/'), '/');
  assert.strictEqual(pinApp.ctx.__test.normalizeDirPath('///'), '/');
  assert.strictEqual(pinApp.ctx.__test.normalizeDirPath('/home/spinoza///'), '/home/spinoza');

  // 11. Remote session URLs keep literal '@' instead of '%40' while parseRoute decodes both forms.
  assert.strictEqual(pinApp.ctx.__test.sessionPath('frodo-demo@frodo'), '/s/frodo-demo@frodo');
  assert.strictEqual(pinApp.ctx.__test.sessionPath('a b@frodo'), '/s/a%20b@frodo');
  assert.strictEqual(pinApp.loc.pathname, '/s/home-slash@frodo', 'active remote session URL should keep literal @');
  assert.strictEqual(pinApp.ctx.__test.buildRouteURL(), '/s/home-slash@frodo', 'buildRouteURL should keep literal @');
  assert(pinApp.els.sessionList.innerHTML.includes('href="/s/home-slash@frodo"'), 'sidebar link should keep literal @');
  assert(!pinApp.els.sessionList.innerHTML.includes('%40'), 'sidebar link should not percent-encode @');
  pinApp.ctx.__test.renderDashboard();
  assert(pinApp.els.dashView.innerHTML.includes('href="/s/home-slash@frodo"'), 'dashboard link should keep literal @');
  pinApp.loc.pathname = '/s/frodo-demo@frodo';
  assert.strictEqual(pinApp.ctx.__test.parseRoute().id, 'frodo-demo@frodo', 'parseRoute should parse literal @');
  pinApp.loc.pathname = '/s/frodo-demo%40frodo';
  assert.strictEqual(pinApp.ctx.__test.parseRoute().id, 'frodo-demo@frodo', 'parseRoute should still decode %40');

  // 12. beforeunload close guard: silent by default even with open WS; warns on unsent composer draft/images or explicit warnOnClose + open WS.
  async function fireBeforeUnload(app) {
    let prevented = false;
    const ev = { preventDefault() { prevented = true; } };
    await app.ctx.dispatchWin('beforeunload', ev);
    return { prevented, returnValue: ev.returnValue };
  }
  const unloadApp = boot({ pathname: '/', fetchImpl: baseFetch });
  await new Promise((r) => setTimeout(r, 80));
  assert.strictEqual(unloadApp.ctx.__test.state.panes[0].ws.readyState, 1, 'sanity: pane 0 WS should be open');
  assert.strictEqual(unloadApp.ctx.__test.state.uiPrefs.warnOnClose, false, 'warnOnClose should default to false');

  // Idle with open WS and empty (or whitespace-only) composer must NOT prevent default.
  let unloadRes = await fireBeforeUnload(unloadApp);
  assert.strictEqual(unloadRes.prevented, false, 'beforeunload must not preventDefault when idle with default settings');
  assert.strictEqual(unloadRes.returnValue, undefined, 'beforeunload must not set returnValue when idle');
  unloadApp.els.promptInput.value = '   \n\t  ';
  unloadRes = await fireBeforeUnload(unloadApp);
  assert.strictEqual(unloadRes.prevented, false, 'whitespace-only draft must not trigger beforeunload');

  // Non-empty composer draft MUST prevent default.
  unloadApp.els.promptInput.value = 'unsent draft';
  unloadRes = await fireBeforeUnload(unloadApp);
  assert.strictEqual(unloadRes.prevented, true, 'non-empty promptInput must preventDefault on beforeunload');
  assert.strictEqual(unloadRes.returnValue, '', 'non-empty promptInput must set returnValue on beforeunload');
  unloadApp.els.promptInput.value = '';

  // Pending composer image attachment MUST prevent default.
  unloadApp.ctx.__test.state.pendingImages = [{ path: '/tmp/shot.png', url: '/api/file?path=/tmp/shot.png' }];
  unloadRes = await fireBeforeUnload(unloadApp);
  assert.strictEqual(unloadRes.prevented, true, 'pendingImages must preventDefault on beforeunload');
  unloadApp.ctx.__test.state.pendingImages = [];

  // Enabling warnOnClose with an open WS MUST prevent default, and with closed WS must NOT.
  unloadApp.ctx.__test.setUIPref('warnOnClose', true);
  unloadRes = await fireBeforeUnload(unloadApp);
  assert.strictEqual(unloadRes.prevented, true, 'warnOnClose=true with open WS must preventDefault');
  assert.strictEqual(unloadRes.returnValue, '', 'warnOnClose=true with open WS must set returnValue');

  unloadApp.ctx.__test.state.panes[0].ws.close();
  unloadRes = await fireBeforeUnload(unloadApp);
  assert.strictEqual(unloadRes.prevented, false, 'warnOnClose=true with no open WS must not preventDefault');

  // Server default warn_on_close=true is honored when no localStorage override is set.
  const unloadServerDefault = boot({
    pathname: '/',
    fetchImpl: (url) => {
      if (url === '/api/presets') return jsonRes({ presets: { shell: {} }, hosts: ['local'], ui: { warn_on_close: true } });
      return baseFetch(url);
    },
  });
  await new Promise((r) => setTimeout(r, 80));
  assert.strictEqual(unloadServerDefault.ctx.__test.state.uiPrefs.warnOnClose, true, 'server warn_on_close=true should enable warnOnClose');
  unloadRes = await fireBeforeUnload(unloadServerDefault);
  assert.strictEqual(unloadRes.prevented, true, 'server warn_on_close=true with open WS must preventDefault');

  console.log('ALL_UI_REGRESSIONS_OK');
})().catch((e) => { console.error(e); process.exit(1); });
`
	cmd := exec.Command("node", "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("UI regression tests failed: %v\n%s", err, string(out))
	}
	if !strings.Contains(string(out), "ALL_UI_REGRESSIONS_OK") {
		t.Fatalf("unexpected node output: %s", string(out))
	}
}

func TestReaderJSSecurityAndEdgeCases(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	script := `
const assert = require('assert');
const { marked } = require('./web/vendor/marked.min.js');
const { renderReaderHTML } = require('./web/reader.js');

// 1. Raw HTML & script/event-handler XSS must be escaped.
const xss = renderReaderHTML('<img src=x onerror="alert(1)"><script>alert(2)</script>\n\n[click](javascript:alert(3))', { marked });
assert(!xss.includes('<script>'), 'script tag was not escaped: ' + xss);
assert(!xss.includes('onerror="alert'), 'onerror handler was not escaped: ' + xss);
assert(!xss.includes('javascript:'), 'javascript: URL was not blocked: ' + xss);
assert(xss.includes('&lt;script&gt;'), 'expected escaped script tag');

// 2. Literal @@CACHTML0@@ text must not crash or corrupt output.
const lit = renderReaderHTML('Literal token @@CACHTML0@@ in text', { marked });
assert(lit.includes('@@CACHTML0@@'), 'literal placeholder should survive intact');

// 3. CommonMark longer closing fence keeps math raw inside code block.
const fenced = renderReaderHTML('\x60\x60\x60\n$x^2$\n\x60\x60\x60\x60', { marked, katex: { renderToString: () => 'SHOULD_NOT_RENDER' } });
assert(!fenced.includes('SHOULD_NOT_RENDER'), 'math inside longer-closed fence was rendered: ' + fenced);
assert(fenced.includes('$x^2$'), 'raw math should remain inside code block');
console.log('READER_SECURITY_OK');
`
	out, err := exec.Command("node", "-e", script).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "READER_SECURITY_OK") {
		t.Fatalf("reader.js security test failed: %v\n%s", err, string(out))
	}
}

func TestFileSymlinkExtensionAndCSRFAndOriginScheme(t *testing.T) {
	srv := newAssetTestServer(t)
	srv.Cfg.Token = "test-secret"
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	dir := t.TempDir()
	// Symlink with allowed .md name pointing to disallowed .html target must be rejected (403).
	htmlTarget := filepath.Join(dir, "evil.html")
	_ = os.WriteFile(htmlTarget, []byte("<script>alert(1)</script>"), 0o644)
	mdLink := filepath.Join(dir, "innocent.md")
	_ = os.Symlink(htmlTarget, mdLink)

	req, _ := http.NewRequest("GET", ts.URL+"/api/file?path="+mdLink, nil)
	req.Header.Set("Authorization", "Bearer test-secret")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("symlink to .html should return 403, got %d", res.StatusCode)
	}

	// Symlink with .png name pointing to .svg target must still carry the sandbox CSP.
	svgTarget := filepath.Join(dir, "pic.svg")
	_ = os.WriteFile(svgTarget, []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), 0o644)
	pngLink := filepath.Join(dir, "alias.png")
	_ = os.Symlink(svgTarget, pngLink)

	req, _ = http.NewRequest("GET", ts.URL+"/api/file?path="+pngLink, nil)
	req.Header.Set("Authorization", "Bearer test-secret")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(res.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("symlink to .svg must have sandbox CSP: status=%d csp=%q", res.StatusCode, res.Header.Get("Content-Security-Policy"))
	}

	// Cookie-authenticated POST from a mismatched Origin (or wrong scheme) must be rejected (403).
	loginRes, err := http.Post(ts.URL+"/api/auth/login", "application/json", strings.NewReader(`{"token":"test-secret"}`))
	if err != nil || loginRes.StatusCode != http.StatusOK {
		t.Fatalf("login failed: %v %v", loginRes, err)
	}
	cookies := loginRes.Cookies()
	loginRes.Body.Close()

	// Scheme mismatch: https:// on an http:// server must be rejected.
	wrongScheme := strings.Replace(ts.URL, "http://", "https://", 1)
	postReq, _ := http.NewRequest("POST", ts.URL+"/api/pinned-dirs", strings.NewReader(`{"dir":"/tmp"}`))
	postReq.Header.Set("Content-Type", "application/json")
	postReq.Header.Set("Origin", wrongScheme)
	for _, c := range cookies {
		postReq.AddCookie(c)
	}
	postRes, err := http.DefaultClient.Do(postReq)
	if err != nil {
		t.Fatal(err)
	}
	postRes.Body.Close()
	if postRes.StatusCode != http.StatusForbidden {
		t.Fatalf("cookie POST with wrong scheme Origin should return 403, got %d", postRes.StatusCode)
	}
}

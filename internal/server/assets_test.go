package server

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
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

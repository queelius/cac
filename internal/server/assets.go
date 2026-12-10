package server

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// webFS holds the Web UI shell plus every static asset it loads.
// Nothing is fetched from a third-party CDN at runtime.
//
//go:embed web/index.html web/reader.js web/vendor
var webFS embed.FS

// assetVersionToken is replaced in index.html with the content hash of all static
// assets, so asset URLs change whenever any asset changes and can be cached forever.
const assetVersionToken = "__NTMUX_ASSET_V__"

// staticAsset is one precomputed HTTP response body (and its gzip variant).
type staticAsset struct {
	body        []byte
	gz          []byte // nil when gzip does not shrink the body meaningfully
	etag        string
	contentType string
}

// assetSet is built once at startup from webFS.
type assetSet struct {
	version  string                  // short content hash across all static assets
	indexCSP string                  // Content-Security-Policy for the HTML shell (see buildIndexCSP)
	index    *staticAsset            // the HTML shell (revalidated on every load)
	static   map[string]*staticAsset // keyed by path relative to web/, e.g. "vendor/xterm.js"
}

func newStaticAsset(name string, body []byte) *staticAsset {
	sum := sha256.Sum256(body)
	a := &staticAsset{
		body:        body,
		etag:        `"` + hex.EncodeToString(sum[:8]) + `"`,
		contentType: mime.TypeByExtension(path.Ext(name)),
	}
	if a.contentType == "" {
		a.contentType = http.DetectContentType(body)
	}
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	_, _ = zw.Write(body)
	_ = zw.Close()
	// Keep gzip only when it saves at least 10%; woff2/png are already compressed.
	if buf.Len()*10 < len(body)*9 {
		a.gz = buf.Bytes()
	}
	return a
}

func loadAssets(fsys fs.FS) (*assetSet, error) {
	set := &assetSet{static: map[string]*staticAsset{}}
	root, err := fs.Sub(fsys, "web")
	if err != nil {
		return nil, err
	}
	var names []string
	err = fs.WalkDir(root, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || p == "index.html" {
			return err
		}
		names = append(names, p)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(names)

	h := sha256.New()
	for _, name := range names {
		body, err := fs.ReadFile(root, name)
		if err != nil {
			return nil, err
		}
		set.static[name] = newStaticAsset(name, body)
		h.Write([]byte(name))
		h.Write([]byte{0})
		h.Write(body)
	}
	set.version = hex.EncodeToString(h.Sum(nil))[:12]

	index, err := fs.ReadFile(root, "index.html")
	if err != nil {
		return nil, err
	}
	index = bytes.ReplaceAll(index, []byte(assetVersionToken), []byte(set.version))
	set.index = newStaticAsset("index.html", index)
	set.indexCSP = buildIndexCSP(index)
	return set, nil
}

// inlineScriptRe matches <script> elements without a src attribute, i.e. inline code.
var inlineScriptRe = regexp.MustCompile(`(?s)<script>(.*?)</script>`)

// buildIndexCSP returns the Content-Security-Policy for the Web UI shell.
//
// The UI renders text that comes out of terminals (pane output, Markdown files, compiler logs).
// The renderer escapes it, but a policy is the second line of defence: if markup ever slips
// through, the browser still refuses to run it.
//
//   - script-src: our own files plus the exact inline script(s) of this build, by hash. No
//     'unsafe-inline', so injected <script>, onerror= and javascript: URLs do not run.
//   - style-src keeps 'unsafe-inline': the UI, xterm.js and KaTeX set style attributes.
//   - object-src 'none', base-uri 'none', form-action 'self': close the usual side doors.
//   - frame-ancestors 'self': only ntmux may frame ntmux (the PDF preview is same-origin).
//
// The connect-src part is added per request (see indexCSPFor) because it names the host.
func buildIndexCSP(index []byte) string {
	scriptSrc := "script-src 'self'"
	for _, m := range inlineScriptRe.FindAllSubmatch(index, -1) {
		sum := sha256.Sum256(m[1])
		scriptSrc += " 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	}
	return strings.Join([]string{
		"default-src 'self'",
		scriptSrc,
		"style-src 'self' 'unsafe-inline'",
		"img-src 'self' data: blob:",
		"font-src 'self' data:",
		"frame-src 'self' blob:",
		"worker-src 'self' blob:",
		"manifest-src 'self'",
		"object-src 'none'",
		"base-uri 'none'",
		"form-action 'self'",
		"frame-ancestors 'self'",
	}, "; ")
}

// cspHostRe is what a Host header may look like before it is echoed into a response header.
var cspHostRe = regexp.MustCompile(`^[A-Za-z0-9.\-_\[\]:]{1,255}$`)

// indexCSPFor adds connect-src: fetch/EventSource to ourselves, and the terminal WebSocket.
// 'self' covers ws:// and wss:// to the same host in current browsers; older Safari needs the
// explicit entries.
func (s *Server) indexCSPFor(r *http.Request) string {
	connect := "connect-src 'self'"
	if cspHostRe.MatchString(r.Host) {
		connect += " ws://" + r.Host + " wss://" + r.Host
	}
	return s.assets.indexCSP + "; " + connect
}

func (s *Server) serveIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", s.indexCSPFor(r))
	s.assets.index.serve(w, r, cacheRevalidate)
}

// acceptsGzip reports whether the Accept-Encoding header allows gzip (RFC 9110 §12.5.3).
func acceptsGzip(header string) bool {
	gzipQ, starQ := -1.0, -1.0
	for _, part := range strings.Split(header, ",") {
		fields := strings.Split(part, ";")
		coding := strings.ToLower(strings.TrimSpace(fields[0]))
		q := 1.0
		for _, param := range fields[1:] {
			k, v, ok := strings.Cut(strings.TrimSpace(param), "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
				if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
					q = f
				}
			}
		}
		switch coding {
		case "gzip", "x-gzip":
			gzipQ = q
		case "*":
			starQ = q
		}
	}
	if gzipQ >= 0 {
		return gzipQ > 0
	}
	return starQ > 0
}

// etagMatches implements If-None-Match comparison (weak comparison, RFC 9110 §13.1.2).
func etagMatches(header, etag string) bool {
	for _, tag := range strings.Split(header, ",") {
		tag = strings.TrimPrefix(strings.TrimSpace(tag), "W/")
		if tag == "*" || tag == etag {
			return true
		}
	}
	return false
}

// serve writes the asset with ETag revalidation and optional gzip.
func (a *staticAsset) serve(w http.ResponseWriter, r *http.Request, cacheControl string) {
	hdr := w.Header()
	hdr.Set("Content-Type", a.contentType)
	hdr.Set("Cache-Control", cacheControl)
	hdr.Set("ETag", a.etag)
	if a.gz != nil {
		hdr.Add("Vary", "Accept-Encoding")
	}
	if inm := r.Header.Get("If-None-Match"); inm != "" && etagMatches(inm, a.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	body := a.body
	if a.gz != nil && acceptsGzip(r.Header.Get("Accept-Encoding")) {
		hdr.Set("Content-Encoding", "gzip")
		body = a.gz
	}
	hdr.Set("Content-Length", strconv.Itoa(len(body)))
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body)
}

const (
	cacheRevalidate = "no-cache"                            // always revalidate (cheap 304 when unchanged)
	cacheImmutable  = "public, max-age=31536000, immutable" // URL contains the content hash
)

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	s.serveIndex(w, r)
}

// handleSPA serves the Web UI shell for client-routed view URLs (/s/{id}, /split, /grid, /dashboard).
func (s *Server) handleSPA(w http.ResponseWriter, r *http.Request) {
	s.serveIndex(w, r)
}

// handleStatic serves /static/{version}/{path...}. A matching version is cached forever;
// a stale version (an old tab after an upgrade) still gets the current file, revalidated.
func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	a, ok := s.assets.static[r.PathValue("path")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	cc := cacheRevalidate
	if r.PathValue("version") == s.assets.version {
		cc = cacheImmutable
	}
	a.serve(w, r, cc)
}

// handleReaderJS keeps the legacy unversioned /reader.js URL working.
func (s *Server) handleReaderJS(w http.ResponseWriter, r *http.Request) {
	s.assets.static["reader.js"].serve(w, r, cacheRevalidate)
}

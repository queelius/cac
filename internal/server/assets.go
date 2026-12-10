package server

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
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
	version string                  // short content hash across all static assets
	index   *staticAsset            // the HTML shell (revalidated on every load)
	static  map[string]*staticAsset // keyed by path relative to web/, e.g. "vendor/xterm.js"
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
	return set, nil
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
	s.assets.index.serve(w, r, cacheRevalidate)
}

// handleSPA serves the Web UI shell for client-routed view URLs (/s/{id}, /split, /grid, /dashboard).
func (s *Server) handleSPA(w http.ResponseWriter, r *http.Request) {
	s.assets.index.serve(w, r, cacheRevalidate)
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

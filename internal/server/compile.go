package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/queelius/ntmux/internal/config"
)

const defaultCompileTimeout = 30 * time.Second

// compileLocks prevents overlapping compiles of the same file path.
var (
	compileLocksMu sync.Mutex
	compileLocks   = map[string]*sync.Mutex{}
)

func lockCompilePath(p string) func() {
	compileLocksMu.Lock()
	m, ok := compileLocks[p]
	if !ok {
		m = &sync.Mutex{}
		compileLocks[p] = m
	}
	compileLocksMu.Unlock()
	m.Lock()
	return m.Unlock
}

// resolveCompilerCommand resolves the executable and expanded arguments for a configured compiler.
// For the default latexmk rule, falls back to pdflatex or tectonic if latexmk is not installed.
func resolveCompilerCommand(cc config.CompilerConfig, resolvedPath string) (bin string, args []string, outputPath string, err error) {
	if len(cc.Cmd) == 0 {
		return "", nil, "", fmt.Errorf("compiler has empty command")
	}
	dir := filepath.Dir(resolvedPath)
	base := filepath.Base(resolvedPath)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)

	outName := ""
	if cc.OutputExt != "" {
		outExt := cc.OutputExt
		if !strings.HasPrefix(outExt, ".") {
			outExt = "." + outExt
		}
		outName = stem + outExt
		outputPath = filepath.Join(dir, outName)
	}

	repl := strings.NewReplacer(
		"{file}", base,
		"{path}", resolvedPath,
		"{stem}", stem,
		"{dir}", dir,
		"{output}", outName,
	)

	bin = cc.Cmd[0]
	rawArgs := cc.Cmd[1:]
	if _, lookErr := exec.LookPath(bin); lookErr != nil {
		// Friendly fallback when default latexmk isn't installed on the host.
		if bin == "latexmk" {
			if _, e := exec.LookPath("pdflatex"); e == nil {
				bin = "pdflatex"
				rawArgs = []string{"-interaction=nonstopmode", "-halt-on-error", "-no-shell-escape", "{file}"}
			} else if _, e := exec.LookPath("tectonic"); e == nil {
				bin = "tectonic"
				rawArgs = []string{"--chatter", "minimal", "{file}"}
			} else {
				return "", nil, "", fmt.Errorf("compiler %q not found in PATH (also tried pdflatex, tectonic)", cc.Cmd[0])
			}
		} else {
			return "", nil, "", fmt.Errorf("compiler %q not found in PATH", bin)
		}
	}

	args = make([]string, len(rawArgs))
	for i, a := range rawArgs {
		args[i] = repl.Replace(a)
	}
	return bin, args, outputPath, nil
}

func tailLogLines(s string, max int) string {
	lines := strings.Split(strings.TrimRight(s, "\r\n"), "\n")
	if len(lines) > max {
		lines = lines[len(lines)-max:]
	}
	return strings.Join(lines, "\n")
}

// compilerMeta describes a configured compiler for the frontend Preview drawer.
type compilerMeta struct {
	OutputExt string `json:"output_ext,omitempty"`
}

func (s *Server) compilerMetaMap() map[string]compilerMeta {
	out := make(map[string]compilerMeta, len(s.Cfg.Compilers))
	for ext, cc := range s.Cfg.Compilers {
		if len(cc.Cmd) == 0 {
			continue
		}
		key := "." + config.NormalizeCompilerExt(ext)
		out[key] = compilerMeta{OutputExt: cc.OutputExt}
	}
	return out
}

func (s *Server) handleCompile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body: expected {\"path\": \"/abs/file\"}")
		return
	}
	p := strings.TrimSpace(req.Path)
	if p == "" || !filepath.IsAbs(p) {
		writeJSONError(w, http.StatusBadRequest, "absolute file path required")
		return
	}
	clean := filepath.Clean(p)
	ext := strings.ToLower(filepath.Ext(clean))
	cc, ok := s.Cfg.CompilerFor(ext)
	if !ok {
		writeJSONError(w, http.StatusForbidden, fmt.Sprintf("no compiler configured for %q (configure [compilers.%s] in config.toml)", ext, config.NormalizeCompilerExt(ext)))
		return
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "file not found")
		return
	}
	if !isWithinAllowedRoots(resolved) {
		writeJSONError(w, http.StatusForbidden, "file path outside allowed directories ($HOME, /tmp)")
		return
	}
	fi, err := os.Stat(resolved)
	if err != nil || fi.IsDir() {
		writeJSONError(w, http.StatusNotFound, "file not found")
		return
	}

	bin, args, outputPath, err := resolveCompilerCommand(cc, resolved)
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, err.Error())
		return
	}

	unlock := lockCompilePath(resolved)
	defer unlock()

	timeout := defaultCompileTimeout
	if cc.TimeoutSec > 0 {
		timeout = time.Duration(cc.TimeoutSec) * time.Second
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = filepath.Dir(resolved)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out

	runErr := cmd.Run()
	var (
		outMtime int64
		statErr  error
		staleErr error
	)
	if outputPath != "" {
		if ofi, serr := os.Stat(outputPath); serr == nil {
			if ofi.ModTime().Before(fi.ModTime()) {
				staleErr = fmt.Errorf("output %s is older than source %s (stale output)", filepath.Base(outputPath), filepath.Base(resolved))
			} else {
				outMtime = ofi.ModTime().Unix()
			}
		} else {
			statErr = serr
		}
	}

	if runErr != nil || statErr != nil || staleErr != nil {
		msg := "compilation failed"
		if ctx.Err() == context.DeadlineExceeded {
			msg = fmt.Sprintf("compilation timed out after %ds", int(timeout.Seconds()))
		} else if runErr != nil {
			msg = runErr.Error()
		} else if staleErr != nil {
			msg = staleErr.Error()
		} else if statErr != nil {
			msg = fmt.Sprintf("expected output %s was not produced", filepath.Base(outputPath))
		}
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"ok":       false,
			"error":    msg,
			"compiler": bin,
			"log":      tailLogLines(out.String(), 40),
		})
		return
	}

	resp := map[string]any{
		"ok":       true,
		"compiler": bin,
		"log":      tailLogLines(out.String(), 20),
	}
	if outputPath != "" {
		resp["output_path"] = outputPath
		resp["output_ext"] = cc.OutputExt
		resp["mtime"] = outMtime
	}
	writeJSON(w, http.StatusOK, resp)
}

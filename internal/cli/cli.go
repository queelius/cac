package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/queelius/ntmux/internal/config"
	"github.com/queelius/ntmux/internal/server"
	"github.com/queelius/ntmux/internal/themes"
	"github.com/queelius/ntmux/internal/tmux"
)

// App encapsulates CLI dependencies for clean testing.
type App struct {
	Cfg        *config.Config
	ConfigPath string
	Client     *tmux.Client
	Out        io.Writer
	Err        io.Writer
}

// Run parses global flags and dispatches the subcommand, returning a POSIX exit code.
func Run(args []string) int {
	var (
		cfgPath string
		socket  string
		verbose bool
	)

	i := 0
	for i < len(args) {
		a := args[i]
		if a == "-v" || a == "--verbose" {
			verbose = true
			i++
		} else if (a == "-L" || a == "--socket") && i+1 < len(args) {
			socket = args[i+1]
			i += 2
		} else if strings.HasPrefix(a, "--socket=") {
			socket = strings.TrimPrefix(a, "--socket=")
			i++
		} else if a == "--config" && i+1 < len(args) {
			cfgPath = args[i+1]
			i += 2
		} else if strings.HasPrefix(a, "--config=") {
			cfgPath = strings.TrimPrefix(a, "--config=")
			i++
		} else {
			break
		}
	}
	rest := args[i:]

	cfg, err := config.Load(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ntmux: %v\n", err)
		return 1
	}
	if socket != "" {
		cfg.Socket = socket
	}

	resolvedCfgPath := cfgPath
	if resolvedCfgPath == "" {
		if envPath := os.Getenv("NTMUX_CONFIG"); envPath != "" {
			resolvedCfgPath = envPath
		} else {
			resolvedCfgPath = config.DefaultConfigPath()
		}
	}
	runner := tmux.NewExecRunner(cfg, verbose)
	client := tmux.NewClient(cfg, runner)
	app := &App{
		Cfg:        cfg,
		ConfigPath: resolvedCfgPath,
		Client:     client,
		Out:        os.Stdout,
		Err:        os.Stderr,
	}
	return app.Dispatch(context.Background(), rest)
}

func (a *App) Dispatch(ctx context.Context, args []string) int {
	if len(args) == 0 {
		fmt.Fprint(a.Out, usageText)
		return 0
	}

	cmd, rest := args[0], args[1:]
	switch cmd {
	case "serve", "web":
		return a.cmdServe(ctx, rest)
	case "config":
		return a.cmdConfig(rest)
	case "themes":
		return a.cmdThemes()
	case "token":
		fmt.Fprintln(a.Out, server.GenerateToken())
		return 0
	case "version", "--version":
		fmt.Fprintf(a.Out, "ntmux %s — ntmux is Not tmux (actually, it is tmux) [socket: %s]\n", server.Version, a.Cfg.Socket)
		return 0
	case "help", "-h", "--help":
		fmt.Fprint(a.Out, usageText)
		return 0
	default:
		fmt.Fprintf(a.Err, "ntmux: unknown command %q (use plain 'tmux' in the terminal, or run 'ntmux help')\n", cmd)
		return 2
	}
}

type serveOptions struct {
	allowOtherUsers bool
	insecureNoAuth  bool
	insecureHTTP    bool
}

func validateServeBind(cfg *config.Config, insecureNoAuth, insecureHTTP bool) error {
	if !server.IsLoopbackListen(cfg.Listen) && cfg.Token == "" && !insecureNoAuth {
		return fmt.Errorf(
			"ntmux serve: REFUSING to bind non-loopback address %q without a token.\n"+
				"  Generate one with `ntmux token` and pass --token / --token-file / NTMUX_TOKEN / token in config.toml.\n"+
				"  (Or pass --insecure-no-auth only on an isolated private network.)",
			cfg.Listen,
		)
	}
	if (cfg.TLSCert != "") != (cfg.TLSKey != "") {
		return errors.New("ntmux serve: both --tls-cert and --tls-key must be set together")
	}
	if !server.IsLoopbackListen(cfg.Listen) && cfg.TLSCert == "" && cfg.TLSKey == "" && !insecureHTTP {
		return fmt.Errorf(
			"ntmux serve: REFUSING to bind non-loopback address %q without TLS (plaintext HTTP).\n"+
				"  Pass --tls-cert and --tls-key for direct HTTPS,\n"+
				"  or bind 127.0.0.1:7682 behind Tailscale Serve / Caddy / nginx / Cloudflare Tunnel (--trust-proxy),\n"+
				"  or pass --insecure-http explicitly only on a trusted private/WireGuard network.",
			cfg.Listen,
		)
	}
	return nil
}

func (a *App) parseAndValidateServe(args []string) (serveOptions, int) {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	listen := fs.String("listen", a.Cfg.Listen, "address to bind (e.g. 127.0.0.1:7682 or 0.0.0.0:7682)")
	token := fs.String("token", a.Cfg.Token, "bearer token for API & Web UI auth (required on non-loopback); visible in `ps`, prefer --token-file")
	tokenFile := fs.String("token-file", "", "read the bearer token from this file (first line; keep it mode 0600)")
	tlsCert := fs.String("tls-cert", a.Cfg.TLSCert, "path to TLS certificate PEM (enables HTTPS)")
	tlsKey := fs.String("tls-key", a.Cfg.TLSKey, "path to TLS private key PEM (enables HTTPS)")
	trustProxy := fs.Bool("trust-proxy", a.Cfg.TrustProxy, "trust X-Forwarded-For / X-Forwarded-Proto from reverse proxy")
	allowOtherUsers := fs.Bool("allow-other-local-users", a.Cfg.AllowOtherLocalUsers, "without a token, also answer other accounts on this machine (default: only your own)")
	insecureNoAuth := fs.Bool("insecure-no-auth", false, "explicitly allow binding non-loopback without auth (NOT recommended)")
	insecureHTTP := fs.Bool("insecure-http", false, "explicitly allow binding non-loopback over plaintext HTTP without TLS (NOT recommended)")
	if err := fs.Parse(args); err != nil {
		return serveOptions{}, 2
	}

	a.Cfg.Listen = *listen
	if *token != a.Cfg.Token || *tokenFile != "" {
		// The token in use does not come from the config file, so its warning does not apply.
		a.Cfg.TokenWarning = ""
	}
	a.Cfg.Token = *token
	if *tokenFile != "" {
		tok, warn, err := config.ReadTokenFile(*tokenFile)
		if err != nil {
			fmt.Fprintf(a.Err, "ntmux serve: --token-file: %v\n", err)
			return serveOptions{}, 2
		}
		a.Cfg.Token = tok
		if warn != "" {
			fmt.Fprintf(a.Err, "ntmux serve: WARNING: %s\n", warn)
		}
	}
	if a.Cfg.TokenWarning != "" {
		fmt.Fprintf(a.Err, "ntmux serve: WARNING: %s\n", a.Cfg.TokenWarning)
	}
	if n := len(a.Cfg.Token); n > 0 && n < 16 {
		fmt.Fprintf(a.Err, "ntmux serve: WARNING: the token is only %d characters long; generate a strong one with `ntmux token`.\n", n)
	}
	a.Cfg.TLSCert = *tlsCert
	a.Cfg.TLSKey = *tlsKey
	a.Cfg.TrustProxy = *trustProxy

	if err := validateServeBind(a.Cfg, *insecureNoAuth, *insecureHTTP); err != nil {
		fmt.Fprintln(a.Err, err)
		return serveOptions{}, 2
	}
	return serveOptions{
		allowOtherUsers: *allowOtherUsers,
		insecureNoAuth:  *insecureNoAuth,
		insecureHTTP:    *insecureHTTP,
	}, 0
}

func (a *App) cmdServe(ctx context.Context, args []string) int {
	opts, code := a.parseAndValidateServe(args)
	if code != 0 {
		return code
	}
	// The token has been read. Drop it from our environment so that the shells and programs
	// started under tmux, and every attach child, do not inherit it.
	_ = os.Unsetenv("NTMUX_TOKEN")

	_, _ = a.Client.EnsureTmuxConf()

	srv := server.New(a.Cfg, a.Client)
	localAccess := ""
	if a.Cfg.Token == "" && server.IsLoopbackListen(a.Cfg.Listen) {
		switch {
		case opts.allowOtherUsers:
			localAccess = "NONE. Every account on this machine can use these shells (allow_other_local_users)"
		case srv.EnableSameUserOnly():
			localAccess = "no token; only your own account on this machine is answered"
		default:
			localAccess = "NONE. This system cannot tell local accounts apart, so every account on this machine can use these shells. Set a token on a shared machine."
		}
	}
	httpSrv := &http.Server{
		Addr:              a.Cfg.Listen,
		Handler:           srv.Handler(),
		ConnContext:       srv.ConnContext,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		// No ReadTimeout/WriteTimeout here: they would cut off the event stream, long polls
		// and terminal sockets. Request bodies get their own deadline in the server package.
	}

	sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		<-sigCtx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}()

	scheme := "http"
	if a.Cfg.TLSCert != "" {
		scheme = "https"
	}
	url := scheme + "://" + a.Cfg.Listen
	if strings.HasPrefix(a.Cfg.Listen, ":") {
		url = scheme + "://127.0.0.1" + a.Cfg.Listen
	}
	fmt.Fprintf(a.Out, "ntmux web & API listening on %s\n", url)
	fmt.Fprintf(a.Out, "  Web UI:     %s/\n", url)
	fmt.Fprintf(a.Out, "  LLM guide:  %s/llms.txt\n", url)
	if a.Cfg.Socket == "" || a.Cfg.Socket == "default" {
		fmt.Fprintln(a.Out, "  tmux:       default server (plain `tmux ls`)")
	} else {
		fmt.Fprintf(a.Out, "  tmux:       tmux -L %s\n", a.Cfg.Socket)
	}
	if a.Cfg.Token != "" {
		fmt.Fprintln(a.Out, "  Auth:       Bearer token + HttpOnly SameSite=Strict cookie + rate limiter")
	}
	if localAccess != "" {
		fmt.Fprintf(a.Out, "  Auth:       %s\n", localAccess)
	}
	if a.Cfg.TrustProxy {
		fmt.Fprintln(a.Out, "  Proxy:      trusting X-Forwarded-For / X-Forwarded-Proto")
	}

	var serveErr error
	if a.Cfg.TLSCert != "" {
		serveErr = httpSrv.ListenAndServeTLS(a.Cfg.TLSCert, a.Cfg.TLSKey)
	} else {
		serveErr = httpSrv.ListenAndServe()
	}
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		fmt.Fprintf(a.Err, "ntmux serve: %v\n", serveErr)
		return 1
	}
	return 0
}

func (a *App) cmdConfig(args []string) int {
	sub := "path"
	if len(args) > 0 {
		sub = args[0]
	}
	activeCfgPath := a.ConfigPath
	if activeCfgPath == "" {
		activeCfgPath = config.DefaultConfigPath()
	}
	switch sub {
	case "path":
		fmt.Fprintf(a.Out, "config:    %s\n", activeCfgPath)
		fmt.Fprintf(a.Out, "tmux.conf: %s\n", a.Cfg.TmuxConf)
		fmt.Fprintf(a.Out, "themes:    %s\n", themes.DefaultDir())
		fmt.Fprintf(a.Out, "socket:    %s\n", a.Cfg.Socket)
		return 0
	case "init":
		cfgPath := activeCfgPath
		if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
			fmt.Fprintf(a.Err, "ntmux config init: %v\n", err)
			return 1
		}
		if _, err := os.Stat(cfgPath); errors.Is(err, os.ErrNotExist) {
			// 0600: this file is where the auth token goes.
			if err := os.WriteFile(cfgPath, []byte(config.SampleTOML()), 0o600); err != nil {
				fmt.Fprintf(a.Err, "ntmux config init: %v\n", err)
				return 1
			}
			fmt.Fprintf(a.Out, "wrote %s\n", cfgPath)
		} else {
			fmt.Fprintf(a.Out, "exists %s (left untouched)\n", cfgPath)
		}
		tmuxPath, err := a.Client.EnsureTmuxConf()
		if err != nil {
			fmt.Fprintf(a.Err, "ntmux config init tmux.conf: %v\n", err)
			return 1
		}
		themeDir, _ := themes.EnsureDir("")
		fmt.Fprintf(a.Out, "tmux.conf ready at %s\n", tmuxPath)
		fmt.Fprintf(a.Out, "themes dir ready at %s\n", themeDir)
		return 0
	case "tmux":
		fmt.Fprint(a.Out, tmux.DefaultTmuxConf)
		return 0
	default:
		fmt.Fprintln(a.Err, "usage: ntmux config [path|init|tmux]")
		return 2
	}
}

func (a *App) cmdThemes() int {
	dir, _ := themes.EnsureDir("")
	list := themes.LoadAll(dir)
	fmt.Fprintf(a.Out, "Themes directory: %s (drop *.json files here)\n", dir)
	for _, t := range list {
		fmt.Fprintf(a.Out, "  %-20s %s\n", t.ID, t.Name)
	}
	return 0
}

const usageText = `ntmux — ntmux is Not tmux (actually, it is tmux)
Thin Web UI, multi-host SSH view, and HTTP/LLM API over native tmux.

In the terminal, just use plain tmux (tmux ls, tmux new -s foo, tmux a -t foo).

Usage:
  ntmux [-v] [-L <socket>] [--config <path>] <command> [args...]

Commands:
  serve [--listen 127.0.0.1:7682] [--token <secret> | --token-file <path>] [--tls-cert <crt> --tls-key <key>] [--trust-proxy]
                         Start Web UI, WebSocket PTY bridge, and /llms.txt HTTP API
  token                  Generate a cryptographically random 256-bit auth token
  config [path|init|tmux]
                         Inspect or initialize ~/.config/ntmux/config.toml & tmux.conf
  themes                 List built-in & custom themes (~/.config/ntmux/themes/*.json)
  version                Show version
  help                   Show this help
`

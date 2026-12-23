// Command ntfy-mcp is a single-tool MCP server that sends push notifications through ntfy.
//
// Usage:
//
//	ntfy-mcp               run the server (configured through environment variables)
//	ntfy-mcp healthcheck   exit 0 if the local server's /healthz answers (for Docker HEALTHCHECK)
//	ntfy-mcp version       print the version
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/davidsarkany/ntfy-mcp/internal/config"
	"github.com/davidsarkany/ntfy-mcp/internal/ntfy"
	"github.com/davidsarkany/ntfy-mcp/internal/server"
)

// shutdownTimeout is how long a graceful shutdown waits for active requests.
const shutdownTimeout = ntfy.RequestTimeout + 5*time.Second

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if version == "dev" {
		// "go install ...@v1.2.3" records the module version instead.
		if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
			version = strings.TrimPrefix(info.Main.Version, "v")
		}
	}
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "healthcheck":
			os.Exit(healthcheck())
		case "version", "--version", "-version":
			fmt.Println(version)
			return
		default:
			fmt.Fprintf(os.Stderr, "unknown command %q (available: healthcheck, version)\n", os.Args[1])
			os.Exit(2)
		}
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// After the first signal, restore the default handling: a second one ends the process at once.
	context.AfterFunc(ctx, stop)
	if err := run(ctx, os.Getenv, logger); err != nil {
		logger.Error(err.Error())
		os.Exit(1)
	}
}

// run serves until ctx is done, then shuts down gracefully.
func run(ctx context.Context, getenv func(string) string, logger *slog.Logger) error {
	cfg, err := config.Load(getenv)
	if err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}
	client := ntfy.NewClient(cfg.NtfyBaseURL, cfg.NtfyToken, "ntfy-mcp/"+version)
	handler, err := server.New(cfg, client, logger, version)
	if err != nil {
		return err
	}

	srv := &http.Server{
		Handler:           handler,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	listener, err := new(net.ListenConfig).Listen(ctx, "tcp", cfg.ListenAddr)
	if err != nil {
		return err
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(listener) }()
	logger.Info("ntfy-mcp started",
		"version", version,
		"addr", listener.Addr().String(),
		"ntfy_host", hostOf(cfg.NtfyBaseURL),
		"topics", len(cfg.AllowedTopics),
		"ntfy_token", cfg.NtfyToken != "",
	)

	select {
	case err := <-serveErr:
		return err
	case <-ctx.Done():
	}

	logger.Info("shutting down")
	// An active tool call is bounded by its ntfy request, so wait that long plus a margin.
	// Keep the container runtime's stop grace (compose stop_grace_period, docker --stop-timeout,
	// Kubernetes terminationGracePeriodSeconds) above this.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

// healthcheck asks the running server's /healthz endpoint (used by the Docker HEALTHCHECK,
// since the distroless image has no curl or wget). It only needs LISTEN_ADDR.
func healthcheck() int {
	addr := strings.TrimSpace(os.Getenv("LISTEN_ADDR"))
	if addr == "" {
		addr = config.DefaultListenAddr
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "invalid LISTEN_ADDR:", err)
		return 1
	}
	// A wildcard listener is reached through loopback. For "::" try IPv4 first: a dual-stack
	// listener accepts it, and containers often have IPv6 (and so ::1) turned off.
	var hosts []string
	switch host {
	case "", "0.0.0.0":
		hosts = []string{"127.0.0.1"}
	case "::":
		hosts = []string{"127.0.0.1", "::1"}
	default:
		hosts = []string{host}
	}
	client := &http.Client{
		Timeout:       3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	var lastErr error
	for _, h := range hosts {
		res, err := client.Get("http://" + net.JoinHostPort(h, port) + "/healthz")
		if err != nil {
			lastErr = err
			continue
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			fmt.Fprintln(os.Stderr, "unexpected status:", res.Status)
			return 1
		}
		return 0
	}
	fmt.Fprintln(os.Stderr, lastErr)
	return 1
}

func hostOf(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return u.Host
}

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func testEnv(listenAddr string) func(string) string {
	env := map[string]string{
		"LISTEN_ADDR":        listenAddr,
		"MCP_AUTH_TOKEN":     strings.Repeat("x", 32),
		"NTFY_DEFAULT_TOPIC": "secret-default-topic",
	}
	return func(name string) string { return env[name] }
}

func TestRunServesUntilCanceled(t *testing.T) {
	logs, logWriter := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, testEnv("127.0.0.1:0"), slog.New(slog.NewJSONHandler(logWriter, nil)))
		logWriter.Close()
	}()

	lines := bufio.NewScanner(logs)
	if !lines.Scan() {
		t.Fatalf("no log line; run returned %v", <-done)
	}
	if strings.Contains(lines.Text(), "secret-default-topic") {
		t.Errorf("log names the default topic: %s", lines.Text())
	}
	var started struct{ Msg, Addr string }
	if err := json.Unmarshal(lines.Bytes(), &started); err != nil || started.Msg != "ntfy-mcp started" {
		t.Fatalf("first log line = %s (err = %v)", lines.Text(), err)
	}
	go func() {
		for lines.Scan() { // keep the pipe empty
		}
	}()

	// The logged address is the real one, and it already accepts connections.
	t.Setenv("LISTEN_ADDR", started.Addr)
	if healthcheck() != 0 {
		t.Error("healthcheck failed on the running server")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("run = %v after a clean shutdown", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("run did not return after cancel")
	}
}

func TestRunFailsWhenPortIsTaken(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var logs strings.Builder
	if err := run(context.Background(), testEnv(listener.Addr().String()), slog.New(slog.NewJSONHandler(&logs, nil))); err == nil {
		t.Error("run succeeded on a port that is in use")
	}
	if strings.Contains(logs.String(), "started") {
		t.Errorf("claimed to have started: %s", logs.String())
	}
}

func TestRunRejectsInvalidConfig(t *testing.T) {
	err := run(context.Background(), func(string) string { return "" }, slog.New(slog.DiscardHandler))
	if err == nil || !strings.Contains(err.Error(), "invalid configuration") {
		t.Errorf("err = %v", err)
	}
}

func TestHealthcheckRejectsRedirect(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		t.Error("healthcheck followed the redirect")
	}))
	defer server.Close()
	t.Setenv("LISTEN_ADDR", server.Listener.Addr().String())
	if healthcheck() == 0 {
		t.Error("healthcheck succeeded on redirect")
	}
}

func TestHealthcheckIPv6Wildcard(t *testing.T) {
	listener, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	})}
	go server.Serve(listener)
	defer server.Close()
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	t.Setenv("LISTEN_ADDR", net.JoinHostPort("::", port))
	if healthcheck() != 0 {
		t.Error("healthcheck failed on IPv6 loopback")
	}
}

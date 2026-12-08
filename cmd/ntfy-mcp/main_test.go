package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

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

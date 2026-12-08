package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"log/slog"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxRequestBodyBytes = 64 << 10

// newHTTPHandler serves the MCP endpoint at /mcp (bearer token required) and an
// unauthenticated health check at /healthz. Every other path is 404.
func newHTTPHandler(authToken string, server *mcp.Server, logger *slog.Logger) http.Handler {
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		Stateless:           true,
		JSONResponse:        true,
		MaxRequestBodyBytes: maxRequestBodyBytes,
		// Every request needs the bearer token, and browser requests (with an Origin header) are
		// rejected below, so DNS rebinding cannot reach the tool. The SDK's localhost check would
		// only break setups where a reverse proxy on the same machine forwards to 127.0.0.1.
		DisableLocalhostProtection: true,
	})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.Handle("/mcp", rejectBrowserRequests(logger, requireBearerToken(authToken, logger, mcpHandler)))
	mux.Handle("/", http.NotFoundHandler())
	return mux
}

// rejectBrowserRequests answers 403 to requests that carry an Origin header:
// MCP clients are not browsers, and a web page must never be able to call the tool.
func rejectBrowserRequests(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "" {
			logger.Warn("rejected request with an Origin header", "remote", r.RemoteAddr)
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireBearerToken answers 401 unless the request carries "Authorization: Bearer <token>".
// The comparison is constant-time over SHA-256 digests, so neither content nor length leaks.
func requireBearerToken(token string, logger *slog.Logger, next http.Handler) http.Handler {
	want := sha256.Sum256([]byte(token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, ok := bearerToken(r.Header.Get("Authorization"))
		gotSum := sha256.Sum256([]byte(got))
		if !ok || subtle.ConstantTimeCompare(gotSum[:], want[:]) != 1 {
			logger.Warn("rejected request: missing or invalid bearer token", "remote", r.RemoteAddr)
			w.Header().Set("WWW-Authenticate", `Bearer realm="ntfy-mcp"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func bearerToken(header string) (string, bool) {
	scheme, value, found := strings.Cut(strings.TrimSpace(header), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	value = strings.TrimSpace(value)
	return value, value != ""
}

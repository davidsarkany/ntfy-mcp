package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/davidsarkany/ntfy-mcp/internal/config"
	"github.com/davidsarkany/ntfy-mcp/internal/ntfy"
)

const (
	testToken   = "0123456789abcdef0123456789abcdef"
	secretTopic = "secret-default-topic"
)

// fakeNtfy imitates an ntfy server. The topic picks the behavior.
type fakeNtfy struct {
	mu       sync.Mutex
	requests []fakeRequest
}

type fakeRequest struct {
	Method string
	Auth   string
	Body   ntfy.Message
}

func (f *fakeNtfy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body ntfy.Message
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.requests = append(f.requests, fakeRequest{Method: r.Method, Auth: r.Header.Get("Authorization"), Body: body})
	f.mu.Unlock()

	switch body.Topic {
	case "redirect":
		http.Redirect(w, r, "https://example.com/", http.StatusMovedPermanently)
	case "html":
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html>login</html>")
	case "limited":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "limit reached for " + secretTopic})
	case "nullbody":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "null")
	default:
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{"id": "abc123", "event": "message", "topic": body.Topic}
		if body.SequenceID != "" {
			resp["sequence_id"] = body.SequenceID
		}
		_ = json.NewEncoder(w).Encode(resp)
	}
}

func (f *fakeNtfy) all() []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeRequest(nil), f.requests...)
}

type testEnv struct {
	server *httptest.Server
	ntfy   *fakeNtfy
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	fake := &fakeNtfy{}
	ntfyServer := httptest.NewServer(fake)
	t.Cleanup(ntfyServer.Close)

	env := map[string]string{
		"MCP_AUTH_TOKEN":      testToken,
		"NTFY_DEFAULT_TOPIC":  secretTopic,
		"NTFY_ALLOWED_TOPICS": "redirect,html,limited,nullbody,other",
		"NTFY_AUTH_TOKEN":     "tk_ntfy",
		"NTFY_BASE_URL":       ntfyServer.URL, // http://127.0.0.1:port, allowed as loopback
	}
	cfg, err := config.Load(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler, err := New(cfg, ntfy.NewClient(cfg.NtfyBaseURL, cfg.NtfyToken, "ntfy-mcp/test"), logger, "test")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return &testEnv{server: server, ntfy: fake}
}

type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func (e *testEnv) connect(t *testing.T) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             e.server.URL + "/mcp",
		HTTPClient:           &http.Client{Transport: bearerTransport{token: testToken}},
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// call returns the text of the result and whether it is an error. Protocol-level errors
// (such as schema validation failures) count as errors too.
func call(t *testing.T, session *mcp.ClientSession, args map[string]any) (string, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: toolName, Arguments: args})
	if err != nil {
		return err.Error(), true
	}
	var texts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			texts = append(texts, tc.Text)
		}
	}
	return strings.Join(texts, "\n"), res.IsError
}

func TestToolsList(t *testing.T) {
	session := newTestEnv(t).connect(t)
	res, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tools) != 1 || res.Tools[0].Name != toolName {
		t.Fatalf("tools = %+v", res.Tools)
	}
	annotations := res.Tools[0].Annotations
	if annotations == nil || annotations.DestructiveHint == nil || !*annotations.DestructiveHint {
		t.Error("a tool that can replace notifications must advertise that effect")
	}
}

func TestPublish(t *testing.T) {
	env := newTestEnv(t)
	session := env.connect(t)

	tests := []struct {
		name     string
		args     map[string]any
		wantErr  bool
		contains string
	}{
		{"default topic is not echoed", map[string]any{"message": "hi"}, false, "Sent to the default topic. id=abc123"},
		{"explicit topic", map[string]any{"message": "hi", "topic": "other"}, false, "Sent to topic 'other'"},
		{"sequence id round trip", map[string]any{"message": "hi", "sequence_id": "build-42"}, false, "sequence_id=build-42"},
		{"unknown topic", map[string]any{"message": "hi", "topic": "nope"}, true, "topic 'nope' is not allowed"},
		{"redirect is not followed", map[string]any{"message": "hi", "topic": "redirect"}, true, "redirect"},
		{"HTML answer is an error", map[string]any{"message": "hi", "topic": "html"}, true, "not with an ntfy message"},
		{"429 is passed through", map[string]any{"message": "hi", "topic": "limited"}, true, "HTTP 429"},
		{"ntfy error text is redacted", map[string]any{"message": "hi", "topic": "limited"}, true, "limit reached for <topic>"},
		{"JSON null is an error", map[string]any{"message": "hi", "topic": "nullbody"}, true, "not with an ntfy message"},
		{"intent: click rejected", map[string]any{"message": "hi", "click": "intent://x#Intent;end"}, true, ""},
		{"geo: view button accepted", map[string]any{"message": "hi", "actions": []map[string]any{{"action": "view", "label": "Map", "url": "geo:47.5,19.04"}}}, false, "Sent"},
		{"http action rejected", map[string]any{"message": "hi", "actions": []map[string]any{{"action": "http", "label": "x", "url": "https://example.com"}}}, true, ""},
		{"too long message", map[string]any{"message": strings.Repeat("é", 2049)}, true, "longer than 4096 bytes"},
		{"priority out of range", map[string]any{"message": "hi", "priority": 9}, true, ""},
		{"unknown field rejected", map[string]any{"message": "hi", "email": "a@example.com"}, true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text, isErr := call(t, session, tt.args)
			if isErr != tt.wantErr || !strings.Contains(text, tt.contains) {
				t.Fatalf("got (%q, isError=%v), want isError=%v containing %q", text, isErr, tt.wantErr, tt.contains)
			}
			if strings.Contains(text, secretTopic) {
				t.Fatalf("result leaks the default topic: %q", text)
			}
		})
	}

	reqs := env.ntfy.all()
	if len(reqs) == 0 || reqs[0].Body.Topic != secretTopic {
		t.Fatalf("first request should use the default topic: %+v", reqs)
	}
	redirects := 0
	for _, r := range reqs {
		if r.Method != http.MethodPost {
			t.Errorf("ntfy got a %s request; redirects must not be followed", r.Method)
		}
		if r.Auth != "Bearer tk_ntfy" {
			t.Errorf("ntfy got Authorization %q", r.Auth)
		}
		if r.Body.Topic == "redirect" {
			redirects++
		}
	}
	if redirects != 1 {
		t.Errorf("redirect topic was requested %d times, want 1", redirects)
	}
}

func TestHTTPGuards(t *testing.T) {
	env := newTestEnv(t)
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	tests := []struct {
		name    string
		method  string
		path    string
		headers map[string]string
		want    int
	}{
		{"no token", "POST", "/mcp", nil, http.StatusUnauthorized},
		{"wrong token", "POST", "/mcp", map[string]string{"Authorization": "Bearer " + strings.Repeat("x", 32)}, http.StatusUnauthorized},
		{"wrong scheme", "POST", "/mcp", map[string]string{"Authorization": "Basic " + testToken}, http.StatusUnauthorized},
		{"browser origin", "POST", "/mcp", map[string]string{"Authorization": "Bearer " + testToken, "Origin": "https://evil.example"}, http.StatusForbidden},
		{"valid token", "POST", "/mcp", map[string]string{"Authorization": "bearer " + testToken}, http.StatusOK},
		{"GET on stateless endpoint", "GET", "/mcp", map[string]string{"Authorization": "Bearer " + testToken}, http.StatusMethodNotAllowed},
		{"other path", "POST", "/other", map[string]string{"Authorization": "Bearer " + testToken}, http.StatusNotFound},
		{"root", "GET", "/", nil, http.StatusNotFound},
		{"health", "GET", "/healthz", nil, http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequest(tt.method, env.server.URL+tt.path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != tt.want {
				t.Fatalf("status = %d, want %d", res.StatusCode, tt.want)
			}
			if tt.want == http.StatusUnauthorized && res.Header.Get("WWW-Authenticate") == "" {
				t.Error("401 without WWW-Authenticate header")
			}
		})
	}
}

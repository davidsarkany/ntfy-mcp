package ntfy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPublishSuccess(t *testing.T) {
	var got struct {
		method, path, auth, contentType, userAgent string
		body                                       Message
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.method, got.path = r.Method, r.URL.Path
		got.auth, got.contentType, got.userAgent = r.Header.Get("Authorization"), r.Header.Get("Content-Type"), r.Header.Get("User-Agent")
		_ = json.NewDecoder(r.Body).Decode(&got.body)
		_, _ = io.WriteString(w, `{"id":"abc","sequence_id":"seq-1","event":"message"}`)
	}))
	defer srv.Close()

	msg := &Message{Topic: "t", Message: "hello", Priority: 4, Actions: []Action{{Action: "copy", Label: "Code", Value: "42"}}}
	sent, err := NewClient(srv.URL, "tk_secret", "ntfy-mcp/test").Publish(context.Background(), msg)
	if err != nil {
		t.Fatal(err)
	}
	if sent.ID != "abc" || sent.SequenceID != "seq-1" {
		t.Errorf("sent = %+v", sent)
	}
	if got.method != http.MethodPost || got.path != "/" {
		t.Errorf("request = %s %s, want POST /", got.method, got.path)
	}
	if got.auth != "Bearer tk_secret" || got.contentType != "application/json" || got.userAgent != "ntfy-mcp/test" {
		t.Errorf("headers: auth=%q content-type=%q user-agent=%q", got.auth, got.contentType, got.userAgent)
	}
	if got.body.Topic != "t" || got.body.Message != "hello" || got.body.Priority != 4 || len(got.body.Actions) != 1 {
		t.Errorf("body = %+v", got.body)
	}
}

func TestPublishWithoutToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth := r.Header.Get("Authorization"); auth != "" {
			t.Errorf("unexpected Authorization header %q", auth)
		}
		_, _ = io.WriteString(w, `{"id":"abc"}`)
	}))
	defer srv.Close()
	if _, err := NewClient(srv.URL, "", "ua").Publish(context.Background(), &Message{Topic: "t", Message: "m"}); err != nil {
		t.Fatal(err)
	}
}

func TestPublishErrors(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		check   func(t *testing.T, err error)
	}{
		{
			name:    "redirect",
			handler: func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/elsewhere", http.StatusFound) },
			check: func(t *testing.T, err error) {
				if !errors.Is(err, ErrRedirect) {
					t.Errorf("err = %v, want ErrRedirect", err)
				}
			},
		},
		{
			name:    "HTML page",
			handler: func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>login</html>") },
			check: func(t *testing.T, err error) {
				if !errors.Is(err, ErrNotNtfy) {
					t.Errorf("err = %v, want ErrNotNtfy", err)
				}
			},
		},
		{
			name:    "JSON null",
			handler: func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "null") },
			check: func(t *testing.T, err error) {
				if !errors.Is(err, ErrNotNtfy) {
					t.Errorf("err = %v, want ErrNotNtfy", err)
				}
			},
		},
		{
			name: "rate limited",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, `{"error":"private-topic rate limit reached"}`)
			},
			check: func(t *testing.T, err error) {
				var se *StatusError
				if !errors.As(err, &se) || se.Status != http.StatusTooManyRequests {
					t.Fatalf("err = %v, want *StatusError 429", err)
				}
				if strings.Contains(err.Error(), "private-topic") {
					t.Error("error contains the private topic")
				}
			},
		},
		{
			name: "ntfy error body is parsed",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"code":40004,"http":400,"error":"invalid request: delay invalid","link":"https://ntfy.sh/docs/publish/#scheduled-delivery"}`)
			},
			check: func(t *testing.T, err error) {
				var se *StatusError
				if !errors.As(err, &se) {
					t.Fatalf("err = %v, want *StatusError", err)
				}
				if se.Code != 40004 || se.Text != "invalid request: delay invalid" || se.Link == "" {
					t.Errorf("parsed = %+v", se)
				}
				if !strings.Contains(err.Error(), "40004") || !strings.Contains(err.Error(), "rejected") {
					t.Errorf("Error() = %q", err.Error())
				}
				if se.Temporary() {
					t.Error("400 reported as temporary")
				}
			},
		},
		{
			name: "server error is temporary, foreign link dropped",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, `{"code":50201,"error":"bad gateway","link":"https://evil.example/"}`)
			},
			check: func(t *testing.T, err error) {
				var se *StatusError
				if !errors.As(err, &se) || !se.Temporary() {
					t.Fatalf("err = %v, want temporary *StatusError", err)
				}
				if se.Link != "" || strings.Contains(err.Error(), "evil") {
					t.Errorf("foreign link kept: %q", err.Error())
				}
				if strings.Contains(err.Error(), "rejected") || !strings.Contains(err.Error(), "try again") {
					t.Errorf("Error() = %q", err.Error())
				}
			},
		},
		{
			name: "non-JSON error body",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, "<html>forbidden</html>")
			},
			check: func(t *testing.T, err error) {
				var se *StatusError
				if !errors.As(err, &se) || se.Status != http.StatusForbidden || se.Code != 0 || se.Text != "" {
					t.Errorf("err = %v (%+v)", err, se)
				}
			},
		},
		{
			name: "body cut off after 200",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				// Promise more bytes than are sent, then drop the connection.
				w.Header().Set("Content-Length", "100")
				_, _ = io.WriteString(w, `{"id":`)
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			},
			check: func(t *testing.T, err error) {
				var ue *UnreadableError
				if !errors.As(err, &ue) || ue.Status != http.StatusOK {
					t.Errorf("err = %v, want *UnreadableError", err)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				tt.handler(w, r)
			}))
			defer srv.Close()
			_, err := NewClient(srv.URL, "tk", "ua").Publish(context.Background(), &Message{Topic: "t", Message: "m"})
			tt.check(t, err)
			if n := calls.Load(); n != 1 {
				t.Errorf("server got %d requests, want 1", n)
			}
		})
	}
}

func TestValidTopic(t *testing.T) {
	for _, name := range []string{"a", "my-topic_1", strings.Repeat("x", 64)} {
		if !ValidTopic(name) {
			t.Errorf("ValidTopic(%q) = false", name)
		}
	}
	for _, name := range []string{"", "a b", "a/b", "ä", strings.Repeat("x", 65)} {
		if ValidTopic(name) {
			t.Errorf("ValidTopic(%q) = true", name)
		}
	}
}

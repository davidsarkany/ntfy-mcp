package ntfy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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

// ntfy rejects a JSON body over 8 KB, so characters such as '<' must not grow to \u003c.
func TestPublishDoesNotInflateBody(t *testing.T) {
	message := strings.Repeat("<&>", 4096/3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if len(raw) > 8192 {
			t.Errorf("body has %d bytes, more than ntfy accepts", len(raw))
		}
		var got Message
		if err := json.Unmarshal(raw, &got); err != nil || got.Message != message {
			t.Errorf("message changed on the way (err = %v)", err)
		}
		_, _ = io.WriteString(w, `{"id":"abc"}`)
	}))
	defer srv.Close()
	if _, err := NewClient(srv.URL, "", "ua").Publish(context.Background(), &Message{Topic: "t", Message: message}); err != nil {
		t.Fatal(err)
	}
}

func TestPublishNothingSent(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close() // nothing listens on this address anymore
	_, err := NewClient(srv.URL, "", "ua").Publish(context.Background(), &Message{Topic: "t", Message: "m"})
	var unanswered *UnansweredError
	if err == nil || errors.As(err, &unanswered) || !strings.Contains(err.Error(), "nothing was sent") {
		t.Errorf("err = %v, want one that says nothing was sent", err)
	}
}

func TestPublishTimeout(t *testing.T) {
	received := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(received)
		<-release
	}))
	defer srv.Close()
	defer close(release)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-received
		cancel()
	}()
	_, err := NewClient(srv.URL, "", "ua").Publish(ctx, &Message{Topic: "t", Message: "m"})
	var unanswered *UnansweredError
	if !errors.As(err, &unanswered) || !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want *UnansweredError", err)
	}
}

func TestStatusErrorMaybeSent(t *testing.T) {
	for _, tt := range []struct {
		status, code int
		want         bool
	}{
		{400, 40004, false},
		{429, 0, false},
		{500, 50001, true},
		{502, 0, true},
		{503, 0, true}, // from a gateway, which may have lost the answer
		{503, 50301, false},
		{504, 0, true},
		{507, 0, true},
		{507, 50701, false},
	} {
		se := &StatusError{Status: tt.status, Code: tt.code}
		if got := se.MaybeSent(); got != tt.want {
			t.Errorf("MaybeSent() for %d/%d = %v, want %v", tt.status, tt.code, got, tt.want)
		}
		if tt.want && strings.Contains(se.Error(), "try again") {
			t.Errorf("%q advises a retry although the notification may have been sent", se.Error())
		}
	}
}

// Everything that fails before there is a connection cannot have sent anything.
func TestPublishTLSFailure(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the request reached the server")
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS() // with a certificate that the client does not trust
	defer srv.Close()
	_, err := NewClient(srv.URL, "", "ua").Publish(context.Background(), &Message{Topic: "t", Message: "m"})
	if err == nil || !strings.Contains(err.Error(), "nothing was sent") {
		t.Errorf("err = %v, want one that says nothing was sent", err)
	}
}

// A server that hangs up without reading the request leaves it open how much it received.
func TestPublishConnectionClosedEarly(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
	_, err = NewClient("http://"+listener.Addr().String(), "", "ua").Publish(context.Background(), &Message{Topic: "t", Message: "m"})
	var unanswered *UnansweredError
	if !errors.As(err, &unanswered) {
		t.Errorf("err = %v, want *UnansweredError", err)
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
				w.Header().Set("Retry-After", "90")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, `{"error":"private-topic rate limit reached"}`)
			},
			check: func(t *testing.T, err error) {
				var se *StatusError
				if !errors.As(err, &se) || se.Status != http.StatusTooManyRequests {
					t.Fatalf("err = %v, want *StatusError 429", err)
				}
				if se.RetryAfter != 90*time.Second || !strings.Contains(err.Error(), "try again in 1m30s") {
					t.Errorf("RetryAfter = %v, Error() = %q", se.RetryAfter, err.Error())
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
				if strings.Contains(err.Error(), "rejected") || !strings.Contains(err.Error(), "server error") {
					t.Errorf("Error() = %q", err.Error())
				}
			},
		},
		{
			name: "link to a topic dropped",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"code":40000,"error":"x","link":"https://ntfy.sh/private-topic"}`)
			},
			check: func(t *testing.T, err error) {
				if err == nil || strings.Contains(err.Error(), "private-topic") {
					t.Errorf("err = %v, want one without the topic URL", err)
				}
			},
		},
		{
			name: "oversized body after 200",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"id":"abc","message":"`+strings.Repeat("x", maxResponseBytes)+`"}`)
			},
			check: func(t *testing.T, err error) {
				var ue *UnreadableError
				if !errors.As(err, &ue) {
					t.Errorf("err = %v, want *UnreadableError", err)
				}
			},
		},
		{
			name: "connection dropped without an answer",
			handler: func(_ http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				panic(http.ErrAbortHandler)
			},
			check: func(t *testing.T, err error) {
				var ue *UnansweredError
				if !errors.As(err, &ue) {
					t.Fatalf("err = %v, want *UnansweredError", err)
				}
				if strings.Contains(err.Error(), "http://") {
					t.Errorf("error repeats the request URL: %v", err)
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

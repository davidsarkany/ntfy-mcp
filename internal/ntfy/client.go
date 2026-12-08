// Package ntfy is a minimal client for publishing messages to an ntfy server.
package ntfy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// RequestTimeout caps one publish request, including reading the answer.
const RequestTimeout = 15 * time.Second

const (
	maxResponseBytes  = 64 << 10
	maxErrorTextBytes = 300
)

// Message is the JSON body of a publish request (https://docs.ntfy.sh/publish/#publish-as-json).
type Message struct {
	Topic      string   `json:"topic"`
	Message    string   `json:"message"`
	Title      string   `json:"title,omitempty"`
	Priority   int      `json:"priority,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	Markdown   bool     `json:"markdown,omitempty"`
	Click      string   `json:"click,omitempty"`
	Icon       string   `json:"icon,omitempty"`
	Attach     string   `json:"attach,omitempty"`
	Filename   string   `json:"filename,omitempty"`
	Delay      string   `json:"delay,omitempty"`
	SequenceID string   `json:"sequence_id,omitempty"`
	Actions    []Action `json:"actions,omitempty"`
}

// Action is a notification button.
type Action struct {
	Action string `json:"action"`
	Label  string `json:"label"`
	URL    string `json:"url,omitempty"`
	Value  string `json:"value,omitempty"`
	Clear  bool   `json:"clear,omitempty"`
}

// Published is the part of ntfy's answer to a publish request that callers need.
type Published struct {
	ID         string `json:"id"`
	SequenceID string `json:"sequence_id"`
}

var (
	// ErrRedirect means the server answered with a redirect, which is never followed.
	ErrRedirect = errors.New("the ntfy server answered with a redirect")
	// ErrNotNtfy means a 2xx answer that is not an ntfy message (for example an HTML login page).
	ErrNotNtfy = errors.New("the server did not answer with an ntfy message")
)

// StatusError is a non-2xx answer from ntfy.
type StatusError struct {
	Status int
	// Code, Text and Link come from ntfy's JSON error body (https://docs.ntfy.sh/publish/#error-codes)
	// and are zero when the body was not one. Text may name topics: callers that show it to
	// someone who must not learn them have to redact it, which is why Error leaves it out.
	Code int
	Text string
	Link string
}

func (e *StatusError) Error() string {
	var b strings.Builder
	if e.Temporary() {
		fmt.Fprintf(&b, "ntfy server error (HTTP %d", e.Status)
	} else {
		fmt.Fprintf(&b, "ntfy rejected the publish request (HTTP %d", e.Status)
	}
	if e.Code != 0 {
		fmt.Fprintf(&b, ", ntfy error code %d", e.Code)
	}
	b.WriteString(")")
	if e.Link != "" {
		b.WriteString("; see " + e.Link)
	}
	if e.Temporary() {
		b.WriteString("; this is likely temporary, try again later")
	}
	return b.String()
}

// Temporary reports whether the failure is on the server side or a rate limit, so a retry may succeed.
func (e *StatusError) Temporary() bool {
	return e.Status >= 500 || e.Status == http.StatusTooManyRequests
}

// ntfyError is the JSON body ntfy sends with a non-2xx answer.
type ntfyError struct {
	Code  int    `json:"code"`
	Error string `json:"error"`
	Link  string `json:"link"`
}

func newStatusError(status int, body []byte) *StatusError {
	se := &StatusError{Status: status}
	var ne ntfyError
	if json.Unmarshal(body, &ne) == nil {
		se.Code = ne.Code
		se.Text = truncate(ne.Error, maxErrorTextBytes)
		// Only pass on links to ntfy's documentation, never an arbitrary URL from the server.
		if strings.HasPrefix(ne.Link, "https://ntfy.sh/") || strings.HasPrefix(ne.Link, "https://docs.ntfy.sh/") {
			se.Link = truncate(ne.Link, maxErrorTextBytes)
		}
	}
	return se
}

func truncate(s string, maxBytes int) string {
	s = strings.TrimSpace(s)
	if len(s) > maxBytes {
		s = s[:maxBytes]
	}
	return strings.ToValidUTF8(s, "")
}

// UnreadableError is a 2xx answer whose body could not be read: the message was most likely sent.
type UnreadableError struct {
	Status int
	Err    error
}

func (e *UnreadableError) Error() string {
	return fmt.Sprintf("ntfy accepted the request (HTTP %d) but its response could not be read: %v", e.Status, e.Err)
}

func (e *UnreadableError) Unwrap() error { return e.Err }

// Client publishes messages to one ntfy server.
type Client struct {
	publishURL string
	token      string
	userAgent  string
	http       *http.Client
}

// NewClient returns a client for the ntfy server at baseURL (without a trailing slash).
// token is optional; when set it is sent as a bearer token.
func NewClient(baseURL, token, userAgent string) *Client {
	return &Client{
		publishURL: baseURL + "/",
		token:      token,
		userAgent:  userAgent,
		http: &http.Client{
			Timeout: RequestTimeout,
			// Never follow redirects: they would turn the POST into a GET and could carry the token elsewhere.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Publish sends msg. Besides network errors it returns ErrRedirect, ErrNotNtfy,
// *StatusError or *UnreadableError.
func (c *Client) Publish(ctx context.Context, msg *Message) (*Published, error) {
	body, err := json.Marshal(msg)
	if err != nil {
		return nil, fmt.Errorf("encoding the message: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.publishURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("building the request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	res, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach the ntfy server: %w", err)
	}
	defer func() {
		// Drain what is left (bounded) so the keep-alive connection can be reused.
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxResponseBytes))
		res.Body.Close()
	}()

	if res.StatusCode >= 300 && res.StatusCode < 400 {
		return nil, ErrRedirect
	}

	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes))
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		// A partly read body still gives a usable status; the parsed body is only extra detail.
		return nil, newStatusError(res.StatusCode, raw)
	}
	if err != nil {
		return nil, &UnreadableError{Status: res.StatusCode, Err: err}
	}

	var sent Published
	if err := json.Unmarshal(raw, &sent); err != nil || sent.ID == "" {
		return nil, ErrNotNtfy
	}
	return &sent, nil
}

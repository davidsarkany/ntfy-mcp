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
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// RequestTimeout caps one publish request, including reading the answer.
const RequestTimeout = 15 * time.Second

const maxResponseBytes = 64 << 10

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
	Timezone   string   `json:"timezone,omitempty"` // for Delay; ignored by ntfy servers before v2.29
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
	SequenceID string `json:"sequence_id"` // omitted by ntfy when it is the same as ID
	Time       int64  `json:"time"`        // Unix time of delivery; in the future for a delayed message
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
	// and are zero when the body was not one. Text and Link may name topics: callers that show them
	// to someone who must not learn those have to redact them, which is why Error leaves them out.
	// Text is not shortened, because a topic name that was cut in half could not be found anymore.
	Code int
	Text string
	Link string
	// RetryAfter is how long ntfy asks to wait before the next attempt; 0 when it did not say.
	RetryAfter time.Duration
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
	switch {
	case e.MaybeSent():
		// Whoever retries this has to know about MaybeSent, so do not simply advise it.
	case e.RetryAfter > 0:
		fmt.Fprintf(&b, "; try again in %s", e.RetryAfter)
	case e.Temporary():
		b.WriteString("; this is likely temporary, try again later")
	}
	return b.String()
}

// Temporary reports whether the failure is on the server side or a rate limit, so a retry may succeed.
func (e *StatusError) Temporary() bool {
	return e.Status >= 500 || e.Status == http.StatusTooManyRequests
}

// Error codes of the two 5xx answers that ntfy gives before it delivers anything.
const (
	codeDraining            = 50301 // the server is shutting down
	codeInsufficientStorage = 50701 // UnifiedPush topic without a subscriber
)

// MaybeSent reports whether the notification may have been sent despite the error. That is the case
// for 5xx answers in general: ntfy delivers a message before it stores it, so its own 500 can come
// after the delivery, and a gateway can lose the connection to an ntfy that completed the request.
func (e *StatusError) MaybeSent() bool {
	return e.Status >= 500 && e.Code != codeDraining && e.Code != codeInsufficientStorage
}

// ntfyError is the JSON body ntfy sends with a non-2xx answer.
type ntfyError struct {
	Code  int    `json:"code"`
	Error string `json:"error"`
	Link  string `json:"link"`
}

func newStatusError(res *http.Response, body []byte) *StatusError {
	se := &StatusError{Status: res.StatusCode}
	if seconds, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && seconds > 0 {
		se.RetryAfter = time.Duration(seconds) * time.Second
	}
	var ne ntfyError
	if json.Unmarshal(body, &ne) == nil {
		se.Code = ne.Code
		se.Text = strings.TrimSpace(ne.Error)
		// Only pass on links to ntfy's documentation, never an arbitrary URL from the server.
		// Other ntfy.sh URLs are topics.
		if strings.HasPrefix(ne.Link, "https://ntfy.sh/docs/") || strings.HasPrefix(ne.Link, "https://docs.ntfy.sh/") {
			se.Link = ne.Link
		}
	}
	return se
}

// UnansweredError means that a connection to the server existed but no answer came back (a timeout or
// a dropped connection), so it is unknown whether the notification was sent.
type UnansweredError struct{ Err error }

func (e *UnansweredError) Error() string {
	return fmt.Sprintf("the ntfy server did not answer the publish request: %v", e.Err)
}

func (e *UnansweredError) Unwrap() error { return e.Err }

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

// Publish sends msg. It returns ErrRedirect, ErrNotNtfy, *StatusError, *UnansweredError or
// *UnreadableError; any other error means that nothing was sent.
func (c *Client) Publish(ctx context.Context, msg *Message) (*Published, error) {
	// ntfy accepts only 8 KB of JSON by default. The HTML-safe escaping of json.Marshal turns each
	// '<', '>' and '&' into six bytes, which pushes an allowed message over that limit.
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(msg); err != nil {
		return nil, fmt.Errorf("encoding the message: %w", err)
	}

	// Without a connection nothing can have been sent. With one, there is no telling: the hook for a
	// written request is no proof either way, because it can run after Do has already failed.
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.publishURL, &body)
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
		// Drop the method and URL that http.Client puts in front of every error.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		if connected.Load() {
			return nil, &UnansweredError{Err: err}
		}
		return nil, fmt.Errorf("could not reach the ntfy server, so nothing was sent: %w", err)
	}
	defer func() {
		// Drain what is left (bounded) so the keep-alive connection can be reused.
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxResponseBytes))
		res.Body.Close()
	}()

	if res.StatusCode >= 300 && res.StatusCode < 400 {
		return nil, ErrRedirect
	}

	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		// A partly read body still gives a usable status; the parsed body is only extra detail.
		return nil, newStatusError(res, raw)
	}
	if err == nil && len(raw) > maxResponseBytes {
		err = fmt.Errorf("it is larger than %d bytes", maxResponseBytes)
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

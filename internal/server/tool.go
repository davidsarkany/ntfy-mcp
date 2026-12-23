package server

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/davidsarkany/ntfy-mcp/internal/config"
	"github.com/davidsarkany/ntfy-mcp/internal/ntfy"
)

const (
	toolName          = "ntfy_publish_message"
	maxErrorTextBytes = 300
)

type publishTool struct {
	cfg    *config.Config
	ntfy   *ntfy.Client
	logger *slog.Logger
}

func newMCPServer(cfg *config.Config, client *ntfy.Client, logger *slog.Logger, version string) (*mcp.Server, error) {
	schema, err := publishInputSchema()
	if err != nil {
		return nil, fmt.Errorf("building the tool input schema: %w", err)
	}
	outputSchema, err := publishOutputSchema()
	if err != nil {
		return nil, fmt.Errorf("building the tool output schema: %w", err)
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "ntfy-mcp", Title: "ntfy", Version: version}, &mcp.ServerOptions{
		// Only what this server does: by default the SDK also announces logging and tool list changes.
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
	})
	tool := &publishTool{cfg: cfg, ntfy: client, logger: logger}
	mcp.AddTool(server, &mcp.Tool{
		Name:  toolName,
		Title: "Send ntfy notification",
		Description: "Send (or update via sequence_id) a push notification on an ntfy topic. " +
			"Supports title, priority, tags, markdown, click URL, icon, attachment URL, delayed delivery " +
			"and up to 3 'view'/'copy' action buttons.",
		InputSchema:  schema,
		OutputSchema: outputSchema,
		Annotations:  &mcp.ToolAnnotations{DestructiveHint: ptr(true), OpenWorldHint: ptr(true)},
	}, tool.handle)
	return server, nil
}

// handle publishes one message. Returned errors become tool errors (isError) for the model.
func (t *publishTool) handle(ctx context.Context, _ *mcp.CallToolRequest, in publishInput) (*mcp.CallToolResult, publishOutput, error) {
	out, err := t.publish(ctx, &in)
	if err != nil {
		return nil, publishOutput{}, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: describe(out, in.Topic)}}}, *out, nil
}

func (t *publishTool) publish(ctx context.Context, in *publishInput) (*publishOutput, error) {
	if err := validateInput(in); err != nil {
		return nil, err
	}
	topic := in.Topic
	if topic == "" {
		topic = t.cfg.DefaultTopic
	}
	if topic == "" {
		return nil, errors.New("no topic given and no default topic is configured on this server")
	}
	if !t.cfg.AllowedTopics[topic] {
		// Only a caller-supplied topic can end up here, so echoing it reveals nothing secret.
		return nil, fmt.Errorf("topic '%s' is not allowed on this server", in.Topic)
	}

	msg := toNtfyMessage(topic, in)
	if msg.SequenceID == "" {
		// Choosing the ID here, instead of leaving it to ntfy, means it is known even when no answer
		// arrives. A retry that reuses it is still a second delivery, but apps that support updates
		// show it in place of the first.
		msg.SequenceID = rand.Text()
	}
	out := &publishOutput{Status: statusSent}

	sent, err := t.ntfy.Publish(ctx, msg)
	var unreadable *ntfy.UnreadableError
	if errors.As(err, &unreadable) {
		t.logger.Warn("ntfy response unreadable after success", "status", unreadable.Status, "error", unreadable.Err)
		out.Status = statusUnconfirmed
		out.SequenceID = msg.SequenceID
		return out, nil
	}
	if err != nil {
		return nil, t.publishError(err, in.Topic, msg.SequenceID)
	}

	out.ID = sent.ID
	// ntfy confirms the ID it was given. Servers before v2.16 ignore it, and then no ID allows updates.
	out.SequenceID = sent.SequenceID
	if in.Delay != "" && sent.Time > 0 {
		out.Status = statusScheduled
		out.ScheduledFor = formatTime(sent.Time, in.Timezone)
	}
	t.logger.Info("notification "+out.Status, "id", sent.ID)
	return out, nil
}

// describe is the text form of out. callerTopic is the topic the caller named, if any.
func describe(out *publishOutput, callerTopic string) string {
	// Never echo the default topic: on a public ntfy server its name works like a password.
	where := "the default topic"
	if callerTopic != "" {
		where = fmt.Sprintf("topic '%s'", callerTopic)
	}
	update := fmt.Sprintf("sequence_id=%s (pass it back to update this message)", out.SequenceID)
	if out.SequenceID == "" {
		update = "this ntfy server did not confirm a sequence_id, so the message cannot be updated"
	}
	switch out.Status {
	case statusUnconfirmed:
		return fmt.Sprintf("ntfy accepted the notification for %s, but its response could not be read. "+
			"The notification was most likely sent; do not resend it automatically. %s", where, update)
	case statusScheduled:
		return fmt.Sprintf("Scheduled for %s on %s. id=%s, %s", out.ScheduledFor, where, out.ID, update)
	default:
		return fmt.Sprintf("Sent to %s. id=%s, %s", where, out.ID, update)
	}
}

// formatTime formats a Unix time in the caller's time zone, or in UTC when it is not known here.
// The zone makes it visible when an old ntfy server ignored the timezone of the request.
func formatTime(unix int64, timezone string) string {
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		loc = time.UTC
	}
	return time.Unix(unix, 0).In(loc).Format(time.RFC3339)
}

// publishError logs err and turns it into the error shown to the model.
func (t *publishTool) publishError(err error, callerTopic, sequenceID string) error {
	// A retry is always a second delivery. The ID only lets some apps merge the two on the screen.
	maybeSent := fmt.Sprintf("The notification may already have been delivered, and a retry can deliver it twice. "+
		"If you retry anyway, pass sequence_id=%s: the ntfy apps that support updates (Android and web, not iOS) "+
		"then show the retry in place of the first notification", sequenceID)

	var unanswered *ntfy.UnansweredError
	var status *ntfy.StatusError
	switch {
	case errors.As(err, &unanswered):
		t.logger.Warn("ntfy did not answer", "error", unanswered.Err)
		return fmt.Errorf("%w. %s", err, maybeSent)
	case errors.Is(err, ntfy.ErrRedirect):
		t.logger.Warn("ntfy answered with a redirect")
		return errors.New("the ntfy server answered with a redirect, so nothing was published; set NTFY_BASE_URL to the final https:// address of the ntfy server")
	case errors.Is(err, ntfy.ErrNotNtfy):
		t.logger.Warn("ntfy answered with something that is not an ntfy message")
		return errors.New("the server answered, but not with an ntfy message, so the notification was probably not published; check that NTFY_BASE_URL points to an ntfy server")
	case errors.As(err, &status):
		t.logger.Warn("ntfy rejected the message", "status", status.Status, "code", status.Code)
		msg := err.Error()
		// Redact first: a topic name that was cut in half would not be recognized.
		if text := truncate(t.redactTopics(status.Text, callerTopic), maxErrorTextBytes); text != "" {
			msg += ": " + text
		}
		if status.Link != "" {
			msg += " (see " + t.redactTopics(status.Link, callerTopic) + ")"
		}
		switch {
		case status.Status == http.StatusUnauthorized || status.Status == http.StatusForbidden:
			msg += ". The ntfy access token of this server (NTFY_AUTH_TOKEN) is missing, invalid, or not allowed to publish to this topic"
		case status.Status == http.StatusRequestEntityTooLarge:
			msg += ". ntfy limits the size of the whole request, not only of the message; shorten the message or the other fields"
		case status.MaybeSent():
			msg += ". " + maybeSent
		}
		return errors.New(msg)
	default:
		t.logger.Warn("publishing failed", "error", err)
		return err
	}
}

func truncate(s string, maxBytes int) string {
	if len(s) > maxBytes {
		s = s[:maxBytes]
	}
	return strings.ToValidUTF8(s, "")
}

// redactTopics hides every configured topic except the one the caller named itself: on a
// public ntfy server a topic name works like a password. Longer names go first so a name
// that contains another is hidden whole.
func (t *publishTool) redactTopics(text, callerTopic string) string {
	if text == "" {
		return ""
	}
	topics := make([]string, 0, len(t.cfg.AllowedTopics)+1)
	for topic := range t.cfg.AllowedTopics {
		topics = append(topics, topic)
	}
	if t.cfg.DefaultTopic != "" {
		topics = append(topics, t.cfg.DefaultTopic)
	}
	sort.Slice(topics, func(i, j int) bool { return len(topics[i]) > len(topics[j]) })
	for _, topic := range topics {
		if topic != "" && topic != callerTopic {
			text = strings.ReplaceAll(text, topic, "<topic>")
		}
	}
	return text
}

func toNtfyMessage(topic string, in *publishInput) *ntfy.Message {
	msg := &ntfy.Message{
		Topic:      topic,
		Message:    in.Message,
		Title:      in.Title,
		Priority:   in.Priority,
		Tags:       in.Tags,
		Markdown:   in.Markdown,
		Click:      in.Click,
		Icon:       in.Icon,
		Attach:     in.Attach,
		Filename:   in.Filename,
		Delay:      in.Delay,
		Timezone:   in.Timezone,
		SequenceID: in.SequenceID,
	}
	for _, a := range in.Actions {
		msg.Actions = append(msg.Actions, ntfy.Action{Action: a.Action, Label: a.Label, URL: a.URL, Value: a.Value, Clear: a.Clear})
	}
	return msg
}

func ptr[T any](v T) *T { return &v }

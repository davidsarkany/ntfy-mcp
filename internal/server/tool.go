package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/davidsarkany/ntfy-mcp/internal/config"
	"github.com/davidsarkany/ntfy-mcp/internal/ntfy"
)

const toolName = "ntfy_publish_message"

type publishTool struct {
	cfg    *config.Config
	ntfy   *ntfy.Client
	logger *slog.Logger
}

func newMCPServer(cfg *config.Config, client *ntfy.Client, logger *slog.Logger, version string) (*mcp.Server, error) {
	schema, err := publishInputSchema()
	if err != nil {
		return nil, fmt.Errorf("building the tool schema: %w", err)
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "ntfy-mcp", Title: "ntfy", Version: version}, nil)
	tool := &publishTool{cfg: cfg, ntfy: client, logger: logger}
	mcp.AddTool(server, &mcp.Tool{
		Name:  toolName,
		Title: "Send ntfy notification",
		Description: "Send (or update via sequence_id) a push notification on an ntfy topic. " +
			"Supports title, priority, tags, markdown, click URL, icon, attachment URL, delayed delivery " +
			"and up to 3 'view'/'copy' action buttons.",
		InputSchema: schema,
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true), OpenWorldHint: ptr(true)},
	}, tool.handle)
	return server, nil
}

// handle publishes one message. Returned errors become tool errors (isError) for the model.
func (t *publishTool) handle(ctx context.Context, _ *mcp.CallToolRequest, in publishInput) (*mcp.CallToolResult, any, error) {
	if err := validateInput(&in); err != nil {
		return nil, nil, err
	}
	topic := in.Topic
	if topic == "" {
		topic = t.cfg.DefaultTopic
	}
	if topic == "" {
		return nil, nil, errors.New("no topic given and no default topic is configured on this server")
	}
	if !t.cfg.AllowedTopics[topic] {
		// Only a caller-supplied topic can end up here, so echoing it reveals nothing secret.
		return nil, nil, fmt.Errorf("topic '%s' is not allowed on this server", in.Topic)
	}

	sent, err := t.ntfy.Publish(ctx, toNtfyMessage(topic, &in))
	if err != nil {
		return t.publishFailed(err, in.Topic)
	}

	seq := sent.SequenceID
	if seq == "" {
		seq = in.SequenceID
	}
	if seq == "" {
		seq = sent.ID
	}
	// Never echo the default topic: on a public ntfy server its name works like a password.
	where := "the default topic"
	if in.Topic != "" {
		where = fmt.Sprintf("topic '%s'", in.Topic)
	}
	t.logger.Info("notification sent", "id", sent.ID)
	return textResult(fmt.Sprintf("Sent to %s. id=%s, sequence_id=%s (pass it back to update this message)", where, sent.ID, seq)), nil, nil
}

func (t *publishTool) publishFailed(err error, callerTopic string) (*mcp.CallToolResult, any, error) {
	var unreadable *ntfy.UnreadableError
	var status *ntfy.StatusError
	switch {
	case errors.As(err, &unreadable):
		t.logger.Warn("ntfy response unreadable after success", "status", unreadable.Status, "error", unreadable.Err)
		return textResult(err.Error() + ". The notification was most likely sent; do not resend it automatically."), nil, nil
	case errors.Is(err, ntfy.ErrRedirect):
		t.logger.Warn("ntfy answered with a redirect")
		return nil, nil, errors.New("the ntfy server answered with a redirect, so nothing was published; set NTFY_BASE_URL to the final https:// address of the ntfy server")
	case errors.Is(err, ntfy.ErrNotNtfy):
		t.logger.Warn("ntfy answered with something that is not an ntfy message")
		return nil, nil, errors.New("the server answered, but not with an ntfy message, so the notification was probably not published; check that NTFY_BASE_URL points to an ntfy server")
	case errors.As(err, &status):
		t.logger.Warn("ntfy rejected the message", "status", status.Status, "code", status.Code)
		msg := err.Error()
		if text := t.redactTopics(status.Text, callerTopic); text != "" {
			msg += ": " + text
		}
		return nil, nil, errors.New(msg)
	default:
		t.logger.Warn("publishing failed", "error", err)
		return nil, nil, err
	}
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
		SequenceID: in.SequenceID,
	}
	for _, a := range in.Actions {
		msg.Actions = append(msg.Actions, ntfy.Action{Action: a.Action, Label: a.Label, URL: a.URL, Value: a.Value, Clear: a.Clear})
	}
	return msg
}

func textResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

func ptr[T any](v T) *T { return &v }

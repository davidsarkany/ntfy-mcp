package server

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/davidsarkany/ntfy-mcp/internal/ntfy"
)

const (
	maxMessageBytes   = 4096
	maxTitleChars     = 250
	maxTags           = 10
	maxTagChars       = 64
	maxFilenameChars  = 255
	maxDelayChars     = 64
	maxTimezoneChars  = 64
	maxActions        = 3
	maxLabelChars     = 40
	maxCopyValueChars = 1024
	maxURLChars       = 2048
)

// Schemes a notification tap or a "view" button may open. Everything else (intent:, file:, …) is rejected.
var tapURLSchemes = map[string]bool{"https": true, "mailto": true, "tel": true, "geo": true}

const tapURLPattern = `^(https://|mailto:|tel:|geo:)`

// publishInput is the tool input. Optional fields use omitempty, so they are optional in the schema.
type publishInput struct {
	Message    string   `json:"message" jsonschema:"Notification body (at most 4096 bytes)"`
	Topic      string   `json:"topic,omitempty" jsonschema:"Target topic; defaults to the configured default topic"`
	Title      string   `json:"title,omitempty" jsonschema:"Notification title"`
	Priority   int      `json:"priority,omitempty" jsonschema:"1 = min, 3 = default, 5 = max/urgent"`
	Tags       []string `json:"tags,omitempty" jsonschema:"Up to 10 tags; emoji shortcodes like 'warning' render as emoji"`
	Markdown   bool     `json:"markdown,omitempty" jsonschema:"Render the body as Markdown"`
	Click      string   `json:"click,omitempty" jsonschema:"URL opened when the notification is tapped (https:, mailto:, tel: or geo:)"`
	Icon       string   `json:"icon,omitempty" jsonschema:"https URL of a JPEG or PNG icon"`
	Attach     string   `json:"attach,omitempty" jsonschema:"https URL of a file to attach"`
	Filename   string   `json:"filename,omitempty" jsonschema:"Display name of the attached file; only together with attach"`
	Delay      string   `json:"delay,omitempty" jsonschema:"Schedule delivery, normally 10 seconds to 3 days ahead: a duration ('30m', '2h'), a time ('tomorrow 9am'; set timezone too), an RFC 3339 time, or a Unix timestamp"`
	Timezone   string   `json:"timezone,omitempty" jsonschema:"IANA time zone for a delay like 'tomorrow 9am', e.g. 'Europe/Budapest'; without it the ntfy server's own zone applies, often UTC. ntfy servers before v2.29 ignore it, so check the delivery time in the result"`
	SequenceID string   `json:"sequence_id,omitempty" jsonschema:"Set it to the sequence_id of an earlier message to update that message. The ntfy apps for Android and web then replace the notification; iOS does not support this"`
	Actions    []action `json:"actions,omitempty" jsonschema:"Up to 3 buttons: 'view' opens a URL, 'copy' copies text to the clipboard"`
}

type action struct {
	Action string `json:"action" jsonschema:"'view' or 'copy'"`
	Label  string `json:"label" jsonschema:"Button label"`
	URL    string `json:"url,omitempty" jsonschema:"For 'view': URL to open (https:, mailto:, tel: or geo:)"`
	Value  string `json:"value,omitempty" jsonschema:"For 'copy': text copied to the clipboard"`
	Clear  bool   `json:"clear,omitempty" jsonschema:"Dismiss the notification after tapping"`
}

// publishOutput is the structured result of a call that did not fail. It never names the topic.
type publishOutput struct {
	Status       string `json:"status" jsonschema:"'sent', 'scheduled', or 'unconfirmed' (most likely sent, but the answer of ntfy was unreadable; do not resend)"`
	ID           string `json:"id,omitempty" jsonschema:"Message ID; missing when unconfirmed"`
	SequenceID   string `json:"sequence_id,omitempty" jsonschema:"Pass it to a later call to update this message; missing when the ntfy server does not support updates"`
	ScheduledFor string `json:"scheduled_for,omitempty" jsonschema:"RFC 3339 delivery time of a scheduled message"`
}

const (
	statusSent        = "sent"
	statusScheduled   = "scheduled"
	statusUnconfirmed = "unconfirmed"
)

func publishOutputSchema() (*jsonschema.Schema, error) {
	s, err := jsonschema.For[publishOutput](nil)
	if err != nil {
		return nil, err
	}
	s.Properties["status"].Enum = []any{statusSent, statusScheduled, statusUnconfirmed}
	return s, nil
}

// publishInputSchema is the schema inferred from publishInput, tightened with the limits that
// validateInput enforces, so clients see them and the SDK rejects bad input early.
func publishInputSchema() (*jsonschema.Schema, error) {
	s, err := jsonschema.For[publishInput](nil)
	if err != nil {
		return nil, err
	}
	p := s.Properties
	act := p["actions"].Items
	if p["tags"].Items == nil || act == nil {
		return nil, errors.New("unexpected inferred schema for tags/actions")
	}

	// The limit is in bytes, which JSON Schema cannot express; no valid message has more characters.
	p["message"].MinLength, p["message"].MaxLength = ptr(1), ptr(maxMessageBytes)
	p["topic"].Pattern = ntfy.TopicPattern
	p["title"].MaxLength = ptr(maxTitleChars)
	p["priority"].Minimum, p["priority"].Maximum = ptr(1.0), ptr(5.0)
	p["tags"].MaxItems = ptr(maxTags)
	p["tags"].Items.MinLength, p["tags"].Items.MaxLength = ptr(1), ptr(maxTagChars)
	p["click"].Pattern, p["click"].MaxLength = tapURLPattern, ptr(maxURLChars)
	p["icon"].Pattern, p["icon"].MaxLength = "^https://", ptr(maxURLChars)
	p["attach"].Pattern, p["attach"].MaxLength = "^https://", ptr(maxURLChars)
	p["filename"].MaxLength = ptr(maxFilenameChars)
	p["delay"].MaxLength = ptr(maxDelayChars)
	p["timezone"].MaxLength = ptr(maxTimezoneChars)
	p["sequence_id"].Pattern = ntfy.TopicPattern
	p["actions"].MaxItems = ptr(maxActions)
	act.Properties["action"].Enum = []any{"view", "copy"}
	act.Properties["label"].MinLength, act.Properties["label"].MaxLength = ptr(1), ptr(maxLabelChars)
	act.Properties["url"].Pattern, act.Properties["url"].MaxLength = tapURLPattern, ptr(maxURLChars)
	act.Properties["value"].MaxLength = ptr(maxCopyValueChars)
	return s, nil
}

// validateInput enforces every rule, independently of the schema.
func validateInput(in *publishInput) error {
	switch {
	case strings.TrimSpace(in.Message) == "":
		// ntfy trims the message and would send the word "triggered" instead.
		return errors.New("message must not be empty or only whitespace")
	case len(in.Message) > maxMessageBytes:
		return fmt.Errorf("message is longer than %d bytes", maxMessageBytes)
	case in.Topic != "" && !ntfy.ValidTopic(in.Topic):
		return errors.New("topic must be 1-64 letters, digits, '-' or '_'")
	case utf8.RuneCountInString(in.Title) > maxTitleChars:
		return fmt.Errorf("title is longer than %d characters", maxTitleChars)
	case in.Priority != 0 && (in.Priority < 1 || in.Priority > 5):
		return errors.New("priority must be between 1 and 5")
	case len(in.Tags) > maxTags:
		return fmt.Errorf("at most %d tags are allowed", maxTags)
	case utf8.RuneCountInString(in.Filename) > maxFilenameChars:
		return fmt.Errorf("filename is longer than %d characters", maxFilenameChars)
	case in.Filename != "" && in.Attach == "":
		// ntfy would treat the message text as the content of a file with this name.
		return errors.New("filename needs attach: it is the display name of the attached file")
	case utf8.RuneCountInString(in.Delay) > maxDelayChars:
		return fmt.Errorf("delay is longer than %d characters", maxDelayChars)
	case utf8.RuneCountInString(in.Timezone) > maxTimezoneChars:
		return fmt.Errorf("timezone is longer than %d characters", maxTimezoneChars)
	case in.SequenceID != "" && !ntfy.ValidTopic(in.SequenceID):
		return errors.New("sequence_id must be 1-64 letters, digits, '-' or '_'")
	case len(in.Actions) > maxActions:
		return fmt.Errorf("at most %d actions are allowed", maxActions)
	}
	for _, tag := range in.Tags {
		if n := utf8.RuneCountInString(tag); n < 1 || n > maxTagChars {
			return fmt.Errorf("tags must be 1-%d characters long", maxTagChars)
		}
	}
	if in.Click != "" && !isTapURL(in.Click) {
		return errors.New("click must be an https:, mailto:, tel: or geo: URL")
	}
	if in.Icon != "" && !isHTTPSURL(in.Icon) {
		return errors.New("icon must be an https:// URL")
	}
	if in.Attach != "" && !isHTTPSURL(in.Attach) {
		return errors.New("attach must be an https:// URL")
	}
	for i, a := range in.Actions {
		if n := utf8.RuneCountInString(a.Label); n < 1 || n > maxLabelChars {
			return fmt.Errorf("action %d: label must be 1-%d characters long", i+1, maxLabelChars)
		}
		switch a.Action {
		case "view":
			if !isTapURL(a.URL) {
				return fmt.Errorf("action %d: 'view' needs a url (https:, mailto:, tel: or geo:)", i+1)
			}
			if a.Value != "" {
				return fmt.Errorf("action %d: 'view' does not take a value", i+1)
			}
		case "copy":
			if n := utf8.RuneCountInString(a.Value); n < 1 || n > maxCopyValueChars {
				return fmt.Errorf("action %d: 'copy' needs a value of 1-%d characters", i+1, maxCopyValueChars)
			}
			if a.URL != "" {
				return fmt.Errorf("action %d: 'copy' does not take a url", i+1)
			}
		default:
			return fmt.Errorf("action %d: action must be 'view' or 'copy'", i+1)
		}
	}
	return nil
}

func isTapURL(raw string) bool {
	if utf8.RuneCountInString(raw) > maxURLChars {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || !tapURLSchemes[u.Scheme] {
		return false
	}
	return u.Scheme != "https" || u.Host != ""
}

func isHTTPSURL(raw string) bool {
	if utf8.RuneCountInString(raw) > maxURLChars {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != ""
}

package server

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestValidateInput(t *testing.T) {
	const prefix = "https://example.com/"
	urlAtLimit := prefix + strings.Repeat("é", maxURLChars-len(prefix))
	ok := func(mod func(*publishInput)) publishInput {
		in := publishInput{Message: "hello"}
		mod(&in)
		return in
	}
	tests := []struct {
		name    string
		in      publishInput
		wantErr string // empty: valid
	}{
		{"minimal", ok(func(*publishInput) {}), ""},
		{"empty message", publishInput{}, "message must not be empty"},
		{"blank message", publishInput{Message: " \n\t"}, "only whitespace"},
		{"message at limit", ok(func(in *publishInput) { in.Message = strings.Repeat("a", maxMessageBytes) }), ""},
		{"message too long in bytes", ok(func(in *publishInput) { in.Message = strings.Repeat("é", maxMessageBytes/2+1) }), "longer than 4096 bytes"},
		{"bad topic", ok(func(in *publishInput) { in.Topic = "a/b" }), "topic must be"},
		{"title too long", ok(func(in *publishInput) { in.Title = strings.Repeat("x", maxTitleChars+1) }), "title is longer"},
		{"priority low", ok(func(in *publishInput) { in.Priority = -1 }), "priority"},
		{"priority high", ok(func(in *publishInput) { in.Priority = 6 }), "priority"},
		{"priority ok", ok(func(in *publishInput) { in.Priority = 5 }), ""},
		{"too many tags", ok(func(in *publishInput) { in.Tags = make([]string, maxTags+1) }), "at most 10 tags"},
		{"empty tag", ok(func(in *publishInput) { in.Tags = []string{""} }), "tags must be"},
		{"click https", ok(func(in *publishInput) { in.Click = "https://example.com/x" }), ""},
		{"click at character limit", ok(func(in *publishInput) { in.Click = urlAtLimit }), ""},
		{"click over character limit", ok(func(in *publishInput) { in.Click = urlAtLimit + "é" }), "click must be"},
		{"attach at character limit", ok(func(in *publishInput) { in.Attach = urlAtLimit }), ""},
		{"attach over character limit", ok(func(in *publishInput) { in.Attach = urlAtLimit + "é" }), "attach must be"},
		{"attach with filename", ok(func(in *publishInput) { in.Attach, in.Filename = "https://example.com/a", "a.txt" }), ""},
		{"filename without attach", ok(func(in *publishInput) { in.Filename = "a.txt" }), "filename needs attach"},
		{"timezone too long", ok(func(in *publishInput) { in.Timezone = strings.Repeat("x", maxTimezoneChars+1) }), "timezone is longer"},
		{"click mailto", ok(func(in *publishInput) { in.Click = "mailto:a@example.com" }), ""},
		{"click intent", ok(func(in *publishInput) { in.Click = "intent://x#Intent;end" }), "click must be"},
		{"click http", ok(func(in *publishInput) { in.Click = "http://example.com" }), "click must be"},
		{"click https without host", ok(func(in *publishInput) { in.Click = "https:///path" }), "click must be"},
		{"icon http", ok(func(in *publishInput) { in.Icon = "http://example.com/i.png" }), "icon must be"},
		{"attach file", ok(func(in *publishInput) { in.Attach = "file:///etc/passwd" }), "attach must be"},
		{"bad sequence id", ok(func(in *publishInput) { in.SequenceID = "a b" }), "sequence_id must be"},
		{"too many actions", ok(func(in *publishInput) { in.Actions = make([]action, maxActions+1) }), "at most 3 actions"},
		{"view geo", ok(func(in *publishInput) { in.Actions = []action{{Action: "view", Label: "Map", URL: "geo:47.5,19.04"}} }), ""},
		{"view file", ok(func(in *publishInput) { in.Actions = []action{{Action: "view", Label: "x", URL: "file:///etc/passwd"}} }), "'view' needs a url"},
		{"view with value", ok(func(in *publishInput) {
			in.Actions = []action{{Action: "view", Label: "x", URL: "https://example.com", Value: "v"}}
		}), "does not take a value"},
		{"copy ok", ok(func(in *publishInput) { in.Actions = []action{{Action: "copy", Label: "Code", Value: "123456"}} }), ""},
		{"copy without value", ok(func(in *publishInput) { in.Actions = []action{{Action: "copy", Label: "x"}} }), "'copy' needs a value"},
		{"copy with url", ok(func(in *publishInput) {
			in.Actions = []action{{Action: "copy", Label: "x", Value: "v", URL: "https://example.com"}}
		}), "does not take a url"},
		{"http action", ok(func(in *publishInput) {
			in.Actions = []action{{Action: "http", Label: "x", URL: "https://example.com"}}
		}), "must be 'view' or 'copy'"},
		{"empty label", ok(func(in *publishInput) { in.Actions = []action{{Action: "copy", Value: "v"}} }), "label must be"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateInput(&tt.in)
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestPublishInputSchema(t *testing.T) {
	s, err := publishInputSchema()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Required) != 1 || doc.Required[0] != "message" {
		t.Errorf("required = %v, want [message]", doc.Required)
	}
	for _, want := range []string{`"maximum":5`, `"maxItems":3`, `"enum":["view","copy"]`, `"pattern":"^(https://|mailto:|tel:|geo:)"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("schema lacks %s:\n%s", want, raw)
		}
	}
}

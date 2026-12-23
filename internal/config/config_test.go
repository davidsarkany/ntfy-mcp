package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testToken = "0123456789abcdef0123456789abcdef"

func envFrom(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadValid(t *testing.T) {
	cfg, err := Load(envFrom(map[string]string{
		"MCP_AUTH_TOKEN":      "  " + testToken + "\n",
		"NTFY_DEFAULT_TOPIC":  " secret-topic ",
		"NTFY_ALLOWED_TOPICS": "a, b ,,c",
		"NTFY_AUTH_TOKEN":     " tk_x ",
		"NTFY_BASE_URL":       "https://ntfy.example.com/",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AuthToken != testToken || cfg.NtfyToken != "tk_x" || cfg.DefaultTopic != "secret-topic" {
		t.Errorf("values not trimmed: %+v", cfg)
	}
	if cfg.NtfyBaseURL != "https://ntfy.example.com" {
		t.Errorf("NtfyBaseURL = %q", cfg.NtfyBaseURL)
	}
	if cfg.ListenAddr != DefaultListenAddr {
		t.Errorf("ListenAddr = %q", cfg.ListenAddr)
	}
	for _, topic := range []string{"secret-topic", "a", "b", "c"} {
		if !cfg.AllowedTopics[topic] {
			t.Errorf("topic %q not allowed", topic)
		}
	}
	if len(cfg.AllowedTopics) != 4 {
		t.Errorf("AllowedTopics = %v", cfg.AllowedTopics)
	}
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(envFrom(map[string]string{"MCP_AUTH_TOKEN": testToken, "NTFY_DEFAULT_TOPIC": "t"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NtfyBaseURL != "https://ntfy.sh" {
		t.Errorf("NtfyBaseURL = %q", cfg.NtfyBaseURL)
	}
}

func TestLoadErrors(t *testing.T) {
	base := map[string]string{"MCP_AUTH_TOKEN": testToken, "NTFY_DEFAULT_TOPIC": "t"}
	tests := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{"missing token", map[string]string{"MCP_AUTH_TOKEN": ""}, "MCP_AUTH_TOKEN (or MCP_AUTH_TOKEN_FILE) is required"},
		{"short token", map[string]string{"MCP_AUTH_TOKEN": "short"}, "at least 32 characters"},
		{"no topics", map[string]string{"NTFY_DEFAULT_TOPIC": ""}, "set NTFY_DEFAULT_TOPIC and/or NTFY_ALLOWED_TOPICS"},
		{"invalid default topic", map[string]string{"NTFY_DEFAULT_TOPIC": "bad topic"}, "NTFY_DEFAULT_TOPIC is not a valid topic name"},
		{"invalid allowed topic", map[string]string{"NTFY_ALLOWED_TOPICS": "ok,bad/topic"}, "entry 2 is not a valid topic name"},
		{"plain http", map[string]string{"NTFY_BASE_URL": "http://ntfy.example.com"}, "must use https://"},
		{"not a URL", map[string]string{"NTFY_BASE_URL": "ntfy.example.com"}, "must be an absolute https:// URL"},
		{"credentials in URL", map[string]string{"NTFY_BASE_URL": "https://user:pw@ntfy.example.com"}, "must not contain credentials"},
		{"query in URL", map[string]string{"NTFY_BASE_URL": "https://ntfy.example.com/?x=1"}, "must not contain a query"},
		{"bad bool", map[string]string{"NTFY_ALLOW_HTTP": "maybe"}, "NTFY_ALLOW_HTTP"},
		{"line break in token", map[string]string{"MCP_AUTH_TOKEN": testToken + "\n" + testToken}, "MCP_AUTH_TOKEN contains a line break"},
		{"byte order mark in token", map[string]string{"MCP_AUTH_TOKEN": "\ufeff" + testToken}, "MCP_AUTH_TOKEN contains a line break, a byte order mark"},
		{"line break in ntfy token", map[string]string{"NTFY_AUTH_TOKEN": "tk_a\ntk_b"}, "NTFY_AUTH_TOKEN contains a line break"},
		{"token and file", map[string]string{"MCP_AUTH_TOKEN_FILE": "/nonexistent"}, "set either MCP_AUTH_TOKEN or MCP_AUTH_TOKEN_FILE"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := map[string]string{}
			for k, v := range base {
				env[k] = v
			}
			for k, v := range tt.env {
				env[k] = v
			}
			_, err := Load(envFrom(env))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestLoadNeverPrintsTopicNames(t *testing.T) {
	_, err := Load(envFrom(map[string]string{
		"MCP_AUTH_TOKEN":      testToken,
		"NTFY_DEFAULT_TOPIC":  "secret topic",
		"NTFY_ALLOWED_TOPICS": "other/secret",
	}))
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Errorf("error leaks a topic name: %v", err)
	}
}

func TestLoadHTTPAllowed(t *testing.T) {
	for _, env := range []map[string]string{
		{"NTFY_BASE_URL": "http://127.0.0.1:8080"},
		{"NTFY_BASE_URL": "http://localhost"},
		{"NTFY_BASE_URL": "http://[::1]:80"},
		{"NTFY_BASE_URL": "http://ntfy:80", "NTFY_ALLOW_HTTP": "true"},
	} {
		env["MCP_AUTH_TOKEN"] = testToken
		env["NTFY_DEFAULT_TOPIC"] = "t"
		if _, err := Load(envFrom(env)); err != nil {
			t.Errorf("%v: %v", env, err)
		}
	}
}

func TestLoadSecretFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(testToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(envFrom(map[string]string{"MCP_AUTH_TOKEN_FILE": path, "NTFY_DEFAULT_TOPIC": "t"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AuthToken != testToken {
		t.Errorf("AuthToken = %q", cfg.AuthToken)
	}
}

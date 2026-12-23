// Package config loads and validates the server configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/davidsarkany/ntfy-mcp/internal/ntfy"
)

const (
	// DefaultListenAddr is used when LISTEN_ADDR is not set.
	DefaultListenAddr = ":8080"

	defaultNtfyBaseURL = "https://ntfy.sh"
	minAuthTokenLength = 32
)

// Config is the server configuration.
type Config struct {
	ListenAddr    string
	AuthToken     string // bearer token MCP clients must send
	NtfyBaseURL   string // without trailing slash
	NtfyToken     string // optional ntfy access token
	DefaultTopic  string // optional; used when a call names no topic
	AllowedTopics map[string]bool
}

// Load reads the configuration through getenv (os.Getenv in production).
// Every value is trimmed, so stray whitespace in a pasted secret cannot break anything.
// All problems are reported at once.
func Load(getenv func(string) string) (*Config, error) {
	var errs []error
	secret := func(name string) string {
		value, err := readSecret(getenv, name)
		if err != nil {
			errs = append(errs, err)
		}
		return value
	}

	cfg := &Config{
		ListenAddr:    strings.TrimSpace(getenv("LISTEN_ADDR")),
		AuthToken:     secret("MCP_AUTH_TOKEN"),
		NtfyToken:     secret("NTFY_AUTH_TOKEN"),
		DefaultTopic:  strings.TrimSpace(getenv("NTFY_DEFAULT_TOPIC")),
		AllowedTopics: map[string]bool{},
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = DefaultListenAddr
	}

	switch {
	case cfg.AuthToken == "":
		errs = append(errs, errors.New("MCP_AUTH_TOKEN (or MCP_AUTH_TOKEN_FILE) is required; generate one with: openssl rand -hex 32"))
	case len(cfg.AuthToken) < minAuthTokenLength:
		errs = append(errs, fmt.Errorf("MCP_AUTH_TOKEN must be at least %d characters long; generate one with: openssl rand -hex 32", minAuthTokenLength))
	}

	// An HTTP header cannot carry control characters, and clients encode non-ASCII characters in
	// different ways. Such a token would only show up as requests that keep failing.
	if !printableASCII(cfg.AuthToken) {
		errs = append(errs, errors.New("MCP_AUTH_TOKEN contains a line break, a byte order mark or another character that is not printable ASCII"))
	}
	if !printableASCII(cfg.NtfyToken) {
		errs = append(errs, errors.New("NTFY_AUTH_TOKEN contains a line break, a byte order mark or another character that is not printable ASCII"))
	}

	allowHTTP, err := parseBool(getenv("NTFY_ALLOW_HTTP"))
	if err != nil {
		errs = append(errs, fmt.Errorf("NTFY_ALLOW_HTTP: %w", err))
	}
	baseURL, err := parseNtfyBaseURL(strings.TrimSpace(getenv("NTFY_BASE_URL")), allowHTTP)
	if err != nil {
		errs = append(errs, err)
	}
	cfg.NtfyBaseURL = baseURL

	// Topic names are never included in error messages: on a public ntfy server they work like passwords.
	if cfg.DefaultTopic != "" {
		if ntfy.ValidTopic(cfg.DefaultTopic) {
			cfg.AllowedTopics[cfg.DefaultTopic] = true
		} else {
			errs = append(errs, errors.New("NTFY_DEFAULT_TOPIC is not a valid topic name (1-64 letters, digits, '-' or '_')"))
		}
	}
	for i, topic := range strings.Split(getenv("NTFY_ALLOWED_TOPICS"), ",") {
		topic = strings.TrimSpace(topic)
		if topic == "" {
			continue
		}
		if !ntfy.ValidTopic(topic) {
			errs = append(errs, fmt.Errorf("NTFY_ALLOWED_TOPICS entry %d is not a valid topic name (1-64 letters, digits, '-' or '_')", i+1))
			continue
		}
		cfg.AllowedTopics[topic] = true
	}
	if len(cfg.AllowedTopics) == 0 && cfg.DefaultTopic == "" {
		errs = append(errs, errors.New("set NTFY_DEFAULT_TOPIC and/or NTFY_ALLOWED_TOPICS"))
	}

	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return cfg, nil
}

// readSecret returns the value of name, or the trimmed contents of the file named by name_FILE
// (for Docker secrets). Setting both is an error.
func readSecret(getenv func(string) string, name string) (string, error) {
	value := strings.TrimSpace(getenv(name))
	file := strings.TrimSpace(getenv(name + "_FILE"))
	if file == "" {
		return value, nil
	}
	if value != "" {
		return "", fmt.Errorf("set either %s or %s_FILE, not both", name, name)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("reading %s_FILE: %w", name, err)
	}
	return strings.TrimSpace(string(data)), nil
}

// parseNtfyBaseURL accepts https:// URLs. Plain http:// is only accepted for loopback hosts,
// or when explicitly allowed (an ntfy container on a private Docker network).
func parseNtfyBaseURL(raw string, allowHTTP bool) (string, error) {
	if raw == "" {
		raw = defaultNtfyBaseURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", errors.New("NTFY_BASE_URL must be an absolute https:// URL")
	}
	if u.User != nil {
		return "", errors.New("NTFY_BASE_URL must not contain credentials; use NTFY_AUTH_TOKEN")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("NTFY_BASE_URL must not contain a query or fragment")
	}
	if u.Scheme == "http" && !allowHTTP && !isLoopbackHost(u.Hostname()) {
		return "", errors.New("NTFY_BASE_URL must use https:// (plain http is only allowed for localhost, or with NTFY_ALLOW_HTTP=true on a private network)")
	}
	return strings.TrimRight(raw, "/"), nil
}

func printableASCII(s string) bool {
	for i := range len(s) {
		if s[i] < ' ' || s[i] > '~' {
			return false
		}
	}
	return true
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func parseBool(value string) (bool, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return false, nil
	}
	return strconv.ParseBool(value)
}

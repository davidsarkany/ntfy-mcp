// Package server exposes the ntfy_publish_message MCP tool over Streamable HTTP,
// protected by a bearer token.
package server

import (
	"fmt"
	"log/slog"
	"net/http"

	"github.com/davidsarkany/ntfy-mcp/internal/config"
	"github.com/davidsarkany/ntfy-mcp/internal/ntfy"
)

// New returns the HTTP handler of the server: the MCP endpoint at /mcp and a health check at /healthz.
// version is reported to MCP clients.
func New(cfg *config.Config, client *ntfy.Client, logger *slog.Logger, version string) (http.Handler, error) {
	mcpServer, err := newMCPServer(cfg, client, logger, version)
	if err != nil {
		return nil, fmt.Errorf("building the MCP server: %w", err)
	}
	return newHTTPHandler(cfg.AuthToken, mcpServer, logger), nil
}

# Working on ntfy-mcp

This stateless Go service exposes one MCP tool, `ntfy_publish_message`, over Streamable HTTP. It publishes notifications to ntfy; ntfy owns message storage and delivery.

## Where to make changes

- `cmd/ntfy-mcp/`: process startup, graceful shutdown, and the `healthcheck` subcommand.
- `internal/config/`: environment parsing, secret-file support, and validation. When changing a setting, update `deployments/.env.example` and the configuration table in `README.md`.
- `internal/server/`: `http.go` handles routing and authentication; `input.go` defines the tool input and its validation; `tool.go` selects the topic, calls ntfy, and builds the MCP result.
- `internal/ntfy/`: the outbound publish request and ntfy response handling. For a new tool parameter, trace it from the input schema through to the outgoing request and update the parameter table in `README.md`.

## Behavior to preserve

- `/mcp` requires a bearer token and rejects requests carrying a browser `Origin`. `/healthz` is an unauthenticated health probe.
- Publish only to configured topics. When the caller omits `topic`, keep the resolved default topic out of tool results and errors: knowing its name can grant access on a public ntfy server.
- Keep outbound HTTPS as the default. Plain HTTP requires `NTFY_ALLOW_HTTP`; never follow redirects with the publish client.
- An unreadable response after an HTTP success can mean the notification was sent. Preserve that distinction in the tool result so a client does not retry and send a duplicate.

## Local checks

Use the Go version specified in `go.mod` or newer. From the repository root:

```sh
go build ./cmd/ntfy-mcp
go test ./...
go vet ./...
```

For publish behavior, follow `internal/server/server_test.go`: exercise the tool with an MCP client and a fake ntfy server so tests need no live topic or credentials. CI also checks `gofmt -l .`, runs `go test -race ./...`, and scans dependencies with `govulncheck`; see `.github/workflows/ci.yml` for the exact commands.

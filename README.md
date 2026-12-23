# ntfy-mcp

[![CI](https://github.com/davidsarkany/ntfy-mcp/actions/workflows/ci.yml/badge.svg)](https://github.com/davidsarkany/ntfy-mcp/actions/workflows/ci.yml)
[![Image](https://img.shields.io/badge/image-ghcr.io%2Fdavidsarkany%2Fntfy--mcp-blue?logo=docker)](https://github.com/davidsarkany/ntfy-mcp/pkgs/container/ntfy-mcp)
[![License: MIT](https://img.shields.io/badge/license-MIT-green)](LICENSE)

A small, single-tool [MCP](https://modelcontextprotocol.io) server written in Go that lets AI
assistants send push notifications to your phone through [ntfy](https://ntfy.sh).

- One tool, `ntfy_publish_message`, with titles, priorities, tags, Markdown, click URLs, icons,
  attachments, scheduled delivery, message updates and action buttons.
- Honest about uncertain deliveries: when ntfy does not answer, the result says that the notification
  may have arrived, instead of inviting a blind retry.
- Self-hosted: a ~20 MB distroless Docker image (amd64 and arm64) that runs behind your own
  reverse proxy and authenticates clients with a bearer token.
- Stateless: it stores nothing; ntfy keeps the messages.
- Built on the official [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk).

## Contents

- [The tool](#the-tool)
- [Security](#security)
- [Quick start](#quick-start)
- [Configuration](#configuration)
- [Reverse proxy](#reverse-proxy)
- [Connecting MCP clients](#connecting-mcp-clients)
- [Docker image](#docker-image)
- [Development](#development)

## The tool

`ntfy_publish_message` sends one notification. Only `message` is required.

| Parameter | Description |
| --- | --- |
| `message` | Notification body, at most 4096 bytes; must not be blank |
| `topic` | Target topic; defaults to `NTFY_DEFAULT_TOPIC`. Must be an allowed topic |
| `title` | Notification title |
| `priority` | 1 (min) … 3 (default) … 5 (max/urgent) |
| `tags` | Up to 10 tags; emoji shortcodes such as `warning` or `white_check_mark` render as emoji |
| `markdown` | Render the body as Markdown |
| `click` | URL opened when the notification is tapped (`https:`, `mailto:`, `tel:` or `geo:`) |
| `icon` | `https://` URL of a JPEG or PNG icon |
| `attach`, `filename` | `https://` URL of a file to attach, and its display name (only together with `attach`) |
| `delay` | Scheduled delivery, e.g. `30m`, `2h`, `tomorrow 9am`, an RFC 3339 time¹ or a Unix timestamp; ntfy allows 10 seconds to 3 days by default |
| `timezone` | IANA time zone for a `delay` such as `tomorrow 9am`, e.g. `Europe/Budapest`¹; without it the ntfy server's own zone applies |
| `sequence_id` | Update an earlier message with the `sequence_id` from its result² |
| `actions` | Up to 3 buttons: `view` opens a URL, `copy` copies a value to the clipboard |

¹ Needs ntfy v2.29 or newer. Older servers ignore `timezone`, which shows in the
delivery time of the result.

² Needs ntfy v2.16 or newer. ntfy keeps both messages; its
[Android and web apps](https://docs.ntfy.sh/publish/#updating-deleting-notifications) then show the
new one in place of the old one. The iOS app does not support this.

A successful call returns a short text and the same data as structured content:

| Field | Description |
| --- | --- |
| `status` | `sent`, `scheduled`, or `unconfirmed`: ntfy accepted the message but its answer was unreadable, so it was most likely sent and must not be resent |
| `id` | ntfy message ID; missing when `unconfirmed` |
| `sequence_id` | Pass it to a later call to update this message; missing when the ntfy server does not support updates |
| `scheduled_for` | Delivery time of a `scheduled` message, in the requested time zone or UTC |

An error says so when the notification may have been sent anyway, for example after a timeout. A
retry can then deliver it twice; ntfy has no way to prevent that. The error includes a `sequence_id`
that at least lets the Android and web apps show the retry in place of the first notification.
Rate-limit errors say how long to wait when ntfy tells.

ntfy also limits the whole request, by default to 8 KB, so a long message combined with long URLs or
many quotes and line breaks can be rejected although each field is within its limit.

Intentionally left out: email, phone call, `http` and `broadcast` actions, reading or deleting
messages, and interactive confirmation (elicitation).

## Security

- Every request to `/mcp` needs `Authorization: Bearer <MCP_AUTH_TOKEN>`. The token must be at
  least 32 characters, the server refuses to start without one, and it is compared in constant time.
- Requests that carry a browser `Origin` header are rejected with 403, so web pages cannot call the tool.
- Only `/mcp` and `/healthz` (health check, no data) respond; everything else is 404.
- Only configured topics can be used, and the default topic name is never sent back to the client.
- Tap targets accept only `https:`, `mailto:`, `tel:` and `geo:` URLs; `icon` and `attach` must be `https://`.
- ntfy is called over https only (see `NTFY_ALLOW_HTTP` for private networks), and redirects are
  never followed, so the ntfy token cannot leak to another host.
- The image is distroless and runs as a non-root user; the compose file also makes the container
  read-only, drops all Linux capabilities and publishes the port on `127.0.0.1` only.

**Client support:** any MCP client that can send a fixed `Authorization` header works, among them
Claude Code, Claude Desktop (via `mcp-remote`) and
[custom connectors](https://claude.com/docs/connectors/custom/add-unlisted#authenticate-with-request-headers) on claude.ai. OAuth is
deliberately not implemented.

## Quick start

You need Docker with the Compose plugin and an ntfy topic. On the server:

```bash
mkdir ntfy-mcp && cd ntfy-mcp
curl -fsSLO https://raw.githubusercontent.com/davidsarkany/ntfy-mcp/main/deployments/compose.yaml
curl -fsSL -o .env https://raw.githubusercontent.com/davidsarkany/ntfy-mcp/main/deployments/.env.example
```

Edit `.env` and set at least these two values:

```bash
MCP_AUTH_TOKEN=...       # openssl rand -hex 32
NTFY_DEFAULT_TOPIC=...   # openssl rand -hex 16, then subscribe to it in the ntfy app
```

Start it and check that it answers:

```bash
docker compose up -d
docker compose logs              # JSON logs; look for "ntfy-mcp started"
curl http://127.0.0.1:8080/healthz              # ok
curl -i -X POST http://127.0.0.1:8080/mcp       # 401 Unauthorized (no token)
```

To update: `docker compose pull && docker compose up -d`.

Without Compose, the equivalent `docker run` is:

```bash
docker run -d --name ntfy-mcp --restart unless-stopped --stop-timeout 25 --env-file .env \
  -p 127.0.0.1:8080:8080 --read-only --cap-drop ALL --security-opt no-new-privileges:true \
  ghcr.io/davidsarkany/ntfy-mcp:latest
```

## Configuration

All settings are environment variables; [`deployments/.env.example`](deployments/.env.example) is
a commented template. Secrets can also be read from a file by appending `_FILE` to the name
(for Docker secrets), e.g. `MCP_AUTH_TOKEN_FILE=/run/secrets/mcp_token`.

| Variable | Required | Description |
| --- | --- | --- |
| `MCP_AUTH_TOKEN` | yes | Bearer token clients must send; at least 32 characters |
| `NTFY_DEFAULT_TOPIC` | yes³ | Topic used when a call names none |
| `NTFY_ALLOWED_TOPICS` | no | Comma-separated list of additional allowed topics |
| `NTFY_BASE_URL` | no | ntfy server URL; defaults to `https://ntfy.sh` |
| `NTFY_AUTH_TOKEN` | no | ntfy access token, sent as `Authorization: Bearer …` |
| `NTFY_ALLOW_HTTP` | no | `true` allows a plain `http://` `NTFY_BASE_URL`, e.g. an ntfy container on a private Docker network |
| `LISTEN_ADDR` | no | Listen address inside the container; defaults to `:8080` |

³ At least one of `NTFY_DEFAULT_TOPIC` and `NTFY_ALLOWED_TOPICS` must be set.

On ntfy.sh, topics are public: anyone who knows a topic name can read and publish to it. Treat
the topic name like a password and use a long random one. ntfy.sh rate-limits by client IP
unless your account has a paid tier.

## Reverse proxy

Expose the server over HTTPS through your reverse proxy. Only the `/mcp` path needs to be public.

Caddy (obtains a certificate automatically):

```caddyfile
mcp.example.com {
	handle /mcp {
		reverse_proxy 127.0.0.1:8080
	}
	respond 404
}
```

nginx:

```nginx
location = /mcp {
    proxy_pass http://127.0.0.1:8080;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_read_timeout 60s;
}
```

If the reverse proxy also runs in Docker, remove `ports` from `compose.yaml`, attach both
containers to a shared network, and proxy to `ntfy-mcp:8080`.

## Connecting MCP clients

The endpoint is `https://mcp.example.com/mcp`.

**Claude Code:**

```bash
claude mcp add --transport http ntfy https://mcp.example.com/mcp \
  --header "Authorization: Bearer <MCP_AUTH_TOKEN>"
```

**claude.ai:** add a custom connector with the endpoint URL and, under *Request headers*, the header
`Authorization` with the value `Bearer <MCP_AUTH_TOKEN>`.

**Claude Desktop** (`claude_desktop_config.json`, via [`mcp-remote`](https://www.npmjs.com/package/mcp-remote)):

```json
{
  "mcpServers": {
    "ntfy": {
      "command": "npx",
      "args": ["-y", "mcp-remote", "https://mcp.example.com/mcp", "--header", "Authorization:${NTFY_MCP_AUTH}"],
      "env": { "NTFY_MCP_AUTH": "Bearer <MCP_AUTH_TOKEN>" }
    }
  }
}
```

The header value goes through an environment variable because some systems mangle spaces in
command-line arguments.

## Docker image

Images are built by [GitHub Actions](.github/workflows/ci.yml) for `linux/amd64` and
`linux/arm64` and published to `ghcr.io/davidsarkany/ntfy-mcp`:

| Tag | Points to |
| --- | --- |
| `latest`, `main` | The newest commit on `main` |
| `1.2.3`, `1.2`, `1` | Release `v1.2.3` and the newest release in that minor/major line |
| `sha-abc1234` | A specific commit |

For a stable setup, pin a release tag (for example `ghcr.io/davidsarkany/ntfy-mcp:1`) instead of `latest`.

## Development

Requires Go 1.25 or newer, or only Docker:

```bash
go test ./...      # unit tests and end-to-end tests (fake ntfy server, real MCP client)
go vet ./...
docker run --rm -v "$PWD:/src" -w /src golang:1.27 go test -race ./...   # without a local Go
MCP_AUTH_TOKEN=$(openssl rand -hex 32) NTFY_DEFAULT_TOPIC=my-test-topic go run ./cmd/ntfy-mcp
docker build -f build/package/Dockerfile -t ntfy-mcp .
```

The layout follows the official [Organizing a Go module](https://go.dev/doc/modules/layout) guide
and the common [project-layout](https://github.com/golang-standards/project-layout) conventions:

```
cmd/ntfy-mcp/       main package: startup, graceful shutdown, healthcheck subcommand
internal/config/    environment variables and their validation
internal/ntfy/      ntfy publish client
internal/server/    MCP tool, input validation and the HTTP layer (bearer token, Origin check)
build/package/      Dockerfile
deployments/        Docker Compose file and .env template
.github/            CI workflow and Dependabot configuration
```

Every push and pull request runs `gofmt`, `go vet`, the tests with the race detector and
`govulncheck`, repeats the tests with the oldest supported Go, then builds the image and checks
that an amd64 container of it becomes healthy. Pushes to `main` and version tags also publish it.
To release, tag a commit and push the tag:

```bash
git tag v1.0.0
git push origin v1.0.0
```

## License

[MIT](LICENSE)

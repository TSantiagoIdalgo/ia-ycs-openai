# IA Gateway Plugin for Mattermost

A production-ready Mattermost plugin that connects your team to an **AI Gateway** service.  
Users can interact with AI models directly inside any Mattermost channel using the `@ia` mention or the `/ia` slash command.

```
Mattermost Server → Plugin → AI Gateway → Local LLM / OpenAI / Anthropic
```

---

## Features

| Feature                | Details                                             |
| ---------------------- | --------------------------------------------------- |
| **Mention trigger**    | Write `@ia <question>` in any channel               |
| **Slash command**      | `/ia <question>` from any channel                   |
| **Threaded replies**   | AI response is posted in the same thread            |
| **Typing indicator**   | WebSocket event while the request is in-flight      |
| **Rate limiting**      | Per-user token-bucket (configurable)                |
| **Message length cap** | Prevent oversized prompts (configurable)            |
| **Retry logic**        | Automatic exponential back-off on 5xx errors        |
| **Timeout control**    | Configurable HTTP timeout per request               |
| **Error handling**     | Graceful ephemeral error messages to the user       |
| **System Console UI**  | All settings editable without restarting the server |

---

## Prerequisites

| Tool              | Min Version |
| ----------------- | ----------- |
| Go                | 1.21        |
| Node.js           | 18 LTS      |
| npm               | 9+          |
| Mattermost Server | 7.0         |

---

## Repository Structure

```
mattermost-ia-plugin/
├── assets/
│   └── icon.svg                 # Plugin icon shown in System Console
├── server/
│   ├── api.go                   # Slash command handler (/ia)
│   ├── config.go                # Configuration struct, validation, defaults
│   ├── gateway_client.go        # HTTP client for the AI Gateway
│   ├── mention_handler.go       # @ia mention detection and processing
│   ├── plugin.go                # Plugin entry point, lifecycle hooks
│   └── plugin_test.go           # Unit tests
├── webapp/
│   ├── src/
│   │   ├── index.jsx            # Plugin webapp entry point
│   │   └── manifest.js          # Plugin ID constant
│   ├── package.json
│   └── webpack.config.js
├── go.mod
├── Makefile
├── plugin.json                  # Plugin manifest & System Console schema
└── README.md
```

---

## Configuration (System Console)

Navigate to **System Console → Plugins → IA Gateway Plugin** and fill in:

| Setting                       | Description                                                   | Required |
| ----------------------------- | ------------------------------------------------------------- | -------- |
| **AI Gateway URL**            | Base URL of the AI Gateway (e.g. `http://ai-gateway:8000`)    | ✅       |
| **AI Gateway API Key**        | Bearer token for Gateway authentication                       | ✅       |
| **OpenAI API Key**            | Forwarded to the Gateway for OpenAI calls                     | Optional |
| **Anthropic API Key**         | Forwarded to the Gateway for Claude calls                     | Optional |
| **Default External Provider** | `openai` or `anthropic`                                       | ✅       |
| **Request Timeout (s)**       | HTTP timeout per request (default: 60)                        |          |
| **Max Message Length**        | Character cap on user messages (default: 4000, 0 = unlimited) |          |
| **Rate Limit (req/min)**      | Per-user request limit per minute (default: 10, 0 = disabled) |          |
| **Max Retries**               | Retry attempts on transient errors (default: 2)               |          |

> **Security:** API keys are stored as Mattermost encrypted plugin settings and are **never** sent to clients or included in logs.

---

## Building the Plugin

### 1. Clone and enter the directory

```bash
cd mattermost-ia-plugin
```

### 2. Install Go dependencies

```bash
go mod tidy
```

### 3. Build everything (server + webapp) and create the bundle

```bash
make all
```

The distributable archive will be created at:

```
com.empresa.ia-gateway-plugin-1.0.0.tar.gz
```

### Individual build targets

```bash
make server   # Compile server binaries for all platforms
make webapp   # Build the React webapp bundle
make bundle   # Package the plugin (requires server + webapp)
make test     # Run Go unit tests
make fmt      # Format Go code
make lint     # Run golangci-lint
make clean    # Remove all build artifacts
```

---

## Installing the Plugin

### Option A — Via System Console (recommended for first install)

1. Build the bundle: `make bundle`
2. Go to **System Console → Plugins → Plugin Management**
3. Click **Upload Plugin** and select `com.empresa.ia-gateway-plugin-1.0.0.tar.gz`
4. Enable the plugin

### Option B — Via Mattermost REST API

```bash
export MATTERMOST_URL=https://your-mattermost.example.com
export MATTERMOST_TOKEN=<admin_personal_access_token>

make deploy
```

### Option C — Via mmctl

```bash
make install MATTERMOST_URL=https://mattermost.example.com MATTERMOST_TOKEN=<token>
```

---

## Usage Examples

### @ia mention

Post a message in any channel:

```
@ia explain how the payment API works
```

The bot will reply in the same thread:

> 🤖 The payment API works by...
>
> _Source: local_llm_

### /ia slash command

```
/ia summarize this conversation
```

```
/ia what is the difference between REST and GraphQL?
```

---

## AI Gateway API Contract

### Request

```
POST /chat
Content-Type: application/json
Authorization: Bearer <AI_GATEWAY_KEY>

{
  "user": "alice",
  "channel": "town-square",
  "message": "explain how the payment API works",
  "provider": "openai"    // optional, omit to use gateway default
}
```

### Response

```json
{
  "answer": "The payment API works by...",
  "source": "local_llm"
}
```

### Error Response (4xx / 5xx)

The plugin will display an ephemeral error to the user:

> 🤖 **AI service is currently unavailable.** Please try again later.

---

## Running Tests

```bash
go test ./server/... -v -race -count=1
```

With coverage report:

```bash
go test ./server/... -coverprofile=coverage.out
go tool cover -html=coverage.out
```

---

## Development Tips

### Hot-reload in development

```bash
# Watch and recompile the server binary:
find server/ -name '*.go' | entr -r make server

# Watch and recompile the webapp:
cd webapp && npm run build:dev -- --watch
```

### Environment variables for local testing

```bash
export MATTERMOST_URL=http://localhost:8065
export MATTERMOST_TOKEN=<local_admin_token>
make deploy
```

### Logging

The plugin writes structured logs via the Mattermost API logger. Search for entries in your Mattermost logs with prefix `mention_handler:`, `api:`, or `plugin:` to trace plugin activity.

---

## Security Considerations

- API keys are stored in Mattermost's encrypted plugin configuration store.
- The `Authorization: Bearer` header is only sent server-to-server; never exposed to browser clients.
- HTTP redirects are disabled on the gateway client to prevent SSRF via redirect chains.
- Response bodies are read with `io.LimitReader` to prevent memory exhaustion from oversized responses.
- Bot posts set `from_bot: true` in post props to prevent re-processing by the mention hook.

---

## License

MIT — see [LICENSE](LICENSE).

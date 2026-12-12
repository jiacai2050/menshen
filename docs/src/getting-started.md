# Getting started

Install `menshen`, write a minimal config, and send your first OpenAI or Anthropic request through the proxy.

## 1. Installation

### One-liner script (macOS and Linux)

Download a pre-built binary from GitHub Releases:

```bash
curl -fsSL https://jiacai2050.github.io/menshen/install.sh | sh
```

You can pass flags to pick a release version, target directory, or mirror:

```bash
curl -fsSL https://jiacai2050.github.io/menshen/install.sh | sh -s -- --version v1.5.0 --prefix /usr/local/bin
```

| Flag | Description | Default |
| :--- | :--- | :--- |
| `--version`, `-v` | Release tag to install | `latest` |
| `--prefix`, `-p` | Target directory for the binary | `~/.local/bin` |
| `--china` | Download via China-friendly mirror | `false` |

### Via `go install`

Requires Go 1.25+:

```bash
go install github.com/jiacai2050/menshen@latest
```

### Build from source

```bash
git clone https://github.com/jiacai2050/menshen.git
cd menshen
make build
# Produces ./menshen in the working directory
```

## 2. Generate configuration

Write the default config template with `-gen-config`:

```bash
mkdir -p ~/.config/menshen
menshen -gen-config > ~/.config/menshen/config.toml
```

A minimal single-provider config looks like this:

```toml
listen = ":8080"
dashboard_listen = "localhost:8081"

[providers.openai]
base_url = "https://api.openai.com/v1"
api_key = "${OPENAI_API_KEY}"
```

> Tip: When only one provider is configured, `[model_routes]` is optional and all requests route to that provider. With multiple providers, add a `[model_routes]` table (see [Providers, Protocols & Model Routing](./routing-and-models.md)).

## 3. Start the gateway

```bash
export OPENAI_API_KEY="sk-..."
menshen -config ~/.config/menshen/config.toml
```

This starts two HTTP listeners: the API proxy on `http://localhost:8080` and the Web dashboard on `http://localhost:8081`.

## 4. Connect your clients

Point any OpenAI-compatible or Anthropic-compatible client to `http://localhost:8080`.

### OpenAI clients (`curl` and Python SDK)

```bash
curl http://localhost:8080/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer your-auth-token" \
  -d '{
    "model": "gpt-4o",
    "messages": [{"role": "user", "content": "Hello from menshen!"}]
  }'
```

```python
from openai import OpenAI

client = OpenAI(
    base_url="http://localhost:8080/v1",
    api_key="your-auth-token",  # Matches [auth].token when auth.enable = true
)

stream = client.chat.completions.create(
    model="gpt-4o",
    messages=[{"role": "user", "content": "Hello!"}],
    stream=True,
)
for chunk in stream:
    print(chunk.choices[0].delta.content or "", end="")
```

### Anthropic clients (`curl`, Python SDK, and Claude Code)

With an Anthropic-capable provider configured (`capabilities = ["anthropic-messages"]`), point Anthropic clients directly to `http://localhost:8080`:

```bash
curl http://localhost:8080/v1/messages \
  -H "Content-Type: application/json" \
  -H "x-api-key: your-auth-token" \
  -H "anthropic-version: 2023-06-01" \
  -d '{
    "model": "claude-sonnet-4-6",
    "max_tokens": 1024,
    "messages": [{"role": "user", "content": "Hello!"}]
  }'
```

For Claude Code:

```bash
export ANTHROPIC_BASE_URL="http://localhost:8080"
export ANTHROPIC_AUTH_TOKEN="your-auth-token"
claude
```

## 5. Inspect traffic in the dashboard

Open `http://localhost:8081` in your browser:

- Overview (`/overview`) shows request counts, token trends, cache hit ratio, and per-model and per-provider tables.
- Audit Logs (`/logs`) shows full request and response payloads, folded reasoning/thinking blocks, tool calls, status codes, and latency.
- Sessions (`/sessions`) groups multi-turn agent conversations into step-by-step timelines and exports them as Markdown or JSON.

# Providers

`base_url` is the upstream prefix that the client request path is appended to, as-is. The gateway acts as the client's base URL:

- OpenAI SDKs send `/chat/completions`, so OpenAI-compatible bases include the version prefix (usually `/v1`).
- Anthropic SDKs and Claude Code send `/v1/messages`, so Anthropic bases omit `/v1`.

Pick the row for your vendor, set `api_key` (supports `${ENV}`), and list the matching capability. `capabilities` defaults to `["openai-completions"]` when omitted.

## Vendors

| Provider | `base_url` | `capabilities` |
| :--- | :--- | :--- |
| [OpenAI](https://platform.openai.com/docs/api-reference) | `https://api.openai.com/v1` | `["openai-completions"]` |
| [Anthropic (Claude)](https://docs.anthropic.com/en/api/messages) | `https://api.anthropic.com` | `["anthropic-messages"]` |
| [DeepSeek](https://api-docs.deepseek.com/) (OpenAI protocol) | `https://api.deepseek.com` | `["openai-completions"]` |
| [DeepSeek](https://api-docs.deepseek.com/) (Anthropic protocol) | `https://api.deepseek.com/anthropic` | `["anthropic-messages"]` |
| [Google Gemini](https://ai.google.dev/gemini-api/docs/openai) (OpenAI-compatible) | `https://generativelanguage.googleapis.com/v1beta/openai` | `["openai-completions"]` |
| [xAI (Grok)](https://docs.x.ai/) | `https://api.x.ai/v1` | `["openai-completions"]` |
| [Mistral](https://docs.mistral.ai/) | `https://api.mistral.ai/v1` | `["openai-completions"]` |
| [Moonshot (Kimi)](https://platform.moonshot.cn/docs/) | `https://api.moonshot.cn/v1` (international: `https://api.moonshot.ai/v1`) | `["openai-completions"]` |
| [Zhipu (GLM)](https://docs.bigmodel.cn/) | `https://open.bigmodel.cn/api/paas/v4` | `["openai-completions"]` |
| [Qwen (DashScope)](https://help.aliyun.com/zh/model-studio/) | `https://dashscope.aliyuncs.com/compatible-mode/v1` (international: `https://dashscope-intl.aliyuncs.com/compatible-mode/v1`) | `["openai-completions"]` |

## Aggregators

| Provider | `base_url` | `capabilities` |
| :--- | :--- | :--- |
| [OpenRouter](https://openrouter.ai/docs/guides/features/compatibility) (OpenAI protocol) | `https://openrouter.ai/api/v1` | `["openai-completions"]` |
| [OpenRouter](https://openrouter.ai/docs/guides/community/anthropic-agent-sdk) (Anthropic protocol) | `https://openrouter.ai/api` | `["anthropic-messages"]` |
| [Groq](https://console.groq.com/docs/quickstart) | `https://api.groq.com/openai/v1` | `["openai-completions"]` |
| [Together](https://docs.together.ai/) | `https://api.together.xyz/v1` | `["openai-completions"]` |
| [Fireworks](https://docs.fireworks.ai/) | `https://api.fireworks.ai/inference/v1` | `["openai-completions"]` |
| [SiliconFlow](https://docs.siliconflow.cn/) | `https://api.siliconflow.cn/v1` | `["openai-completions"]` |
| [Cloudflare Workers AI](https://developers.cloudflare.com/workers-ai/) | `https://api.cloudflare.com/client/v4/accounts/<account-id>/ai/v1` | `["openai-completions"]` |

OpenRouter and DeepSeek speak both protocols on different prefixes. To route both OpenAI and Anthropic traffic through them, configure two provider entries as shown, and point each `[model_routes]` target at the matching entry.

## Local

| Runtime | `base_url` | `capabilities` |
| :--- | :--- | :--- |
| [Ollama](https://docs.ollama.com/) | `http://localhost:11434/v1` | `["openai-completions"]` |
| [LM Studio](https://lmstudio.ai/docs) | `http://localhost:1234/v1` | `["openai-completions"]` |
| [vLLM](https://docs.vllm.ai/) | `http://localhost:8000/v1` | `["openai-completions"]` |

## Example

```toml
[providers.openai]
base_url = "https://api.openai.com/v1"
api_key = "${OPENAI_API_KEY}"

[providers.claude]
base_url = "https://api.anthropic.com"
api_key = "${ANTHROPIC_API_KEY}"
capabilities = ["anthropic-messages"]

[providers.deepseek]
base_url = "https://api.deepseek.com"
api_key = "${DEEPSEEK_API_KEY}"

[model_routes]
"gpt-*"      = [{ provider = "openai" }]
"claude-*"   = [{ provider = "claude" }]
"deepseek-*" = [{ provider = "deepseek" }]
```

## Other endpoints

Any OpenAI-compatible endpoint works: use the prefix that yields its chat URL when `/chat/completions` is appended. For Anthropic-compatible endpoints, use the prefix that yields its messages URL when `/v1/messages` is appended. When `api_key` is empty, client-supplied auth headers pass through unchanged (BYOK). See [Configuration](./configuration.md) for all provider fields and [Routing](./routes.md) for pattern and weight rules.

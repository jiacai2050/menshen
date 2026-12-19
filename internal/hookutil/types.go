// Package hookutil provides shared payload types, cursor/spool persistence,
// and HTTP ingest client helpers for local agent capture hooks.
package hookutil

import "encoding/json"

// IngestPath is the shared gateway endpoint for captured model invocations.
const IngestPath = "/__ingest"

// Payload is one captured model invocation. RequestBody/ResponseBody carry
// reconstructed OpenAI chat.completion JSON so menshen's log/session UI can
// render them; token usage comes from the agent's reported counters.
type Payload struct {
	ID           string          `json:"id"`
	Source       string          `json:"source"`
	SessionID    string          `json:"session_id"`
	Model        string          `json:"model"`
	Provider     string          `json:"provider"`
	Path         string          `json:"path"`
	CreatedAt    string          `json:"created_at"`
	StatusCode   int             `json:"status_code"`
	DurationMS   int64           `json:"duration_ms"`
	RequestBody  json.RawMessage `json:"request_body,omitempty"`
	ResponseBody json.RawMessage `json:"response_body,omitempty"`
	Usage        *Usage          `json:"usage,omitempty"`
}

// Usage mirrors menshen's usage_logs. PromptTokens includes cached tokens.
type Usage struct {
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
	CachedTokens     int64 `json:"cached_tokens"`
}

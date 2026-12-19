package menshen

import "time"

type RequestLog struct {
	ID          string
	CreatedAt   time.Time
	Path        string
	Model       string
	Provider    string
	CacheKey    string
	RequestBody []byte
}

type ResponseLog struct {
	RequestID         string
	StatusCode        int
	ResponseBody      []byte
	DurationMS        int64
	FromCache         bool
	CacheHitRequestID string
}

type UsageLog struct {
	RequestID string
	// PromptTokens represents total input tokens processed by the model (including cached tokens).
	PromptTokens     *int64
	CompletionTokens *int64
	TotalTokens      *int64
	CachedTokens     *int64
}

type CachedResponse struct {
	RequestID    string
	StatusCode   int
	ResponseBody []byte
}

type DailyUsage struct {
	Date             string `json:"date"`
	TotalTokens      int64  `json:"total_tokens"`
	PromptTokens     int64  `json:"prompt_tokens"`
	CompletionTokens int64  `json:"completion_tokens"`
	CachedTokens     int64  `json:"cached_tokens"`
	SavedTokens      int64  `json:"saved_tokens"`
	RequestCount     int64  `json:"request_count"`
	CacheHits        int64  `json:"cache_hits"`
}

type UsageSummary struct {
	TotalRequests    int64 `json:"total_requests"`
	CacheHits        int64 `json:"cache_hits"`
	TotalTokens      int64 `json:"total_tokens"`
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	CachedTokens     int64 `json:"cached_tokens"`
	SavedTokens      int64 `json:"saved_tokens"`
}

type ModelUsageReport struct {
	Model            string `json:"model"`
	RequestCount     int64  `json:"request_count"`
	CacheHits        int64  `json:"cache_hits"`
	PromptTokens     int64  `json:"prompt_tokens"`
	CompletionTokens int64  `json:"completion_tokens"`
	TotalTokens      int64  `json:"total_tokens"`
	CachedTokens     int64  `json:"cached_tokens"`
	SavedTokens      int64  `json:"saved_tokens"`
	ErrorCount       int64  `json:"error_count"`
	Status429Count   int64  `json:"status_429_count"`
	Status499Count   int64  `json:"status_499_count"`
	AvgDurationMS    int64  `json:"avg_duration_ms"`
	P50DurationMS    int64  `json:"p50_duration_ms"`
	P95DurationMS    int64  `json:"p95_duration_ms"`
}

type ProviderUsageReport struct {
	Provider         string `json:"provider"`
	RequestCount     int64  `json:"request_count"`
	CacheHits        int64  `json:"cache_hits"`
	PromptTokens     int64  `json:"prompt_tokens"`
	CompletionTokens int64  `json:"completion_tokens"`
	TotalTokens      int64  `json:"total_tokens"`
	CachedTokens     int64  `json:"cached_tokens"`
	SavedTokens      int64  `json:"saved_tokens"`
	ErrorCount       int64  `json:"error_count"`
	Status429Count   int64  `json:"status_429_count"`
	Status499Count   int64  `json:"status_499_count"`
	AvgDurationMS    int64  `json:"avg_duration_ms"`
	P50DurationMS    int64  `json:"p50_duration_ms"`
	P95DurationMS    int64  `json:"p95_duration_ms"`
}

type LogEntry struct {
	ID                  string `json:"id"`
	CreatedAt           int64  `json:"created_at"`
	Model               string `json:"model"`
	Provider            string `json:"provider"`
	Path                string `json:"path"`
	StatusCode          int    `json:"status_code"`
	DurationMS          int64  `json:"duration_ms"`
	TotalTokens         int64  `json:"total_tokens"`
	MessagesCount       int    `json:"messages_count"`
	ResponseMessages    int    `json:"response_messages"`
	RequestBodyPreview  string `json:"request_preview"`
	ResponseBodyPreview string `json:"response_preview"`
}

type LogDetail struct {
	LogEntry
	RequestBody  string `json:"request_body"`
	ResponseBody string `json:"response_body"`
}

type RequestMeta struct {
	EffectiveBody  []byte
	EffectiveModel string
	CacheKey       string
	Stream         bool
}

type SessionSummary struct {
	ID               string   `json:"id"`
	Title            string   `json:"title"`
	Turns            int      `json:"turns"`
	MessagesCount    int      `json:"messages_count"`
	ToolCalls        int      `json:"tool_calls"`
	TotalTokens      int64    `json:"total_tokens"`
	PromptTokens     int64    `json:"prompt_tokens"`
	CompletionTokens int64    `json:"completion_tokens"`
	CachedTokens     int64    `json:"cached_tokens"`
	TotalDurationMS  int64    `json:"total_duration_ms"`
	StartedAt        int64    `json:"started_at"`
	LastActiveAt     int64    `json:"last_active_at"`
	Providers        []string `json:"providers"`
	Models           []string `json:"models"`
	ErrorCount       int      `json:"error_count"`
	CompactedCount   int      `json:"compacted_count"`
	RequestIDs       []string `json:"request_ids"`
}

type WorkflowToolCall struct {
	ID        string `json:"id,omitempty"`
	Name      string `json:"name"`
	Arguments string `json:"arguments,omitempty"`
}

type WorkflowMessage struct {
	Role       string             `json:"role"`
	Content    string             `json:"content,omitempty"`
	Reasoning  string             `json:"reasoning,omitempty"`
	ToolCalls  []WorkflowToolCall `json:"tool_calls,omitempty"`
	ToolCallID string             `json:"tool_call_id,omitempty"`
	ToolName   string             `json:"tool_name,omitempty"`
}

type SessionStep struct {
	Index            int               `json:"index"`
	RequestID        string            `json:"request_id"`
	CreatedAt        int64             `json:"created_at"`
	Provider         string            `json:"provider"`
	Model            string            `json:"model"`
	Path             string            `json:"path"`
	StatusCode       int               `json:"status_code"`
	DurationMS       int64             `json:"duration_ms"`
	FromCache        bool              `json:"from_cache,omitzero"`
	Compacted        bool              `json:"compacted,omitzero"`
	MessagesCount    int               `json:"messages_count"`
	TotalTokens      int64             `json:"total_tokens"`
	PromptTokens     int64             `json:"prompt_tokens"`
	CompletionTokens int64             `json:"completion_tokens"`
	CachedTokens     int64             `json:"cached_tokens"`
	NewMessages      []WorkflowMessage `json:"new_messages,omitempty"`
	ResponseMessage  *WorkflowMessage  `json:"response_message,omitempty"`
	ErrorMessage     string            `json:"error_message,omitempty"`
}

type SessionDetail struct {
	SessionSummary
	SystemPrompt string        `json:"system_prompt,omitempty"`
	Steps        []SessionStep `json:"steps"`
}

package menshen

import (
	"net/http"
)

const (
	CapOpenAICompletions = "openai-completions"
	CapAnthropicMessages = "anthropic-messages"
)

// Protocol encapsulates the protocol-specific rules for an LLM API format.
type Protocol interface {
	// Name returns the protocol capability identifier ("openai-completions", "anthropic-messages").
	Name() string

	// ApplyHeaders sets upstream authentication headers and protocol version headers.
	ApplyHeaders(headers http.Header, p ProviderConfig)

	// PrepareBody inspects the request body, rewrites model/options if needed,
	// and computes the canonical CacheKey.
	PrepareBody(path string, body []byte, modelOverride string, cacheEnabled bool) (RequestMeta, error)

	// ExtractUsage extracts token metrics from a non-streaming JSON response.
	ExtractUsage(reqID string, body []byte) (*UsageLog, error)

	// NewStreamAuditor creates a stateful SSE stream listener for this protocol.
	NewStreamAuditor(reqID string) StreamAuditor
}

// StreamAuditor observes SSE chunks during streaming proxying.
type StreamAuditor interface {
	// Write processes an incoming SSE chunk as it is forwarded to the client.
	Write(chunk []byte) error

	// IsComplete reports whether the stream concluded cleanly with its official
	// end-of-stream signal (e.g. data: [DONE] or event: message_stop).
	IsComplete() bool

	// Usage returns the aggregated token metrics extracted across the stream.
	Usage() *UsageLog
}

var defaultProtocolRoutes = map[string]Protocol{
	"/chat/completions": &OpenAIProtocol{},
	"/responses":        &OpenAIProtocol{},
	"/v1/messages":      &AnthropicProtocol{},
}

// defaultModelRoutedPaths are non-audited, non-cached endpoints that still
// route by request body "model" (with model rewriting and failover).
var defaultModelRoutedPaths = map[string]Protocol{
	"/embeddings":               &OpenAIProtocol{},
	"/v1/messages/count_tokens": &AnthropicProtocol{},
}

var defaultPassthroughRoutes = map[string]string{
	"/models": CapOpenAICompletions,
}

func findProtocol(path string) Protocol {
	return defaultProtocolRoutes[path]
}

func findModelRoutedProtocol(path string) Protocol {
	return defaultModelRoutedPaths[path]
}

func findPassthroughCapability(path string) (string, bool) {
	capName, ok := defaultPassthroughRoutes[path]
	return capName, ok
}

type decodedBodyPreparer interface {
	prepareDecodedBody(path string, body []byte, fields requestFields, fieldsOK bool, modelOverride string, cacheEnabled bool) (RequestMeta, error)
}

func prepareProtocolBody(proto Protocol, path string, body []byte, fields requestFields, fieldsOK bool, modelOverride string, cacheEnabled bool) (RequestMeta, error) {
	if preparer, ok := proto.(decodedBodyPreparer); ok {
		return preparer.prepareDecodedBody(path, body, fields, fieldsOK, modelOverride, cacheEnabled)
	}
	if proto != nil {
		return proto.PrepareBody(path, body, modelOverride, cacheEnabled)
	}
	if !fieldsOK {
		return RequestMeta{EffectiveBody: body}, nil
	}
	return analyzeDecodedRequest(path, body, fields, modelOverride, cacheEnabled, openAIAnalyzeOptions)
}

package agy

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Step is one line of Antigravity's transcript_full.jsonl.
type Step struct {
	StepIndex       int             `json:"step_index"`
	Source          string          `json:"source"`
	Type            string          `json:"type"`
	Status          string          `json:"status"`
	CreatedAt       string          `json:"created_at"`
	Content         string          `json:"content"`
	Model           string          `json:"model"`
	InputTokens     int64           `json:"input_tokens"`
	CacheReadTokens int64           `json:"cache_read_tokens"`
	OutputTokens    int64           `json:"output_tokens"`
	Thinking        string          `json:"thinking"`
	ToolCalls       []ToolCall      `json:"tool_calls"`
	ExitCode        json.RawMessage `json:"exit_code,omitempty"`
}

type ToolCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

// ParseSteps decodes the JSONL transcript, skipping blank/invalid lines.
func ParseSteps(data []byte) []Step {
	var steps []Step
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var s Step
		if json.Unmarshal([]byte(line), &s) == nil {
			steps = append(steps, s)
		}
	}
	return steps
}

// MapUsage converts Antigravity's Anthropic-style counters to menshen usage:
// input_tokens is the fresh prompt portion, cache_read_tokens the cached portion.
func MapUsage(s Step) Usage {
	prompt := s.InputTokens + s.CacheReadTokens
	return Usage{
		PromptTokens:     prompt,
		CompletionTokens: s.OutputTokens,
		TotalTokens:      prompt + s.OutputTokens,
		CachedTokens:     s.CacheReadTokens,
	}
}

func payloadID(conv string, stepIndex int) string {
	return fmt.Sprintf("agy-%s-%d", conv, stepIndex)
}

// extractUserRequest pulls the text inside <USER_REQUEST>…</USER_REQUEST>,
// falling back to the whole content when the wrapper is absent.
func extractUserRequest(content string) string {
	const open, close = "<USER_REQUEST>", "</USER_REQUEST>"
	if i := strings.Index(content, open); i >= 0 {
		rest := content[i+len(open):]
		if j := strings.Index(rest, close); j >= 0 {
			return strings.TrimSpace(rest[:j])
		}
	}
	return strings.TrimSpace(content)
}

// extractSystemMessage pulls the body inside the final
// <SYSTEM_MESSAGE>…</SYSTEM_MESSAGE> block (the preamble repeats the literal
// open tag) and strips the "[Message] ... content=" transport header if present.
func extractSystemMessage(content string) string {
	const open, close = "<SYSTEM_MESSAGE>", "</SYSTEM_MESSAGE>"
	body := content
	if i := strings.LastIndex(content, open); i >= 0 {
		rest := content[i+len(open):]
		if j := strings.Index(rest, close); j >= 0 {
			body = rest[:j]
		}
	}
	body = strings.TrimSpace(body)
	if strings.HasPrefix(body, "[Message] ") {
		if _, after, ok := strings.Cut(body, "content="); ok {
			body = strings.TrimSpace(after)
		}
	}
	return body
}

func toolCallMaps(s Step) []map[string]any {
	tcs := make([]map[string]any, 0, len(s.ToolCalls))
	for k, tc := range s.ToolCalls {
		args := string(tc.Args)
		if len(tc.Args) == 0 {
			args = "{}"
		}
		tcs = append(tcs, map[string]any{
			"id":   fmt.Sprintf("call_%d_%d", s.StepIndex, k),
			"type": "function",
			"function": map[string]any{
				"name":      tc.Name,
				"arguments": args,
			},
		})
	}
	return tcs
}

// buildRequestMessages reconstructs an OpenAI-style message array from the steps
// preceding a model invocation. Tool-call ids are synthesized (the transcript
// does not carry them), so this is a semantic reconstruction, not the wire body.
func buildRequestMessages(steps []Step) []map[string]any {
	var msgs []map[string]any
	var pendingToolIDs []string
	for _, s := range steps {
		switch s.Type {
		case "USER_INPUT":
			pendingToolIDs = pendingToolIDs[:0]
			msgs = append(msgs, map[string]any{"role": "user", "content": extractUserRequest(s.Content)})
		case "SYSTEM_MESSAGE":
			pendingToolIDs = pendingToolIDs[:0]
			if text := extractSystemMessage(s.Content); text != "" {
				msgs = append(msgs, map[string]any{"role": "user", "content": text})
			}
		case "PLANNER_RESPONSE":
			pendingToolIDs = pendingToolIDs[:0]
			m := map[string]any{"role": "assistant", "content": s.Content}
			if len(s.ToolCalls) > 0 {
				m["tool_calls"] = toolCallMaps(s)
				for k := range s.ToolCalls {
					pendingToolIDs = append(pendingToolIDs, fmt.Sprintf("call_%d_%d", s.StepIndex, k))
				}
			}
			msgs = append(msgs, m)
		case "GENERIC":
			id := ""
			if len(pendingToolIDs) > 0 {
				id, pendingToolIDs = pendingToolIDs[0], pendingToolIDs[1:]
			}
			msgs = append(msgs, map[string]any{"role": "tool", "tool_call_id": id, "content": s.Content})
		}
	}
	return msgs
}

// BuildPayload maps the PLANNER_RESPONSE at steps[i] to an ingest Payload,
// reconstructing request/response bodies in OpenAI chat.completion shape.
func BuildPayload(conv string, steps []Step, i int) Payload {
	s := steps[i]
	usage := MapUsage(s)

	reqBody, _ := json.Marshal(map[string]any{
		"model":    s.Model,
		"messages": buildRequestMessages(steps[:i]),
		"stream":   false,
	})

	message := map[string]any{"role": "assistant", "content": s.Content}
	if s.Thinking != "" {
		message["reasoning_content"] = s.Thinking
	}
	finishReason := "stop"
	if len(s.ToolCalls) > 0 {
		finishReason = "tool_calls"
		message["tool_calls"] = toolCallMaps(s)
	}
	respBody, _ := json.Marshal(map[string]any{
		"id":      payloadID(conv, s.StepIndex),
		"object":  "chat.completion",
		"model":   s.Model,
		"choices": []map[string]any{{"index": 0, "message": message, "finish_reason": finishReason}},
		"usage": map[string]any{
			"prompt_tokens":     usage.PromptTokens,
			"completion_tokens": usage.CompletionTokens,
			"total_tokens":      usage.TotalTokens,
			"prompt_tokens_details": map[string]any{
				"cached_tokens": usage.CachedTokens,
			},
		},
	})

	return Payload{
		ID:           payloadID(conv, s.StepIndex),
		Source:       "antigravity",
		SessionID:    conv,
		Model:        s.Model,
		Provider:     "antigravity",
		Path:         "/antigravity/transcript",
		CreatedAt:    s.CreatedAt,
		StatusCode:   200,
		RequestBody:  reqBody,
		ResponseBody: respBody,
		Usage:        &usage,
	}
}

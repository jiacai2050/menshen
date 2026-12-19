package agy

import (
	"encoding/json"
	"testing"
)

func TestMapUsage(t *testing.T) {
	s := Step{InputTokens: 3395, CacheReadTokens: 12609, OutputTokens: 178}
	u := MapUsage(s)
	if u.PromptTokens != 16004 {
		t.Errorf("PromptTokens = %d, want 16004 (input + cache_read)", u.PromptTokens)
	}
	if u.CachedTokens != 12609 {
		t.Errorf("CachedTokens = %d, want 12609", u.CachedTokens)
	}
	if u.CompletionTokens != 178 {
		t.Errorf("CompletionTokens = %d, want 178", u.CompletionTokens)
	}
	if u.TotalTokens != 16182 {
		t.Errorf("TotalTokens = %d, want 16182", u.TotalTokens)
	}
}

func TestExtractUserRequest(t *testing.T) {
	content := "<USER_REQUEST>\nhi there\n</USER_REQUEST>\n<ADDITIONAL_METADATA>noise</ADDITIONAL_METADATA>"
	if got := extractUserRequest(content); got != "hi there" {
		t.Errorf("extractUserRequest = %q, want %q", got, "hi there")
	}
	if got := extractUserRequest("  plain  "); got != "plain" {
		t.Errorf("fallback = %q, want %q", got, "plain")
	}
}

func TestParseSteps(t *testing.T) {
	data := []byte(`{"step_index":0,"type":"USER_INPUT"}

not-json
{"step_index":1,"type":"PLANNER_RESPONSE"}
`)
	steps := ParseSteps(data)
	if len(steps) != 2 {
		t.Fatalf("len(steps) = %d, want 2 (blank/invalid skipped)", len(steps))
	}
	if steps[1].StepIndex != 1 || steps[1].Type != "PLANNER_RESPONSE" {
		t.Fatalf("steps[1] = %+v", steps[1])
	}
}

func TestBuildPayload(t *testing.T) {
	steps := []Step{
		{StepIndex: 0, Type: "USER_INPUT", Content: "<USER_REQUEST>\nhi\n</USER_REQUEST>"},
		{
			StepIndex: 1, Type: "PLANNER_RESPONSE", Model: "gemini", CreatedAt: "2026-12-19T10:00:00Z",
			InputTokens: 100, CacheReadTokens: 40, OutputTokens: 20,
			Thinking: "reasoning", Content: "answer",
			ToolCalls: []ToolCall{{Name: "run_command", Args: json.RawMessage(`{"CommandLine":"ls"}`)}},
		},
	}
	p := BuildPayload("conv", steps, 1)

	if p.ID != "agy-conv-1" || p.SessionID != "conv" {
		t.Fatalf("id/session = %q/%q, want agy-conv-1/conv", p.ID, p.SessionID)
	}
	if p.Usage == nil || p.Usage.PromptTokens != 140 || p.Usage.CachedTokens != 40 || p.Usage.TotalTokens != 160 {
		t.Fatalf("usage = %+v, want prompt 140 cached 40 total 160", p.Usage)
	}

	var resp struct {
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				ToolCalls        []struct {
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(p.ResponseBody, &resp); err != nil {
		t.Fatalf("response body not JSON: %v", err)
	}
	if len(resp.Choices) != 1 || resp.Choices[0].FinishReason != "tool_calls" {
		t.Fatalf("finish_reason = %+v, want tool_calls", resp.Choices)
	}
	msg := resp.Choices[0].Message
	if msg.Content != "answer" || msg.ReasoningContent != "reasoning" || len(msg.ToolCalls) != 1 {
		t.Fatalf("message = %+v", msg)
	}
	if msg.ToolCalls[0].Function.Name != "run_command" {
		t.Fatalf("tool name = %q", msg.ToolCalls[0].Function.Name)
	}

	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(p.RequestBody, &req); err != nil {
		t.Fatalf("request body not JSON: %v", err)
	}
	if len(req.Messages) != 1 || req.Messages[0].Role != "user" || req.Messages[0].Content != "hi" {
		t.Fatalf("request messages = %+v, want one user 'hi'", req.Messages)
	}
}

func TestToolCallMapsEmptyArgs(t *testing.T) {
	s := Step{StepIndex: 1, ToolCalls: []ToolCall{{Name: "noop"}}}
	m := toolCallMaps(s)
	fn := m[0]["function"].(map[string]any)
	if fn["arguments"] != "{}" {
		t.Fatalf("arguments = %v, want {} for empty args", fn["arguments"])
	}
}

func TestBuildRequestMessagesSystemMessage(t *testing.T) {
	raw := "The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-19T15:27:41Z sender=parent priority=MESSAGE_PRIORITY_HIGH content=Review the storage layer.\n</SYSTEM_MESSAGE>"
	msgs := buildRequestMessages([]Step{
		{StepIndex: 0, Type: "SYSTEM_MESSAGE", Content: raw},
	})
	if len(msgs) != 1 {
		t.Fatalf("len(msgs) = %d, want 1", len(msgs))
	}
	if msgs[0]["role"] != "user" || msgs[0]["content"] != "Review the storage layer." {
		t.Fatalf("msgs[0] = %+v, want role=user content='Review the storage layer.'", msgs[0])
	}
}

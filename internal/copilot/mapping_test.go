package copilot

import (
	"encoding/json"
	"testing"
)

func TestMapUsageOpenAIStyle(t *testing.T) {
	u := usageRecord{
		InputTokens:     20630, // already includes cacheRead(19893) + cacheWrite(734)
		OutputTokens:    218,
		CacheReadTokens: 19893,
	}
	got := MapUsage(u)
	if got.PromptTokens != 20630 {
		t.Errorf("PromptTokens = %d, want 20630", got.PromptTokens)
	}
	if got.CachedTokens != 19893 {
		t.Errorf("CachedTokens = %d, want 19893", got.CachedTokens)
	}
	if got.CompletionTokens != 218 {
		t.Errorf("CompletionTokens = %d, want 218", got.CompletionTokens)
	}
	if got.TotalTokens != 20848 {
		t.Errorf("TotalTokens = %d, want 20848", got.TotalTokens)
	}
}

func TestBuildPayloadsPairingAndReconstruction(t *testing.T) {
	jsonl := `
{"id":"sys-1","type":"system.message","timestamp":"2026-12-19T10:00:00Z","data":{"content":"Be helpful"}}
{"id":"usr-1","type":"user.message","timestamp":"2026-12-19T10:00:01Z","data":{"content":"List files"}}
{"id":"ur-1","type":"session.usage_record","timestamp":"2026-12-19T10:00:05Z","data":{"usage":{"accounting":{"sourceSessionId":"s1","sequence":1,"usageId":"call-uid-1"},"model":"gpt-5.6-luna","duration":4254,"inputTokens":19896,"outputTokens":59,"cacheReadTokens":0,"finishReason":"tool_calls"}}}
{"id":"am-1a","type":"assistant.message","timestamp":"2026-12-19T10:00:05.005Z","data":{"apiCallId":"call-uid-1","content":"","reasoningText":"Need to check dir","toolRequests":[{"toolCallId":"call_abc","name":"ls","arguments":{"path":"."}}]}}
{"id":"tc-1","type":"tool.execution_complete","timestamp":"2026-12-19T10:00:06Z","data":{"toolCallId":"call_abc","success":true,"result":{"content":"README.md"}}}
{"id":"ur-2","type":"session.usage_record","timestamp":"2026-12-19T10:00:08Z","data":{"usage":{"accounting":{"sourceSessionId":"sub-1","sequence":1,"usageId":"call-uid-2"},"model":"gpt-5.6-luna","duration":1200,"inputTokens":20000,"outputTokens":10,"cacheReadTokens":19893,"finishReason":"stop"}}}
{"id":"am-2a","type":"assistant.message","timestamp":"2026-12-19T10:00:08.002Z","data":{"apiCallId":"call-uid-2","content":"Found "}}
{"id":"am-2b","type":"assistant.message","timestamp":"2026-12-19T10:00:08.004Z","data":{"apiCallId":"call-uid-2","content":"README.md"}}
`
	events := ParseEvents([]byte(jsonl))
	payloads := BuildPayloads("sess-1", events, "")
	if len(payloads) != 2 {
		t.Fatalf("len(payloads) = %d, want 2", len(payloads))
	}

	// Verify unique event-based IDs even when subagent sequence resets to 1.
	if payloads[0].ID != "copilot-ur-1" || payloads[1].ID != "copilot-ur-2" {
		t.Fatalf("ids = [%s, %s], want [copilot-ur-1, copilot-ur-2]", payloads[0].ID, payloads[1].ID)
	}
	if payloads[0].DurationMS != 4254 || payloads[1].DurationMS != 1200 {
		t.Errorf("durations = [%d, %d], want [4254, 1200]", payloads[0].DurationMS, payloads[1].DurationMS)
	}

	// First usage_record appeared before its assistant.message; ensure it still paired.
	var resp1 struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Reasoning string `json:"reasoning_content"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(payloads[0].ResponseBody, &resp1); err != nil {
		t.Fatal(err)
	}
	if resp1.Choices[0].FinishReason != "tool_calls" {
		t.Errorf("finish_reason = %q, want tool_calls", resp1.Choices[0].FinishReason)
	}
	if resp1.Choices[0].Message.Reasoning != "Need to check dir" {
		t.Errorf("reasoning = %q, want 'Need to check dir'", resp1.Choices[0].Message.Reasoning)
	}
	if len(resp1.Choices[0].Message.ToolCalls) != 1 || resp1.Choices[0].Message.ToolCalls[0].ID != "call_abc" {
		t.Fatalf("tool_calls = %+v, want single call_abc", resp1.Choices[0].Message.ToolCalls)
	}

	// Second call merges chunked assistant.message content and preserves history.
	var resp2 struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(payloads[1].ResponseBody, &resp2); err != nil {
		t.Fatal(err)
	}
	if resp2.Choices[0].Message.Content != "Found README.md" {
		t.Errorf("merged content = %q, want 'Found README.md'", resp2.Choices[0].Message.Content)
	}

	var req2 struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(payloads[1].RequestBody, &req2); err != nil {
		t.Fatal(err)
	}
	// Expected: system, user, assistant(call_abc), tool(call_abc)
	if len(req2.Messages) != 4 {
		t.Fatalf("len(req2.Messages) = %d, want 4: %+v", len(req2.Messages), req2.Messages)
	}
	if req2.Messages[3]["role"] != "tool" || req2.Messages[3]["tool_call_id"] != "call_abc" {
		t.Errorf("last history message = %+v, want tool/call_abc", req2.Messages[3])
	}

	// Incremental cursor skips ur-1.
	next := BuildPayloads("sess-1", events, "ur-1")
	if len(next) != 1 || next[0].ID != "copilot-ur-2" {
		t.Fatalf("incremental payloads = %+v, want only copilot-ur-2", next)
	}
}

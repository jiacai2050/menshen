package menshen

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func makeOpenAIReqBody(t *testing.T, msgs []map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"model":    "gpt-4o",
		"messages": msgs,
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	return b
}

func makeOpenAIRespBody(t *testing.T, content string, toolCalls []map[string]any) []byte {
	t.Helper()
	msg := map[string]any{"role": "assistant", "content": content}
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
	}
	b, err := json.Marshal(map[string]any{
		"choices": []map[string]any{
			{"message": msg},
		},
	})
	if err != nil {
		t.Fatalf("marshal response: %v", err)
	}
	return b
}

func TestBuildSessions_MultiTurnAndCrossDay(t *testing.T) {
	base := time.Now().Add(-30 * time.Hour).UnixMilli()
	sys := map[string]any{"role": "system", "content": "You are a coding agent."}
	u1 := map[string]any{"role": "user", "content": "review unstaged changes, and write result to review.md"}
	a1 := map[string]any{
		"role":    "assistant",
		"content": "",
		"tool_calls": []map[string]any{
			{"id": "call_1", "type": "function", "function": map[string]any{"name": "read_file", "arguments": `{"path":"main.go"}`}},
		},
	}
	t1 := map[string]any{"role": "tool", "tool_call_id": "call_1", "content": "package main\nfunc main() {}"}
	a2 := map[string]any{"role": "assistant", "content": "Looks good, wrote review.md."}

	records := []rawSessionRecord{
		{
			ID:           "req-000000000001",
			CreatedAt:    base,
			Model:        "deepseek-flash",
			Provider:     "ds",
			Path:         "/chat/completions",
			StatusCode:   200,
			DurationMS:   1200,
			TotalTokens:  500,
			RequestBody:  makeOpenAIReqBody(t, []map[string]any{sys, u1}),
			ResponseBody: makeOpenAIRespBody(t, "", a1["tool_calls"].([]map[string]any)),
		},
		{
			// 26 hours later, continuing the exact same thread.
			ID:           "req-000000000002",
			CreatedAt:    base + 26*3600*1000,
			Model:        "deepseek-flash",
			Provider:     "ds",
			Path:         "/chat/completions",
			StatusCode:   200,
			DurationMS:   1800,
			TotalTokens:  900,
			RequestBody:  makeOpenAIReqBody(t, []map[string]any{sys, u1, a1, t1}),
			ResponseBody: makeOpenAIRespBody(t, a2["content"].(string), nil),
		},
	}

	sessions, compacted := buildSessions(records)
	if len(sessions) != 1 {
		t.Fatalf("expected 1 session, got %d", len(sessions))
	}
	s := sessions[0]
	if s.Turns != 2 || s.ToolCalls != 1 || s.TotalTokens != 1400 || s.CompactedCount != 0 {
		t.Fatalf("unexpected session summary: %+v", s)
	}

	detail := buildSessionDetail(records, s, compacted[s.ID])
	if len(detail.Steps) != 2 {
		t.Fatalf("expected 2 steps, got %d", len(detail.Steps))
	}
	// Step 2 should deduplicate echoed assistant message a1 and keep only the new tool output t1.
	if len(detail.Steps[1].NewMessages) != 1 || detail.Steps[1].NewMessages[0].Role != "tool" {
		t.Fatalf("expected step 2 to have 1 new tool message, got %+v", detail.Steps[1].NewMessages)
	}
}

func TestBuildSessions_SplitsRepeatedShortPrompts(t *testing.T) {
	base := time.Now().Add(-2 * time.Hour).UnixMilli()
	sys := map[string]any{"role": "system", "content": "You are helpful."}
	uHi := map[string]any{"role": "user", "content": "hi"}
	aHi := map[string]any{"role": "assistant", "content": "hello!"}
	u2 := map[string]any{"role": "user", "content": "tell me a joke"}

	records := []rawSessionRecord{
		{
			ID:           "req-aaa000000001",
			CreatedAt:    base,
			StatusCode:   200,
			RequestBody:  makeOpenAIReqBody(t, []map[string]any{sys, uHi}),
			ResponseBody: makeOpenAIRespBody(t, "hello!", nil),
		},
		{
			ID:           "req-aaa000000002",
			CreatedAt:    base + 10_000,
			StatusCode:   200,
			RequestBody:  makeOpenAIReqBody(t, []map[string]any{sys, uHi, aHi, u2}),
			ResponseBody: makeOpenAIRespBody(t, "why did the gopher cross the road?", nil),
		},
		{
			// New independent "hi" session: msg count drops back to 1 (non-system) with no tail overlap.
			ID:           "req-aaa000000003",
			CreatedAt:    base + 60_000,
			StatusCode:   200,
			RequestBody:  makeOpenAIReqBody(t, []map[string]any{sys, uHi}),
			ResponseBody: makeOpenAIRespBody(t, "hello again!", nil),
		},
	}

	sessions, _ := buildSessions(records)
	if len(sessions) != 2 {
		t.Fatalf("expected 2 separate sessions for repeated 'hi', got %d", len(sessions))
	}
}

func TestBuildSessions_CompactionTailOverlap(t *testing.T) {
	base := time.Now().Add(-10 * time.Minute).UnixMilli()
	sys := map[string]any{"role": "system", "content": "You are a coding agent."}
	u1 := map[string]any{"role": "user", "content": "refactor the storage layer carefully"}
	a1 := map[string]any{"role": "assistant", "content": "Step 1: I inspected internal/storage.go and found 3 tables."}
	u2 := map[string]any{"role": "user", "content": "great, now check internal/proxy.go as well for edge cases"}
	a2 := map[string]any{"role": "assistant", "content": "Step 2: I checked internal/proxy.go and found the streaming path."}
	u3 := map[string]any{"role": "user", "content": "proceed with implementing the fix now"}

	// Sliding-window compact: drops u1/a1, replaces with a summary, but keeps the tail message u2/a2!
	summaryMsg := map[string]any{"role": "user", "content": "<compacted_history>Previously refactored storage layer.</compacted_history>"}

	records := []rawSessionRecord{
		{
			ID:           "req-cmp000000001",
			CreatedAt:    base,
			StatusCode:   200,
			RequestBody:  makeOpenAIReqBody(t, []map[string]any{sys, u1, a1, u2}),
			ResponseBody: makeOpenAIRespBody(t, a2["content"].(string), nil),
		},
		{
			ID:           "req-cmp000000002",
			CreatedAt:    base + 30_000,
			StatusCode:   200,
			RequestBody:  makeOpenAIReqBody(t, []map[string]any{sys, summaryMsg, u2, a2, u3}),
			ResponseBody: makeOpenAIRespBody(t, "Implementing the fix now.", nil),
		},
	}

	sessions, compacted := buildSessions(records)
	if len(sessions) != 1 {
		t.Fatalf("expected compacted continuation to stay in 1 session, got %d", len(sessions))
	}
	if sessions[0].CompactedCount != 1 {
		t.Fatalf("expected CompactedCount=1, got %d", sessions[0].CompactedCount)
	}
	if !compacted[sessions[0].ID]["req-cmp000000002"] {
		t.Fatalf("expected second step to be marked compacted")
	}
}

func TestBuildSessions_CompactionSummaryReplacement(t *testing.T) {
	base := time.Now().Add(-10 * time.Minute).UnixMilli()
	sys := map[string]any{"role": "system", "content": "You are a coding agent."}
	u1 := map[string]any{"role": "user", "content": "summarize our progress so we can compact the conversation"}
	summaryResp := "Summary of work so far: we designed the session grouping algorithm, implemented tail-overlap matching, and verified it against SQLite."
	uAfterCompact := map[string]any{
		"role":    "user",
		"content": "Continued session.\n\n" + summaryResp + "\n\nNow write the unit tests.",
	}

	records := []rawSessionRecord{
		{
			ID:           "req-sum000000001",
			CreatedAt:    base,
			StatusCode:   200,
			RequestBody:  makeOpenAIReqBody(t, []map[string]any{sys, u1}),
			ResponseBody: makeOpenAIRespBody(t, summaryResp, nil),
		},
		{
			ID:           "req-sum000000002",
			CreatedAt:    base + 20_000,
			StatusCode:   200,
			RequestBody:  makeOpenAIReqBody(t, []map[string]any{sys, uAfterCompact}),
			ResponseBody: makeOpenAIRespBody(t, "Writing unit tests now.", nil),
		},
	}

	sessions, _ := buildSessions(records)
	if len(sessions) != 1 {
		t.Fatalf("expected summary-compacted continuation to stay in 1 session, got %d", len(sessions))
	}
	if sessions[0].CompactedCount != 1 {
		t.Fatalf("expected CompactedCount=1, got %d", sessions[0].CompactedCount)
	}
}

func TestSessionsWebEndpoints(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "sessions.db")
	storage, err := OpenStorage(StorageConfig{
		SQLite: SQLiteConfig{Path: dbPath},
	})
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	defer storage.Close()

	now := time.Now()
	reqBody := makeOpenAIReqBody(t, []map[string]any{
		{"role": "system", "content": "You are an assistant."},
		{"role": "user", "content": "explain how menshen sessions work"},
	})
	respBody := makeOpenAIRespBody(t, "Sessions group related turns automatically.", nil)
	total := int64(42)

	if err := storage.saveExchangeSync(
		RequestLog{
			ID:          "req-web000000001",
			CreatedAt:   now,
			Path:        "/v1/chat/completions",
			Model:       "gpt-4o",
			Provider:    "openai",
			RequestBody: reqBody,
		},
		ResponseLog{
			RequestID:    "req-web000000001",
			StatusCode:   200,
			DurationMS:   250,
			ResponseBody: respBody,
		},
		&UsageLog{
			RequestID:   "req-web000000001",
			TotalTokens: &total,
		},
	); err != nil {
		t.Fatalf("save exchange: %v", err)
	}

	gw, err := NewGateway(Config{
		Providers: map[string]ProviderConfig{
			"openai": {Name: "openai", BaseURL: "https://api.openai.com/v1", Weight: 1},
		},
	}, storage)
	if err != nil {
		t.Fatalf("new gateway: %v", err)
	}

	// 1. Sessions HTML page
	rec := httptest.NewRecorder()
	gw.ServeWebHTTP(rec, httptest.NewRequest(http.MethodGet, "/sessions", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /sessions status=%d", rec.Code)
	}

	// 2. Sessions JSON list
	rec = httptest.NewRecorder()
	gw.ServeWebHTTP(rec, httptest.NewRequest(http.MethodGet, "/__report/sessions?days=7", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /__report/sessions status=%d", rec.Code)
	}
	var list []SessionSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("unmarshal sessions: %v", err)
	}
	if len(list) != 1 || list[0].Title != "explain how menshen sessions work" {
		t.Fatalf("unexpected sessions list: %+v", list)
	}

	// 3. Session Detail JSON
	rec = httptest.NewRecorder()
	gw.ServeWebHTTP(rec, httptest.NewRequest(http.MethodGet, "/__report/session-detail?id="+list[0].ID+"&days=7", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /__report/session-detail status=%d body=%s", rec.Code, rec.Body.String())
	}
	var detail SessionDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("unmarshal session detail: %v", err)
	}
	if len(detail.Steps) != 1 || detail.Steps[0].ResponseMessage == nil {
		t.Fatalf("unexpected session detail: %+v", detail)
	}
}

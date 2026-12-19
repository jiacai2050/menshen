package menshen

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func openTestSessionStorage(t *testing.T) (*Storage, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "sessions.db")
	st, err := OpenStorage(StorageConfig{
		Path: dbPath,
	})
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() {
		_ = st.Close()
	})
	return st, dbPath
}

func makeOpenAIReqBody(t *testing.T, msgs []map[string]any, extra ...map[string]any) []byte {
	t.Helper()
	payload := map[string]any{
		"model":    "gpt-4o",
		"messages": msgs,
	}
	for _, ex := range extra {
		for k, v := range ex {
			payload[k] = v
		}
	}
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	return b
}

func makeOpenAIRespBody(t *testing.T, content string, reasoning string, toolCalls []map[string]any) []byte {
	t.Helper()
	msg := map[string]any{"role": "assistant", "content": content}
	if reasoning != "" {
		msg["reasoning_content"] = reasoning
	}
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

func saveTestTurn(t *testing.T, st *Storage, id string, ts time.Time, provider, model, path string, status int, reqBody, respBody []byte, tokens int64) {
	t.Helper()
	var usage *UsageLog
	if tokens > 0 {
		tot := tokens
		usage = &UsageLog{RequestID: id, TotalTokens: &tot}
	}
	if err := st.saveExchangeSync(
		RequestLog{
			ID:          id,
			CreatedAt:   ts,
			Path:        path,
			Model:       model,
			Provider:    provider,
			RequestBody: reqBody,
		},
		ResponseLog{
			RequestID:    id,
			StatusCode:   status,
			DurationMS:   200,
			ResponseBody: respBody,
		},
		usage,
	); err != nil {
		t.Fatalf("saveExchangeSync(%s): %v", id, err)
	}
}

func TestSessions_MultiDayAcrossRestartAndStrippedReasoning(t *testing.T) {
	st, dbPath := openTestSessionStorage(t)
	day1 := time.Now().Add(-72 * time.Hour)
	day4 := time.Now().Add(-1 * time.Hour)

	sys1 := map[string]any{"role": "system", "content": "You are a coding agent. time=day1"}
	sys4 := map[string]any{"role": "system", "content": "You are a coding agent. time=day4"}
	u1 := map[string]any{"role": "user", "content": "review unstaged changes, and write result to review.md"}
	tc := []map[string]any{
		{"id": "call_1", "type": "function", "function": map[string]any{"name": "read_file", "arguments": `{ "path": "main.go" }`}},
	}
	// Echoed assistant strips reasoning_content and reformats tool arguments JSON.
	a1Echo := map[string]any{
		"role":    "assistant",
		"content": "Let me inspect main.go.",
		"tool_calls": []map[string]any{
			{"id": "call_1", "type": "function", "function": map[string]any{"name": "read_file", "arguments": `{"path":"main.go"}`}},
		},
	}
	t1 := map[string]any{"role": "tool", "tool_call_id": "call_1", "content": "package main\nfunc main() {}"}

	saveTestTurn(t, st, "req-day000000001", day1, "ds", "deepseek-flash", "/chat/completions", 200,
		makeOpenAIReqBody(t, []map[string]any{sys1, u1}),
		makeOpenAIRespBody(t, "Let me inspect main.go.", "internal thinking stripped on echo", tc),
		500,
	)

	// Simulate full process restart (fresh Storage, zero in-memory state).
	if err := st.Close(); err != nil {
		t.Fatalf("close storage: %v", err)
	}
	st2, err := OpenStorage(StorageConfig{Path: dbPath})
	if err != nil {
		t.Fatalf("reopen storage: %v", err)
	}
	defer st2.Close()

	saveTestTurn(t, st2, "req-day000000002", day4, "ds", "deepseek-flash", "/chat/completions", 200,
		makeOpenAIReqBody(t, []map[string]any{sys4, u1, a1Echo, t1}),
		makeOpenAIRespBody(t, "Looks good, wrote review.md.", "", nil),
		900,
	)

	list, err := st2.Sessions(14, 1, 50, 0)
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 multi-day session across restart, got %d", len(list))
	}
	if list[0].Turns != 2 || list[0].ToolCalls != 1 || list[0].TotalTokens != 1400 {
		t.Fatalf("unexpected summary: %+v", list[0])
	}

	detail, err := st2.SessionDetail(list[0].ID)
	if err != nil {
		t.Fatalf("SessionDetail: %v", err)
	}
	if len(detail.Steps) != 2 {
		t.Fatalf("expected 2 steps, got %d", len(detail.Steps))
	}
	if len(detail.Steps[1].NewMessages) != 1 || detail.Steps[1].NewMessages[0].Role != "tool" {
		t.Fatalf("expected step 2 to deduplicate echoed assistant and keep only tool output, got %+v", detail.Steps[1].NewMessages)
	}
}

func TestSessions_SharedPromptCacheKeyDoesNotMergeUnrelatedSessions(t *testing.T) {
	st, _ := openTestSessionStorage(t)
	now := time.Now().Add(-10 * time.Minute)
	sys := map[string]any{"role": "system", "content": "Shared enterprise template."}
	sharedKey := map[string]any{"prompt_cache_key": "shared-prefix-v1"}

	saveTestTurn(t, st, "req-pck000000001", now, "openai", "gpt-4o", "/chat/completions", 200,
		makeOpenAIReqBody(t, []map[string]any{sys, {"role": "user", "content": "summarize quarterly sales"}}, sharedKey),
		makeOpenAIRespBody(t, "Sales grew 12%.", "", nil),
		100,
	)
	saveTestTurn(t, st, "req-pck000000002", now.Add(30*time.Second), "openai", "gpt-4o", "/chat/completions", 200,
		makeOpenAIReqBody(t, []map[string]any{sys, {"role": "user", "content": "debug nil pointer in proxy.go"}}, sharedKey),
		makeOpenAIRespBody(t, "Check line 42.", "", nil),
		120,
	)

	list, err := st.Sessions(7, 1, 50, 0)
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 separate sessions despite shared prompt_cache_key, got %d", len(list))
	}
}

func TestSessions_RepeatedIdenticalLongPromptNotMerged(t *testing.T) {
	st, _ := openTestSessionStorage(t)
	mon := time.Now().Add(-96 * time.Hour)
	fri := time.Now().Add(-2 * time.Hour)
	sys := map[string]any{"role": "system", "content": "You are a code reviewer."}
	prompt := map[string]any{"role": "user", "content": "review unstaged changes thoroughly and write findings to review.md"}

	// Monday run
	saveTestTurn(t, st, "req-mon000000001", mon, "ds", "deepseek-flash", "/chat/completions", 200,
		makeOpenAIReqBody(t, []map[string]any{sys, prompt}),
		makeOpenAIRespBody(t, "Monday reply: found 3 issues in storage.go.", "", nil),
		200,
	)
	// Friday independent run with identical long first prompt
	saveTestTurn(t, st, "req-fri000000001", fri, "ds", "deepseek-flash", "/chat/completions", 200,
		makeOpenAIReqBody(t, []map[string]any{sys, prompt}),
		makeOpenAIRespBody(t, "Friday reply: found 2 issues in proxy.go.", "", nil),
		200,
	)
	// Friday Turn 2 continues Friday's response
	saveTestTurn(t, st, "req-fri000000002", fri.Add(1*time.Minute), "ds", "deepseek-flash", "/chat/completions", 200,
		makeOpenAIReqBody(t, []map[string]any{
			sys,
			prompt,
			{"role": "assistant", "content": "Friday reply: found 2 issues in proxy.go."},
			{"role": "user", "content": "please fix both issues"},
		}),
		makeOpenAIRespBody(t, "Fixed both issues in proxy.go.", "", nil),
		300,
	)
	// Monday Turn 2 continues Monday's response later on Friday
	saveTestTurn(t, st, "req-mon000000002", fri.Add(2*time.Minute), "ds", "deepseek-flash", "/chat/completions", 200,
		makeOpenAIReqBody(t, []map[string]any{
			sys,
			prompt,
			{"role": "assistant", "content": "Monday reply: found 3 issues in storage.go."},
			{"role": "user", "content": "explain issue #1"},
		}),
		makeOpenAIRespBody(t, "Issue #1 is an unindexed scan.", "", nil),
		300,
	)

	list, err := st.Sessions(14, 1, 50, 0)
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 isolated sessions for Monday & Friday runs, got %d", len(list))
	}
	for _, s := range list {
		if s.Turns != 2 {
			t.Fatalf("expected each isolated session to have 2 turns, got %+v", s)
		}
	}
}

func TestSessions_Tier1bDriftAndTurn1ErrorProviderSwitch(t *testing.T) {
	st, _ := openTestSessionStorage(t)
	now := time.Now().Add(-5 * time.Minute)
	sys := map[string]any{"role": "system", "content": "You are an agent."}
	u1 := map[string]any{"role": "user", "content": "write a monkey test script based on run-monkey.sh"}

	// Step 1: OpenAI returns HTTP 400 (no reply)
	saveTestTurn(t, st, "req-err000000001", now, "openai", "glm-5.2", "/chat/completions", 400,
		makeOpenAIReqBody(t, []map[string]any{sys, u1}),
		[]byte(`{"error":{"message":"bad request"}}`),
		0,
	)
	// Step 2: 11 seconds later, switches to Claude with n=2 -> Tier 1b-err attaches to same session
	saveTestTurn(t, st, "req-err000000002", now.Add(11*time.Second), "claude", "claude-sonnet", "/v1/messages", 200,
		makeOpenAIReqBody(t, []map[string]any{sys, u1, {"role": "user", "content": "continuing after error"}}),
		makeOpenAIRespBody(t, "Step 2 response with slight SSE drift...", "", nil),
		400,
	)
	// Step 3: echoed Step 2 assistant text slightly differs from stored SSE -> Tier 1b bypasses it via input_hash
	saveTestTurn(t, st, "req-err000000003", now.Add(25*time.Second), "claude", "claude-sonnet", "/v1/messages", 200,
		makeOpenAIReqBody(t, []map[string]any{
			sys,
			u1,
			{"role": "user", "content": "continuing after error"},
			{"role": "assistant", "content": "Step 2 response with modified text"},
			{"role": "user", "content": "now add error handling"},
		}),
		makeOpenAIRespBody(t, "Added error handling.", "", nil),
		500,
	)

	list, err := st.Sessions(7, 1, 50, 0)
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	if len(list) != 1 || list[0].Turns != 3 || list[0].ErrorCount != 1 {
		t.Fatalf("expected 1 session with 3 turns and 1 error, got %+v", list)
	}
}

func TestSessions_CompactionSlidingWindowAndSummary(t *testing.T) {
	st, _ := openTestSessionStorage(t)
	now := time.Now().Add(-30 * time.Minute)
	sys := map[string]any{"role": "system", "content": "You are a coding agent."}

	// Sliding-window compaction (Tier 2: last_pair_hash)
	u1 := map[string]any{"role": "user", "content": "refactor the storage layer carefully"}
	a1 := map[string]any{"role": "assistant", "content": "I inspected internal/storage.go and found 5 tables."}
	u2 := map[string]any{"role": "user", "content": "great, now check internal/proxy.go for streaming edge cases"}
	a2Text := "I checked internal/proxy.go and found the streaming buffer path."
	a2 := map[string]any{"role": "assistant", "content": a2Text}
	u3 := map[string]any{"role": "user", "content": "proceed with implementing the fix now"}

	saveTestTurn(t, st, "req-sw0000000001", now, "openai", "gpt-4o", "/chat/completions", 200,
		makeOpenAIReqBody(t, []map[string]any{sys, u1, a1, u2}),
		makeOpenAIRespBody(t, a2Text, "", nil),
		300,
	)
	saveTestTurn(t, st, "req-sw0000000002", now.Add(1*time.Minute), "openai", "gpt-4o", "/chat/completions", 200,
		makeOpenAIReqBody(t, []map[string]any{
			sys,
			{"role": "user", "content": "<compacted>Old turns removed</compacted>"},
			u2,
			a2,
			u3,
		}),
		makeOpenAIRespBody(t, "Implementing the fix now.", "", nil),
		350,
	)

	// Summary-replacement compaction (Tier 3: resp_anchor)
	summaryResp := "Summary of work so far: we designed the session_turns index table, implemented cumulative prefix hashing, and verified it on SQLite."
	saveTestTurn(t, st, "req-sm0000000001", now.Add(10*time.Minute), "claude", "claude-sonnet", "/v1/messages", 200,
		makeOpenAIReqBody(t, []map[string]any{sys, {"role": "user", "content": "summarize our progress so we can compact"}}),
		makeOpenAIRespBody(t, summaryResp, "", nil),
		400,
	)
	saveTestTurn(t, st, "req-sm0000000002", now.Add(11*time.Minute), "claude", "claude-sonnet", "/v1/messages", 200,
		makeOpenAIReqBody(t, []map[string]any{
			sys,
			{"role": "user", "content": "Continued session.\n\n" + summaryResp + "\n\nNow write unit tests."},
		}),
		makeOpenAIRespBody(t, "Writing unit tests now.", "", nil),
		450,
	)

	list, err := st.Sessions(7, 1, 50, 0)
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 compacted sessions, got %d: %+v", len(list), list)
	}
	for _, s := range list {
		if s.Turns != 2 || s.CompactedCount != 1 {
			t.Fatalf("expected turns=2 compacted=1, got %+v", s)
		}
	}
}

func TestSessions_ResponsesAPIPreviousResponseIDAndBackfill(t *testing.T) {
	st, dbPath := openTestSessionStorage(t)
	now := time.Now().Add(-5 * time.Minute)

	// Insert legacy rows directly into request_logs/response_logs/bodies WITHOUT session_turns
	// to verify automatic startup backfill + OpenAI Responses previous_response_id chaining.
	req1 := []byte(`{"model":"gpt-5","input":"hello responses api"}`)
	resp1 := []byte(`{"id":"resp_abc123","object":"response","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi there!"}]}]}`)
	req2 := []byte(`{"model":"gpt-5","previous_response_id":"resp_abc123","input":"what did I just say?"}`)
	resp2 := []byte(`{"id":"resp_def456","object":"response","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"You said hello responses api."}]}]}`)

	insertRaw := func(id string, ts int64, rb, rsb []byte) {
		tx, err := st.db.Begin()
		if err != nil {
			t.Fatalf("begin tx: %v", err)
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`INSERT INTO request_logs (id, model, provider, path, created_at) VALUES (?, 'gpt-5', 'openai', '/v1/responses', ?)`, id, ts); err != nil {
			t.Fatalf("insert raw req: %v", err)
		}
		if _, err := tx.Exec(`INSERT INTO response_logs (request_id, status_code, duration_ms) VALUES (?, 200, 100)`, id); err != nil {
			t.Fatalf("insert raw resp: %v", err)
		}
		if _, err := tx.Exec(`INSERT INTO request_bodies (request_id, content) VALUES (?, ?)`, id, rb); err != nil {
			t.Fatalf("insert raw rb: %v", err)
		}
		if _, err := tx.Exec(`INSERT INTO response_bodies (request_id, content) VALUES (?, ?)`, id, rsb); err != nil {
			t.Fatalf("insert raw rsb: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit raw tx: %v", err)
		}
	}
	insertRaw("req-rsp000000001", now.UnixMilli(), req1, resp1)
	insertRaw("req-rsp000000002", now.Add(30*time.Second).UnixMilli(), req2, resp2)

	if err := st.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// Reopening runs backfillSessionTurns automatically.
	st2, err := OpenStorage(StorageConfig{Path: dbPath})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer st2.Close()

	// Wait briefly for background backfill goroutine to finish.
	var list []SessionSummary
	for range 50 {
		list, err = st2.Sessions(7, 1, 50, 0)
		if err == nil && len(list) == 1 && list[0].Turns == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(list) != 1 || list[0].Turns != 2 {
		t.Fatalf("expected backfilled Responses API session with 2 turns, got %+v (err=%v)", list, err)
	}

	detail, err := st2.SessionDetail(list[0].ID)
	if err != nil {
		t.Fatalf("SessionDetail: %v", err)
	}
	if len(detail.Steps) != 2 || len(detail.Steps[1].NewMessages) != 1 || detail.Steps[1].NewMessages[0].Content != "what did I just say?" {
		t.Fatalf("expected step 2 to preserve incremental Responses API input, got %+v", detail.Steps)
	}
}

func TestSessions_CacheHitNotIndexed(t *testing.T) {
	st, _ := openTestSessionStorage(t)
	ts := time.Now()
	reqBody := makeOpenAIReqBody(t, []map[string]any{{"role": "user", "content": "hello"}})
	respBody := makeOpenAIRespBody(t, "hi there", "", nil)

	saveTestTurn(t, st, "req-orig", ts, "openai", "gpt-4o", "/chat/completions", 200, reqBody, respBody, 100)

	// Cache replay: identical bodies, FromCache=true, no usage.
	if err := st.saveExchangeSync(
		RequestLog{ID: "req-hit", CreatedAt: ts.Add(time.Minute), Path: "/chat/completions", Model: "gpt-4o", Provider: "openai", RequestBody: reqBody},
		ResponseLog{RequestID: "req-hit", StatusCode: 200, DurationMS: 5, ResponseBody: respBody, FromCache: true, CacheHitRequestID: "req-orig"},
		nil,
	); err != nil {
		t.Fatalf("saveExchangeSync(cache hit): %v", err)
	}

	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := st.db.QueryRow(query, args...).Scan(&n); err != nil {
			t.Fatalf("query %q: %v", query, err)
		}
		return n
	}
	if n := count(`SELECT COUNT(*) FROM session_turns WHERE request_id = 'req-hit'`); n != 0 {
		t.Fatalf("cache hit indexed %d session turns, want 0", n)
	}
	if n := count(`SELECT COUNT(*) FROM session_turns WHERE request_id = 'req-orig'`); n != 1 {
		t.Fatalf("original request indexed %d session turns, want 1", n)
	}
	if n := count(`SELECT COUNT(*) FROM session_turns WHERE session_id = (SELECT session_id FROM session_turns WHERE request_id = 'req-orig')`); n != 1 {
		t.Fatalf("session has %d turns, want 1 (cache replay must not duplicate the turn)", n)
	}
}

func TestBackfillSessionTurnsSkipsCacheHits(t *testing.T) {
	st, _ := openTestSessionStorage(t)
	now := time.Now().UnixMilli()
	reqBody := makeOpenAIReqBody(t, []map[string]any{{"role": "user", "content": "hello"}})
	respBody := makeOpenAIRespBody(t, "hi", "", nil)

	// Insert legacy rows directly (no session_turns) to exercise the backfill.
	insert := func(id string, fromCache int) {
		t.Helper()
		if _, err := st.db.Exec(`INSERT INTO request_logs (id, model, provider, path, cache_key, created_at) VALUES (?,?,?,?,?,?)`,
			id, "gpt-4o", "openai", "/chat/completions", "key-"+id, now); err != nil {
			t.Fatal(err)
		}
		if _, err := st.db.Exec(`INSERT INTO response_logs (request_id, status_code, duration_ms, from_cache, cache_hit_request_id) VALUES (?,?,?,?,?)`,
			id, 200, 10, fromCache, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := st.db.Exec(`INSERT INTO request_bodies (request_id, content) VALUES (?,?)`, id, reqBody); err != nil {
			t.Fatal(err)
		}
		if _, err := st.db.Exec(`INSERT INTO response_bodies (request_id, content) VALUES (?,?)`, id, respBody); err != nil {
			t.Fatal(err)
		}
	}
	insert("req-normal", 0)
	insert("req-cache", 1)

	n, err := st.backfillSessionTurnsBatch(200)
	if err != nil {
		t.Fatalf("backfillSessionTurnsBatch: %v", err)
	}
	if n != 1 {
		t.Fatalf("backfill indexed %d rows, want 1 (cache hit skipped)", n)
	}
	var cnt int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM session_turns WHERE request_id = 'req-cache'`).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	if cnt != 0 {
		t.Fatalf("cache hit got %d session turns, want 0", cnt)
	}
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM session_turns WHERE request_id = 'req-normal'`).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	if cnt != 1 {
		t.Fatalf("normal request got %d session turns, want 1", cnt)
	}
}

func TestSessionsFilteredErrorsAndProvider(t *testing.T) {
	st, _ := openTestSessionStorage(t)
	now := time.Now()
	resp := makeOpenAIRespBody(t, "ok", "", nil)

	// Session A: provider p1, two healthy turns.
	a1 := makeOpenAIReqBody(t, []map[string]any{{"role": "user", "content": "alpha task one"}})
	saveTestTurn(t, st, "a1", now, "p1", "m", "/chat/completions", 200, a1, resp, 10)
	a2 := makeOpenAIReqBody(t, []map[string]any{{"role": "user", "content": "alpha task one"}, {"role": "assistant", "content": "ok"}, {"role": "user", "content": "more"}})
	saveTestTurn(t, st, "a2", now.Add(time.Minute), "p1", "m", "/chat/completions", 200, a2, resp, 10)

	// Session B: provider p2, two turns, second errored.
	b1 := makeOpenAIReqBody(t, []map[string]any{{"role": "user", "content": "beta task two"}})
	saveTestTurn(t, st, "b1", now, "p2", "m", "/chat/completions", 200, b1, resp, 10)
	b2 := makeOpenAIReqBody(t, []map[string]any{{"role": "user", "content": "beta task two"}, {"role": "assistant", "content": "ok"}, {"role": "user", "content": "more"}})
	saveTestTurn(t, st, "b2", now.Add(time.Minute), "p2", "m", "/chat/completions", 500, b2, resp, 10)

	all, err := st.SessionsFiltered(7, 2, 50, 0, false, "")
	if err != nil || len(all) != 2 {
		t.Fatalf("unfiltered sessions = %d (err %v), want 2", len(all), err)
	}

	errsOnly, err := st.SessionsFiltered(7, 2, 50, 0, true, "")
	if err != nil || len(errsOnly) != 1 {
		t.Fatalf("errorsOnly sessions = %d (err %v), want 1", len(errsOnly), err)
	}
	if errsOnly[0].ErrorCount == 0 || !slices.Contains(errsOnly[0].Providers, "p2") {
		t.Fatalf("errorsOnly session = %+v, want p2 with errors", errsOnly[0])
	}

	p1, err := st.SessionsFiltered(7, 2, 50, 0, false, "p1")
	if err != nil || len(p1) != 1 || !slices.Contains(p1[0].Providers, "p1") {
		t.Fatalf("provider p1 sessions = %+v (err %v), want 1 with p1", p1, err)
	}

	p2errs, err := st.SessionsFiltered(7, 2, 50, 0, true, "p2")
	if err != nil || len(p2errs) != 1 {
		t.Fatalf("p2+errors sessions = %d (err %v), want 1", len(p2errs), err)
	}
}

func TestSessionsWebEndpoints(t *testing.T) {
	st, _ := openTestSessionStorage(t)
	now := time.Now()
	sys := map[string]any{"role": "system", "content": "You are an assistant."}

	// 1-turn session
	saveTestTurn(t, st, "req-web000000001", now.Add(-2*time.Minute), "openai", "gpt-4o", "/v1/chat/completions", 200,
		makeOpenAIReqBody(t, []map[string]any{sys, {"role": "user", "content": "single turn prompt"}}),
		makeOpenAIRespBody(t, "single turn answer", "", nil),
		42,
	)
	// 2-turn session
	saveTestTurn(t, st, "req-web000000002", now.Add(-1*time.Minute), "openai", "gpt-4o", "/v1/chat/completions", 200,
		makeOpenAIReqBody(t, []map[string]any{sys, {"role": "user", "content": "explain how menshen sessions work"}}),
		makeOpenAIRespBody(t, "Sessions group related turns automatically.", "", nil),
		50,
	)
	saveTestTurn(t, st, "req-web000000003", now, "openai", "gpt-4o", "/v1/chat/completions", 200,
		makeOpenAIReqBody(t, []map[string]any{
			sys,
			{"role": "user", "content": "explain how menshen sessions work"},
			{"role": "assistant", "content": "Sessions group related turns automatically."},
			{"role": "user", "content": "even across multiple days?"},
		}),
		makeOpenAIRespBody(t, "Yes, via cumulative prefix hashing.", "", nil),
		60,
	)

	gw, err := NewGateway(Config{
		Providers: map[string]ProviderConfig{
			"openai": {Name: "openai", BaseURL: "https://api.openai.com/v1"},
		},
	}, st)
	if err != nil {
		t.Fatalf("new gateway: %v", err)
	}

	// 1. Sessions HTML page
	rec := httptest.NewRecorder()
	gw.ServeWebHTTP(rec, httptest.NewRequest(http.MethodGet, "/sessions", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /sessions status=%d", rec.Code)
	}

	// 2. Sessions JSON list defaults to min_turns=2 (multi-turn only)
	rec = httptest.NewRecorder()
	gw.ServeWebHTTP(rec, httptest.NewRequest(http.MethodGet, "/__report/sessions?days=7", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /__report/sessions status=%d", rec.Code)
	}
	var list []SessionSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("unmarshal sessions: %v", err)
	}
	if len(list) != 1 || list[0].Turns != 2 || list[0].Title != "explain how menshen sessions work" {
		t.Fatalf("unexpected default min_turns=2 sessions list: %+v", list)
	}

	// 2b. Explicit min_turns=1 includes single-turn sessions
	rec = httptest.NewRecorder()
	gw.ServeWebHTTP(rec, httptest.NewRequest(http.MethodGet, "/__report/sessions?days=7&min_turns=1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /__report/sessions?min_turns=1 status=%d", rec.Code)
	}
	var allList []SessionSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &allList); err != nil {
		t.Fatalf("unmarshal all sessions: %v", err)
	}
	if len(allList) != 2 {
		t.Fatalf("expected 2 sessions with min_turns=1, got %d", len(allList))
	}

	// 3. Session Detail JSON (no days param needed)
	rec = httptest.NewRecorder()
	gw.ServeWebHTTP(rec, httptest.NewRequest(http.MethodGet, "/__report/session-detail?id="+list[0].ID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /__report/session-detail status=%d body=%s", rec.Code, rec.Body.String())
	}
	var detail SessionDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("unmarshal session detail: %v", err)
	}
	if len(detail.Steps) != 2 || detail.Steps[1].ResponseMessage == nil {
		t.Fatalf("unexpected session detail: %+v", detail)
	}
}

func TestSessions_Tier1bErrDoesNotMergeHealthyTurn1(t *testing.T) {
	st, _ := openTestSessionStorage(t)
	now := time.Now().Add(-5 * time.Minute)
	sys := map[string]any{"role": "system", "content": "You are helpful."}
	uHi := map[string]any{"role": "user", "content": "hi"}

	// Healthy Turn 1 with valid PA (after_reply_hash).
	saveTestTurn(t, st, "req-ok000000001", now, "openai", "gpt-4o", "/chat/completions", 200,
		makeOpenAIReqBody(t, []map[string]any{sys, uHi}),
		makeOpenAIRespBody(t, "Hello from session A!", "", nil),
		50,
	)

	// Unrelated 2-turn request starting with "hi" but completely different assistant reply
	// (e.g. external conversation resumed within 10 minutes). Must NOT merge via Tier 1b-err.
	saveTestTurn(t, st, "req-ok000000002", now.Add(2*time.Minute), "openai", "gpt-4o", "/chat/completions", 200,
		makeOpenAIReqBody(t, []map[string]any{
			sys,
			uHi,
			{"role": "assistant", "content": "Completely different assistant reply from session B."},
			{"role": "user", "content": "follow up in session B"},
		}),
		makeOpenAIRespBody(t, "Answer for session B.", "", nil),
		80,
	)

	list, err := st.Sessions(7, 1, 50, 0)
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 separate sessions (healthy Turn-1 with PA must not merge unrelated Turn-2), got %d", len(list))
	}
}

func TestSessions_CTESpansWindow(t *testing.T) {
	st, _ := openTestSessionStorage(t)
	dayOld := time.Now().Add(-20 * 24 * time.Hour) // outside 14-day window
	dayNew := time.Now().Add(-1 * time.Hour)       // inside 14-day window
	sys := map[string]any{"role": "system", "content": "You are helpful."}
	u1 := map[string]any{"role": "user", "content": "plan database migration carefully"}
	a1 := "Here is step 1 of the database migration plan."

	// Save turns spanning outside and inside the 14-day window.
	if err := st.saveExchangeSync(
		RequestLog{
			ID:          "req-nb000000001",
			CreatedAt:   dayOld,
			Path:        "/chat/completions",
			Model:       "gpt-4o",
			Provider:    "openai",
			RequestBody: makeOpenAIReqBody(t, []map[string]any{sys, u1}),
		},
		ResponseLog{
			RequestID:    "req-nb000000001",
			StatusCode:   200,
			DurationMS:   150,
			ResponseBody: makeOpenAIRespBody(t, a1, "", nil),
		},
		nil,
	); err != nil {
		t.Fatalf("save turn 1: %v", err)
	}

	if err := st.saveExchangeSync(
		RequestLog{
			ID:        "req-nb000000002",
			CreatedAt: dayNew,
			Path:      "/chat/completions",
			Model:     "gpt-4o",
			Provider:  "openai",
			RequestBody: makeOpenAIReqBody(t, []map[string]any{
				sys,
				u1,
				{"role": "assistant", "content": a1},
				{"role": "user", "content": "proceed with step 2"},
			}),
		},
		ResponseLog{
			RequestID:    "req-nb000000002",
			StatusCode:   200,
			DurationMS:   180,
			ResponseBody: makeOpenAIRespBody(t, "Executing step 2.", "", nil),
		},
		nil,
	); err != nil {
		t.Fatalf("save turn 2: %v", err)
	}

	// Query 14-day window with default minTurns=2: CTE must include the full 2-turn session
	// because its latest turn is within 14 days, even though Turn 1 was 20 days ago.
	list, err := st.Sessions(14, 0, 50, 0)
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	if len(list) != 1 || list[0].Turns != 2 {
		t.Fatalf("expected 1 session with full Turns=2 across 14-day boundary, got %+v", list)
	}
}

func TestParseWorkflowResponse_SSEMidStreamError(t *testing.T) {
	sse := []byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"partial\"}}\n\nevent: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n")
	msg, errMsg, _ := parseWorkflowResponse(sse, 200)
	if msg == nil || msg.Content != "partial" {
		t.Fatalf("expected partial message content, got %+v", msg)
	}
	if errMsg != "Overloaded" {
		t.Fatalf("expected SSE error message %q, got %q", "Overloaded", errMsg)
	}
}

func TestBuildSessionDetail_SystemPromptAddedOnLaterStep(t *testing.T) {
	turn1Body := makeOpenAIReqBody(t, []map[string]any{
		{"role": "user", "content": "hello without system"},
	})
	turn2Body := makeOpenAIReqBody(t, []map[string]any{
		{"role": "system", "content": "you are helpful"},
		{"role": "user", "content": "hello without system"},
		{"role": "assistant", "content": "hi there"},
		{"role": "user", "content": "follow up"},
	})

	meta1 := extractSessionTurnMeta("req-sys1", 1000, "/v1/chat/completions", 200, turn1Body, makeOpenAIRespBody(t, "hi there", "", nil))
	records := []rawSessionRecord{
		{
			ID:            "req-sys1",
			CreatedAt:     1000,
			Path:          "/v1/chat/completions",
			StatusCode:    200,
			MessagesCount: meta1.MessagesCount, // 1 (no system prompt)
			InputHash:     meta1.InputHash,
			ResponseBody:  makeOpenAIRespBody(t, "hi there", "", nil),
		},
		{
			ID:            "req-sys2",
			CreatedAt:     2000,
			Path:          "/v1/chat/completions",
			StatusCode:    200,
			MessagesCount: 4, // system + 3 messages
			RequestBody:   turn2Body,
			ResponseBody:  makeOpenAIRespBody(t, "sure", "", nil),
		},
	}

	fallbackCalled := false
	detail := buildSessionDetail("sess-sys", records, func(reqID string) []byte {
		if reqID == "req-sys1" {
			fallbackCalled = true
			return turn1Body
		}
		return nil
	})
	if !fallbackCalled {
		t.Fatalf("expected loadReqBody fallback when msgCount==0 but InputHash is non-empty")
	}
	if len(detail.Steps) != 2 || len(detail.Steps[0].NewMessages) != 1 || detail.Steps[0].NewMessages[0].Content != "hello without system" {
		t.Fatalf("expected step 1 message preserved via fallback, got %+v", detail.Steps[0].NewMessages)
	}
}

package agy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// runHookCapture feeds stdin to RunAgyHook and captures its stdout.
func runHookCapture(t *testing.T, endpoint, token, stdin string) string {
	t.Helper()
	sf, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	defer sf.Close()
	if _, err := sf.WriteString(stdin); err != nil {
		t.Fatal(err)
	}
	if _, err := sf.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	oldStdin := os.Stdin
	os.Stdin = sf

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	os.Stdout = w

	RunAgyHook(endpoint, token)

	_ = w.Close()
	os.Stdout = oldStdout
	os.Stdin = oldStdin
	out, _ := io.ReadAll(r)
	return string(out)
}

func TestRunAgyHookIncremental(t *testing.T) {
	t.Setenv("MENSHEN_CAPTURE_DIR", t.TempDir())

	var mu sync.Mutex
	var posted []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var p Payload
		_ = json.Unmarshal(body, &p)
		mu.Lock()
		posted = append(posted, p.ID)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ingested":true,"duplicate":false}`))
	}))
	defer server.Close()

	transcript := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	content := `{"step_index":0,"type":"USER_INPUT","content":"<USER_REQUEST>hi</USER_REQUEST>"}
{"step_index":1,"type":"PLANNER_RESPONSE","model":"gemini","created_at":"2026-12-19T10:00:00Z","input_tokens":10,"output_tokens":5,"content":"hello"}
{"step_index":2,"type":"USER_INPUT","content":"<USER_REQUEST>more</USER_REQUEST>"}
{"step_index":3,"type":"PLANNER_RESPONSE","model":"gemini","created_at":"2026-12-19T10:01:00Z","input_tokens":20,"output_tokens":8,"content":"ok"}
`
	if err := os.WriteFile(transcript, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	stdin, _ := json.Marshal(map[string]string{"conversationId": "conv", "transcriptPath": transcript})

	if out := runHookCapture(t, server.URL, "", string(stdin)); out != "{}\n" {
		t.Fatalf("stdout = %q, want {}\\n", out)
	}
	mu.Lock()
	first := append([]string(nil), posted...)
	mu.Unlock()
	if len(first) != 2 || first[0] != "agy-conv-1" || first[1] != "agy-conv-3" {
		t.Fatalf("first run posted = %v, want [agy-conv-1 agy-conv-3]", first)
	}

	// Same transcript again: cursor advanced, no new posts.
	runHookCapture(t, server.URL, "", string(stdin))
	mu.Lock()
	total := len(posted)
	mu.Unlock()
	if total != 2 {
		t.Fatalf("after second run posted count = %d, want 2 (incremental)", total)
	}
}

func TestRunAgyHookFailOpen(t *testing.T) {
	t.Setenv("MENSHEN_CAPTURE_DIR", t.TempDir())
	if out := runHookCapture(t, "http://127.0.0.1:1", "", "not-json"); out != "{}\n" {
		t.Fatalf("invalid stdin stdout = %q, want {}\\n", out)
	}
	if out := runHookCapture(t, "http://127.0.0.1:1", "", ""); out != "{}\n" {
		t.Fatalf("empty stdin stdout = %q, want {}\\n", out)
	}
}

func TestRetrySpoolDropsPermanentAndCorrupt(t *testing.T) {
	t.Setenv("MENSHEN_CAPTURE_DIR", t.TempDir())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad request", http.StatusBadRequest)
	}))
	defer server.Close()

	if err := spoolPayload(Payload{ID: "agy-c-1", SessionID: "c", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(spoolDir(), "corrupt.json"), []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}

	retrySpool(server.Client(), server.URL, "")

	entries, err := os.ReadDir(spoolDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("spool has %d files, want 0 (400 + corrupt dropped)", len(entries))
	}
}

func TestRetrySpoolKeepsOnTransportError(t *testing.T) {
	t.Setenv("MENSHEN_CAPTURE_DIR", t.TempDir())
	if err := spoolPayload(Payload{ID: "agy-c-2", SessionID: "c", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 500 * time.Millisecond}
	retrySpool(client, "http://127.0.0.1:1", "") // unreachable

	entries, err := os.ReadDir(spoolDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("spool has %d files, want 1 (kept on transport error)", len(entries))
	}
}

func TestRunAgyHookSavesCursorOnPartialFailure(t *testing.T) {
	t.Setenv("MENSHEN_CAPTURE_DIR", t.TempDir())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var p Payload
		_ = json.Unmarshal(body, &p)
		if p.ID == "agy-conv-1" {
			_, _ = w.Write([]byte(`{"ingested":true}`))
			return
		}
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer server.Close()

	transcript := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	content := `{"step_index":0,"type":"USER_INPUT","content":"<USER_REQUEST>hi</USER_REQUEST>"}
{"step_index":1,"type":"PLANNER_RESPONSE","model":"gemini","created_at":"2026-12-19T10:00:00Z","input_tokens":10,"output_tokens":5,"content":"hello"}
{"step_index":2,"type":"USER_INPUT","content":"<USER_REQUEST>more</USER_REQUEST>"}
{"step_index":3,"type":"PLANNER_RESPONSE","model":"gemini","created_at":"2026-12-19T10:01:00Z","input_tokens":20,"output_tokens":8,"content":"ok"}
`
	if err := os.WriteFile(transcript, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	stdin, _ := json.Marshal(map[string]string{"conversationId": "conv", "transcriptPath": transcript})
	runHookCapture(t, server.URL, "", string(stdin))

	if got := loadCursor("conv"); got != 1 {
		t.Fatalf("cursor = %d, want 1 (step 1 saved despite step 3 failure)", got)
	}
}

package copilot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/jiacai2050/menshen/internal/hookutil"
)

func runHookWithStdin(t *testing.T, stdin string, endpoint, token string) {
	t.Helper()
	origStdin := os.Stdin
	origStdout := os.Stdout
	defer func() {
		os.Stdin = origStdin
		os.Stdout = origStdout
	}()

	rIn, wIn, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = wIn.WriteString(stdin)
	_ = wIn.Close()
	os.Stdin = rIn

	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	os.Stdout = devNull

	RunCopilotHook(endpoint, token)
}

func TestRunCopilotHookIncrementalAndSnakeCase(t *testing.T) {
	captureRoot := t.TempDir()
	t.Setenv("MENSHEN_CAPTURE_DIR", captureRoot)

	var mu sync.Mutex
	var received []Payload
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != hookutil.IngestPath {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var p Payload
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		received = append(received, p)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	eventsPath := filepath.Join(t.TempDir(), "events.jsonl")
	line1 := `{"id":"ur-1","type":"session.usage_record","timestamp":"2026-12-19T10:00:01Z","data":{"usage":{"accounting":{"usageId":"u1"},"model":"gpt-5.6-luna","duration":500,"inputTokens":100,"outputTokens":10,"cacheReadTokens":0,"finishReason":"stop"}}}` + "\n"
	msg1 := `{"id":"am-1","type":"assistant.message","timestamp":"2026-12-19T10:00:01.005Z","data":{"apiCallId":"u1","content":"hello"}}` + "\n"
	line2 := `{"id":"ur-2","type":"session.usage_record","timestamp":"2026-12-19T10:00:02Z","data":{"usage":{"accounting":{"usageId":"u2"},"model":"gpt-5.6-luna","duration":600,"inputTokens":120,"outputTokens":20,"cacheReadTokens":80,"finishReason":"stop"}}}` + "\n"
	msg2 := `{"id":"am-2","type":"assistant.message","timestamp":"2026-12-19T10:00:02.005Z","data":{"apiCallId":"u2","content":"world"}}` + "\n"
	if err := os.WriteFile(eventsPath, []byte(line1+msg1), 0o644); err != nil {
		t.Fatal(err)
	}

	// First run: camelCase stdin.
	stdin1, _ := json.Marshal(map[string]string{"sessionId": "sess-1", "transcriptPath": eventsPath})
	runHookWithStdin(t, string(stdin1), srv.URL, "secret")
	if len(received) != 1 || received[0].ID != "copilot-ur-1" {
		t.Fatalf("after run 1 received = %+v, want [copilot-ur-1]", received)
	}
	if received[0].SessionID != "sess-1" {
		t.Fatalf("fallback session = %q, want sess-1", received[0].SessionID)
	}

	// Second run: append ur-2 WITHOUT its assistant.message yet -> must defer.
	if err := os.WriteFile(eventsPath, []byte(line1+msg1+line2), 0o644); err != nil {
		t.Fatal(err)
	}
	stdin2, _ := json.Marshal(map[string]string{"session_id": "sess-1", "transcript_path": eventsPath})
	runHookWithStdin(t, string(stdin2), srv.URL, "secret")
	if len(received) != 1 {
		t.Fatalf("after run 2 (missing assistant.message) received %d payloads, want 1", len(received))
	}

	// Third run: assistant.message arrives -> ur-2 is now emitted with VS Code snake_case stdin.
	if err := os.WriteFile(eventsPath, []byte(line1+msg1+line2+msg2), 0o644); err != nil {
		t.Fatal(err)
	}
	runHookWithStdin(t, string(stdin2), srv.URL, "secret")
	if len(received) != 2 || received[1].ID != "copilot-ur-2" {
		t.Fatalf("after run 3 received = %+v, want [copilot-ur-1, copilot-ur-2]", received)
	}
}

func TestRunCopilotHookGroupsSubagentWithParent(t *testing.T) {
	for _, first := range []string{"parent", "call_child"} {
		t.Run(first, func(t *testing.T) {
			t.Setenv("MENSHEN_CAPTURE_DIR", t.TempDir())

			var received []Payload
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var p Payload
				if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				received = append(received, p)
			}))
			defer srv.Close()

			eventsPath := filepath.Join(t.TempDir(), "events.jsonl")
			events := `{"id":"start","type":"session.start","data":{"sessionId":"parent"}}` + "\n" +
				`{"id":"ur-1","type":"session.usage_record","timestamp":"2026-12-19T10:00:01Z","data":{"usage":{"model":"model","accounting":{"sourceSessionId":"parent"}}}}` + "\n" +
				`{"id":"ur-2","type":"session.usage_record","timestamp":"2026-12-19T10:00:02Z","agentId":"call_child","data":{"usage":{"model":"model","accounting":{"sourceSessionId":"child"}}}}` + "\n"
			if err := os.WriteFile(eventsPath, []byte(events), 0o644); err != nil {
				t.Fatal(err)
			}
			run := func(id string) {
				stdin, err := json.Marshal(map[string]string{"sessionId": id, "transcriptPath": eventsPath})
				if err != nil {
					t.Fatal(err)
				}
				runHookWithStdin(t, string(stdin), srv.URL, "")
			}
			second := "parent"
			if first == second {
				second = "call_child"
			}
			run(first)
			run(second)
			if len(received) != 2 {
				t.Fatalf("received %d payloads, want 2", len(received))
			}
			for i, wantID := range []string{"copilot-ur-1", "copilot-ur-2"} {
				p := received[i]
				if p.ID != wantID {
					t.Errorf("payload %d ID = %q, want %q", i, p.ID, wantID)
				}
				if p.SessionID != "parent" {
					t.Errorf("payload %d session = %q, want parent", i, p.SessionID)
				}
			}
			if got := loadCursor("parent"); got != "ur-2" {
				t.Errorf("parent cursor = %q, want ur-2", got)
			}
			if got := loadCursor("call_child"); got != "" {
				t.Errorf("child cursor = %q, want empty", got)
			}
			events += `{"id":"ur-3","type":"session.usage_record","timestamp":"2026-12-19T10:00:03Z","data":{"usage":{"model":"model"}}}` + "\n"
			if err := os.WriteFile(eventsPath, []byte(events), 0o644); err != nil {
				t.Fatal(err)
			}
			run(second)
			if len(received) != 3 || received[2].ID != "copilot-ur-3" || received[2].SessionID != "parent" {
				t.Fatalf("incremental payloads = %+v, want one new parent payload", received)
			}
		})
	}
}

func TestRunCopilotHookRejectsInvalidTranscriptSession(t *testing.T) {
	t.Setenv("MENSHEN_CAPTURE_DIR", t.TempDir())
	eventsPath := filepath.Join(t.TempDir(), "events.jsonl")
	events := `{"id":"start","type":"session.start","data":{"sessionId":"../invalid"}}` + "\n" +
		`{"id":"ur-1","type":"session.usage_record","timestamp":"2026-12-19T10:00:01Z","data":{"usage":{"model":"model"}}}` + "\n"
	if err := os.WriteFile(eventsPath, []byte(events), 0o644); err != nil {
		t.Fatal(err)
	}
	received := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = true
	}))
	defer srv.Close()
	stdin, err := json.Marshal(map[string]string{"sessionId": "call_child", "transcriptPath": eventsPath})
	if err != nil {
		t.Fatal(err)
	}
	runHookWithStdin(t, string(stdin), srv.URL, "")
	if received {
		t.Fatal("received a payload for an invalid transcript session ID")
	}
}

func TestRunCopilotHookFallsBackOnMissingOrMalformedStartSession(t *testing.T) {
	cases := []struct {
		name  string
		start string
	}{
		{name: "missing_session_id", start: `{"id":"start","type":"session.start","data":{}}`},
		{name: "malformed_data", start: `{"id":"start","type":"session.start","data":"oops"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MENSHEN_CAPTURE_DIR", t.TempDir())
			eventsPath := filepath.Join(t.TempDir(), "events.jsonl")
			events := tc.start + "\n" +
				`{"id":"ur-1","type":"session.usage_record","timestamp":"2026-12-19T10:00:01Z","data":{"usage":{"model":"model"}}}` + "\n"
			if err := os.WriteFile(eventsPath, []byte(events), 0o644); err != nil {
				t.Fatal(err)
			}
			var received []Payload
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var p Payload
				if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				received = append(received, p)
			}))
			defer srv.Close()

			stdin, err := json.Marshal(map[string]string{"sessionId": "fallback-sess", "transcriptPath": eventsPath})
			if err != nil {
				t.Fatal(err)
			}
			runHookWithStdin(t, string(stdin), srv.URL, "")
			if len(received) != 1 || received[0].SessionID != "fallback-sess" {
				t.Fatalf("received = %+v, want one payload with session fallback-sess", received)
			}
		})
	}
}

func TestRetrySpoolKeeps401AndDrops400(t *testing.T) {
	dir := t.TempDir()
	_ = hookutil.SpoolPayload(dir, Payload{ID: "copilot-401", SessionID: "s", Model: "m"})
	srv401 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer srv401.Close()

	hookutil.RetrySpool(srv401.Client(), dir, srv401.URL, "wrong")
	if _, err := os.Stat(filepath.Join(hookutil.SpoolDir(dir), "copilot-401.json")); err != nil {
		t.Fatalf("401 spool file should be kept for retry: %v", err)
	}

	srv400 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad request", http.StatusBadRequest)
	}))
	defer srv400.Close()

	hookutil.RetrySpool(srv400.Client(), dir, srv400.URL, "secret")
	if _, err := os.Stat(filepath.Join(hookutil.SpoolDir(dir), "copilot-401.json")); !os.IsNotExist(err) {
		t.Fatalf("400 spool file should be dropped; err=%v", err)
	}
}

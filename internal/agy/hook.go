package agy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type hookPayload struct {
	ConversationID string `json:"conversationId"`
	TranscriptPath string `json:"transcriptPath"`
}

// RunAgyHook is the Antigravity PostInvocation hook entrypoint. Fail-open: it
// always prints {} and never blocks the agent, even on error.
func RunAgyHook(endpoint, token string) {
	defer fmt.Fprintln(os.Stdout, "{}")

	raw, err := io.ReadAll(os.Stdin)
	if err != nil {
		return
	}
	var hp hookPayload
	if json.Unmarshal(raw, &hp) != nil || !safeID(hp.ConversationID) || hp.TranscriptPath == "" {
		return
	}

	client := &http.Client{Timeout: 5 * time.Second}
	retrySpool(client, endpoint, token)

	data, err := os.ReadFile(expandHome(hp.TranscriptPath))
	if err != nil {
		return
	}
	steps := ParseSteps(data)
	last := loadCursor(hp.ConversationID)
	start := last
	// Persist progress even when a later step fails mid-run, so successful
	// steps are not re-sent on the next invocation.
	defer func() {
		if last != start {
			_ = saveCursor(hp.ConversationID, last)
		}
	}()
	for i, s := range steps {
		if s.Type != "PLANNER_RESPONSE" || s.StepIndex <= last {
			continue
		}
		p := BuildPayload(hp.ConversationID, steps, i)
		if _, err := postPayload(client, endpoint, token, p); err != nil {
			_ = spoolPayload(p)
			return
		}
		last = s.StepIndex
	}
}

// postPayload returns the HTTP status (0 on transport error) and a non-nil error
// for any non-200 outcome, so callers can tell permanent from retryable failures.
func postPayload(client *http.Client, endpoint, token string, p Payload) (int, error) {
	data, err := json.Marshal(p)
	if err != nil {
		return 0, err
	}
	url := strings.TrimRight(endpoint, "/") + "/__ingest/agy"
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, fmt.Errorf("ingest returned status %d", resp.StatusCode)
	}
	return resp.StatusCode, nil
}

func retrySpool(client *http.Client, endpoint, token string) {
	entries, err := os.ReadDir(spoolDir())
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(spoolDir(), e.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var p Payload
		if json.Unmarshal(data, &p) != nil {
			_ = os.Remove(path) // corrupt: drop so it never replays
			continue
		}
		status, err := postPayload(client, endpoint, token, p)
		if err == nil {
			_ = os.Remove(path)
			continue
		}
		if status >= 400 && status < 500 {
			_ = os.Remove(path) // permanent client error: drop
			continue
		}
		return // transport/5xx: server likely down, stop retrying this round
	}
}

func expandHome(path string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return path
}

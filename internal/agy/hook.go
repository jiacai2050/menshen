package agy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/jiacai2050/menshen/internal/hookutil"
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
	if json.Unmarshal(raw, &hp) != nil || !hookutil.SafeID(hp.ConversationID) || hp.TranscriptPath == "" {
		return
	}

	client := &http.Client{Timeout: 5 * time.Second}
	retrySpool(client, endpoint, token)

	data, err := os.ReadFile(hookutil.ExpandHome(hp.TranscriptPath))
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
		if s.Model == "" {
			last = s.StepIndex
			continue
		}
		if _, err := time.Parse(time.RFC3339, s.CreatedAt); err != nil {
			last = s.StepIndex
			continue
		}
		p := BuildPayload(hp.ConversationID, steps, i)
		if status, err := hookutil.PostPayload(client, endpoint, token, p); err != nil {
			// Skip permanently rejected records instead of stalling the cursor.
			if hookutil.IsPermanentStatus(status) {
				last = s.StepIndex
				continue
			}
			_ = spoolPayload(p)
			return
		}
		last = s.StepIndex
	}
}

func retrySpool(client *http.Client, endpoint, token string) {
	hookutil.RetrySpool(client, captureDir(), endpoint, token)
}

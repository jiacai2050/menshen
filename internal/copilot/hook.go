package copilot

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jiacai2050/menshen/internal/hookutil"
)

// hookPayload accepts both camelCase (Copilot CLI) and snake_case (VS Code compatible).
type hookPayload struct {
	SessionID      string `json:"sessionId"`
	SessionIDSnake string `json:"session_id"`
	TranscriptPath string `json:"transcriptPath"`
	TranscriptAlt  string `json:"transcript_path"`
}

func (h hookPayload) sessionID() string {
	if h.SessionID != "" {
		return h.SessionID
	}
	return h.SessionIDSnake
}

func (h hookPayload) transcriptPath() string {
	if h.TranscriptPath != "" {
		return h.TranscriptPath
	}
	return h.TranscriptAlt
}

// captureDir is the runtime state root for Copilot hook cursors and spool.
// MENSHEN_CAPTURE_DIR overrides it (used by tests and custom deployments).
func captureDir() string {
	if d := os.Getenv("MENSHEN_CAPTURE_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".menshen-copilot-capture"
	}
	return filepath.Join(home, ".copilot", "menshen-capture")
}

type cursor struct {
	LastEventID string `json:"last_event_id"`
	UpdatedAt   string `json:"updated_at"`
}

func loadCursor(sessionID string) string {
	var c cursor
	if !hookutil.LoadCursor(captureDir(), sessionID, &c) {
		return ""
	}
	return c.LastEventID
}

func saveCursor(sessionID, lastEventID string) error {
	return hookutil.SaveCursor(captureDir(), sessionID, cursor{
		LastEventID: lastEventID,
		UpdatedAt:   time.Now().UTC().Format(time.RFC3339),
	})
}

func transcriptSessionID(events []Event, fallback string) string {
	for _, event := range events {
		if event.Type != "session.start" {
			continue
		}
		var start struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(event.Data, &start) != nil {
			return fallback
		}
		return cmp.Or(start.SessionID, fallback)
	}
	return fallback
}

// RunCopilotHook is the GitHub Copilot CLI hook entrypoint (agentStop /
// subagentStop / preCompact). Fail-open: always prints {} and never blocks.
func RunCopilotHook(endpoint, token string) {
	defer fmt.Fprintln(os.Stdout, "{}")

	raw, err := io.ReadAll(os.Stdin)
	if err != nil {
		return
	}
	var hp hookPayload
	if json.Unmarshal(raw, &hp) != nil {
		return
	}
	sessionID := hp.sessionID()
	transcriptPath := hp.transcriptPath()
	if !hookutil.SafeID(sessionID) || transcriptPath == "" {
		return
	}

	client := &http.Client{Timeout: 5 * time.Second}
	hookutil.RetrySpool(client, captureDir(), endpoint, token)

	data, err := os.ReadFile(hookutil.ExpandHome(transcriptPath))
	if err != nil {
		return
	}
	events := ParseEvents(data)
	sessionID = transcriptSessionID(events, sessionID)
	if !hookutil.SafeID(sessionID) {
		return
	}
	start := loadCursor(sessionID)
	last := start
	defer func() {
		if last != start {
			_ = saveCursor(sessionID, last)
		}
	}()

	for _, p := range BuildPayloads(sessionID, events, start) {
		if status, err := hookutil.PostPayload(client, endpoint, token, p); err != nil {
			// Skip permanently rejected records instead of stalling the cursor.
			if hookutil.IsPermanentStatus(status) {
				last = strings.TrimPrefix(p.ID, "copilot-")
				continue
			}
			_ = hookutil.SpoolPayload(captureDir(), p)
			return
		}
		last = strings.TrimPrefix(p.ID, "copilot-")
	}
}

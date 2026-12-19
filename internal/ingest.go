package menshen

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/jiacai2050/menshen/internal/hookutil"
)

const ingestPath = hookutil.IngestPath

// handleIngest stores a captured agent model invocation (Antigravity, Copilot,
// etc.). Idempotent on payload id; turns are grouped under the explicit session id.
func (g *Gateway) handleIngest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "failed to read body", http.StatusBadRequest)
		return
	}
	var p hookutil.Payload
	if err := json.Unmarshal(body, &p); err != nil {
		http.Error(w, "invalid JSON payload", http.StatusBadRequest)
		return
	}
	if p.ID == "" || p.SessionID == "" || p.Model == "" {
		http.Error(w, "id, session_id and model are required", http.StatusBadRequest)
		return
	}
	createdAt, err := time.Parse(time.RFC3339, p.CreatedAt)
	if err != nil {
		http.Error(w, "created_at must be RFC3339", http.StatusBadRequest)
		return
	}
	if g.storage == nil {
		http.Error(w, "storage unavailable", http.StatusServiceUnavailable)
		return
	}

	statusCode := p.StatusCode
	if statusCode == 0 {
		statusCode = http.StatusOK
	}
	requestLog := RequestLog{
		ID:          p.ID,
		CreatedAt:   createdAt,
		Path:        p.Path,
		Model:       p.Model,
		Provider:    p.Provider,
		RequestBody: p.RequestBody,
	}
	responseLog := ResponseLog{
		RequestID:    p.ID,
		StatusCode:   statusCode,
		ResponseBody: p.ResponseBody,
		DurationMS:   p.DurationMS,
	}
	var usage *UsageLog
	if p.Usage != nil {
		usage = &UsageLog{
			RequestID:        p.ID,
			PromptTokens:     &p.Usage.PromptTokens,
			CompletionTokens: &p.Usage.CompletionTokens,
			TotalTokens:      &p.Usage.TotalTokens,
			CachedTokens:     &p.Usage.CachedTokens,
		}
	}

	duplicate, err := g.storage.SaveIngestedExchange(requestLog, responseLog, usage, p.SessionID)
	if err != nil {
		logError("[agy-ingest] save %s failed: %v", p.ID, err)
		http.Error(w, "failed to store exchange", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]bool{"ingested": !duplicate, "duplicate": duplicate})
}

package menshen

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"
)

const (
	sessionCompactMaxGapSameSystemMS = 6 * 60 * 60 * 1000  // 6 hours when system_hash matches
	sessionCompactMaxGapDiffSystemMS = 30 * 60 * 1000      // 30 minutes when system_hash differs
	sessionCompactMaxGapToolCallMS   = 24 * 60 * 60 * 1000 // 24 hours when tool_calls are present
	sessionErrRecoveryGapMS          = 10 * 60 * 1000      // 10 minutes for Turn-1 error recovery
	sessionSingleTurnRetryGapMS      = 5 * 60 * 1000       // 5 minutes for identical 1-turn retries
	minLastPairTextLen               = 32
	minSummaryAnchorLen              = 40
	minSummaryUserTextLen            = 80
	maxSummaryAnchorRunes            = 80
	maxSessionTitleRunes             = 140
)

type rawSessionRecord struct {
	ID               string
	CreatedAt        int64
	Model            string
	Provider         string
	Path             string
	StatusCode       int
	DurationMS       int64
	FromCache        bool
	Compacted        bool
	MessagesCount    int
	InputHash        string
	PromptTokens     int64
	CompletionTokens int64
	TotalTokens      int64
	CachedTokens     int64
	RequestBody      []byte
	ResponseBody     []byte
}

type parsedWorkflowRequest struct {
	ExplicitSessionID  string
	PreviousResponseID string
	SystemPrompt       string
	SystemHash         string
	Messages           []WorkflowMessage
	MsgHashes          []string
	PrefixChain        []string // 0-based: PrefixChain[i] = chain(0..i)
	FirstUserText      string
	LastAssistantIdx   int // -1 if none
	TotalMsgCount      int // includes system prompt if present
}

type sessionTurnMeta struct {
	RequestID          string
	CreatedAt          int64
	Title              string
	LastInputPreview   string
	MessagesCount      int
	ToolCalls          int
	HasError           bool
	ExplicitID         string
	PreviousResponseID string
	SystemHash         string
	InputHash          string // PI = chain(0..n-1)
	AfterReplyHash     string // PA = hash(PI | hash(resp))
	LastPairHash       string // PL = hash(h_{n-1} | hash(resp))
	ResponseID         string
	RespAnchor         string
	Req                parsedWorkflowRequest
}

type turnCandidate struct {
	SessionID      string
	CreatedAt      int64
	SystemHash     string
	AfterReplyHash string
	HasError       bool
	ToolCalls      int
}

// extractSessionTurnMeta computes all persisted metadata and matching hashes
// (PI, PA, PL, system_hash, explicit_id, response_id, resp_anchor) for one turn.
func extractSessionTurnMeta(reqID string, createdAt int64, path string, statusCode int, reqBody, respBody []byte) sessionTurnMeta {
	req := parseWorkflowRequest(reqBody)
	respMsg, respErr, respID := parseWorkflowResponse(respBody, statusCode)

	title := truncateRunes(strings.TrimSpace(req.FirstUserText), maxSessionTitleRunes)
	if title == "" {
		title = truncateRunes(strings.TrimSpace(req.SystemPrompt), maxSessionTitleRunes)
	}
	if title == "" {
		title = path
	}

	meta := sessionTurnMeta{
		RequestID:          reqID,
		CreatedAt:          createdAt,
		Title:              title,
		LastInputPreview:   extractLastInputPreview(req, title),
		MessagesCount:      req.TotalMsgCount,
		HasError:           statusCode >= 400 || respErr != "",
		ExplicitID:         req.ExplicitSessionID,
		PreviousResponseID: req.PreviousResponseID,
		SystemHash:         req.SystemHash,
		ResponseID:         respID,
		Req:                req,
	}

	n := len(req.PrefixChain)
	if n > 0 {
		meta.InputHash = req.PrefixChain[n-1] // PI = chain(0..n-1)
	}

	if respMsg != nil && statusCode >= 200 && statusCode < 300 && respErr == "" {
		meta.ToolCalls = len(respMsg.ToolCalls)
		respHash := hashWorkflowMessage(*respMsg)
		if meta.InputHash != "" {
			meta.AfterReplyHash = shortSHA256(meta.InputHash + "|" + respHash) // PA
		}
		if n > 0 {
			lastInput := req.Messages[n-1]
			if len(strings.TrimSpace(lastInput.Content))+len(strings.TrimSpace(respMsg.Content)) >= minLastPairTextLen || len(respMsg.ToolCalls) > 0 {
				meta.LastPairHash = shortSHA256(req.MsgHashes[n-1] + "|" + respHash) // PL
			}
		}
		respText := normalizeText(respMsg.Content)
		if utf8.RuneCountInString(respText) >= minSummaryAnchorLen {
			anchor := truncateRunes(respText, maxSummaryAnchorRunes)
			if utf8.RuneCountInString(anchor) >= 24 {
				meta.RespAnchor = anchor
			}
		}
	}

	return meta
}

// extractLastInputPreview builds a short preview of the most recent input
// message in a request for the Audit Logs list, falling back to the session title.
func extractLastInputPreview(req parsedWorkflowRequest, fallback string) string {
	if n := len(req.Messages); n > 0 {
		last := req.Messages[n-1]
		content := strings.TrimSpace(last.Content)
		if last.Role == "tool" || last.Role == "tool_result" {
			prefix := "[tool]"
			if last.ToolName != "" {
				prefix = "[tool: " + last.ToolName + "]"
			}
			if content != "" {
				return truncateRunes(prefix+" "+content, maxSessionTitleRunes)
			}
			return truncateRunes(prefix, maxSessionTitleRunes)
		}
		if content != "" {
			return truncateRunes(content, maxSessionTitleRunes)
		}
		if len(last.ToolCalls) > 0 && last.ToolCalls[0].Name != "" {
			return truncateRunes("[tool_call] "+last.ToolCalls[0].Name, maxSessionTitleRunes)
		}
	}
	if fallback != "" {
		return fallback
	}
	return "-"
}

// matchSessionTx executes the four-tier SQLite index matching rules inside tx.
// Returns (sessionID, compacted, err).
func matchSessionTx(tx *sql.Tx, meta sessionTurnMeta) (string, bool, error) {
	// Tier 0a: OpenAI Responses API previous_response_id chain.
	if meta.PreviousResponseID != "" {
		var sid string
		err := tx.QueryRow(`
			SELECT session_id FROM session_turns
			WHERE response_id = ?
			ORDER BY created_at DESC LIMIT 1
		`, meta.PreviousResponseID).Scan(&sid)
		if err == nil && sid != "" {
			return sid, false, nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", false, fmt.Errorf("match tier 0a response_id: %w", err)
		}
	}

	// Tier 0b: True explicit protocol session identifier (conversation / Anthropic session_).
	if meta.ExplicitID != "" {
		var sid string
		err := tx.QueryRow(`
			SELECT session_id FROM session_turns
			WHERE explicit_id = ?
			ORDER BY created_at DESC LIMIT 1
		`, meta.ExplicitID).Scan(&sid)
		if err == nil && sid != "" {
			return sid, false, nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", false, fmt.Errorf("match tier 0b explicit_id: %w", err)
		}
	}

	req := meta.Req
	n := len(req.Messages)
	a := req.LastAssistantIdx

	// Tier 1a (Primary): Q_PA = chain(0..a) -> match historical PA (after_reply_hash).
	if a >= 0 && a < len(req.PrefixChain) {
		cands, err := queryTurnCandidates(tx, `
			SELECT session_id, created_at, system_hash, after_reply_hash, has_error, tool_calls
			FROM session_turns
			WHERE after_reply_hash = ?
			ORDER BY created_at DESC LIMIT 5
		`, req.PrefixChain[a])
		if err != nil {
			return "", false, fmt.Errorf("match tier 1a after_reply_hash: %w", err)
		}
		if picked := pickBestCandidate(cands, meta.SystemHash); picked != nil {
			return picked.SessionID, false, nil
		}
	}

	// Tier 1b (SSE / echo drift fallback): a >= 2, Q_PI_before = chain(0..a-1) -> match historical PI.
	if a >= 2 && a-1 < len(req.PrefixChain) {
		cands, err := queryTurnCandidates(tx, `
			SELECT session_id, created_at, system_hash, after_reply_hash, has_error, tool_calls
			FROM session_turns
			WHERE input_hash = ?
			ORDER BY created_at DESC LIMIT 5
		`, req.PrefixChain[a-1])
		if err != nil {
			return "", false, fmt.Errorf("match tier 1b input_hash: %w", err)
		}
		if picked := pickBestCandidate(cands, meta.SystemHash); picked != nil {
			return picked.SessionID, false, nil
		}
	}

	// Tier 1b-err (Turn-1 failure / missing PA recovery): n >= 2, Q_PI_first = chain(0..0) within 10 min.
	// Strictly requires the prior turn to have errored or lacked an after_reply_hash so healthy
	// completed Turn-1 sessions with a valid PA are never falsely merged.
	if n >= 2 && len(req.PrefixChain) > 0 {
		minTS := meta.CreatedAt - sessionErrRecoveryGapMS
		cands, err := queryTurnCandidates(tx, `
			SELECT session_id, created_at, system_hash, after_reply_hash, has_error, tool_calls
			FROM session_turns
			WHERE input_hash = ? AND created_at >= ?
			ORDER BY created_at DESC LIMIT 5
		`, req.PrefixChain[0], minTS)
		if err != nil {
			return "", false, fmt.Errorf("match tier 1b-err input_hash: %w", err)
		}
		for i := range cands {
			c := &cands[i]
			if meta.CreatedAt-c.CreatedAt < 0 {
				continue
			}
			if c.HasError || c.AfterReplyHash == "" {
				return c.SessionID, false, nil
			}
		}
	}

	// Tier 1c (Exact retry / regenerate): Q_PI_full = chain(0..n-1) -> match historical PI.
	if n >= 1 && meta.InputHash != "" {
		cands, err := queryTurnCandidates(tx, `
			SELECT session_id, created_at, system_hash, after_reply_hash, has_error, tool_calls
			FROM session_turns
			WHERE input_hash = ?
			ORDER BY created_at DESC LIMIT 1
		`, meta.InputHash)
		if err != nil {
			return "", false, fmt.Errorf("match tier 1c input_hash: %w", err)
		}
		if len(cands) > 0 {
			c := cands[0]
			if n >= 2 {
				return c.SessionID, false, nil
			}
			gap := meta.CreatedAt - c.CreatedAt
			if gap >= 0 && gap <= sessionSingleTurnRetryGapMS && (c.HasError || (meta.SystemHash != "" && c.SystemHash == meta.SystemHash)) {
				return c.SessionID, false, nil
			}
		}
	}

	// Tier 2 (Sliding-window compaction): a >= 1, Q_PL = hash(h_{a-1} | h_a) -> match historical PL.
	if a >= 1 && a < len(req.MsgHashes) {
		qPL := shortSHA256(req.MsgHashes[a-1] + "|" + req.MsgHashes[a])
		minTS := meta.CreatedAt - sessionCompactMaxGapToolCallMS
		cands, err := queryTurnCandidates(tx, `
			SELECT session_id, created_at, system_hash, after_reply_hash, has_error, tool_calls
			FROM session_turns
			WHERE last_pair_hash = ? AND created_at >= ?
			ORDER BY created_at DESC LIMIT 5
		`, qPL, minTS)
		if err != nil {
			return "", false, fmt.Errorf("match tier 2 last_pair_hash: %w", err)
		}
		hasToolCalls := len(req.Messages[a].ToolCalls) > 0
		for i := range cands {
			c := &cands[i]
			gap := meta.CreatedAt - c.CreatedAt
			if gap < 0 {
				continue
			}
			maxGap := int64(sessionCompactMaxGapDiffSystemMS)
			if hasToolCalls || c.ToolCalls > 0 {
				maxGap = sessionCompactMaxGapToolCallMS
			} else if meta.SystemHash != "" && c.SystemHash == meta.SystemHash {
				maxGap = sessionCompactMaxGapSameSystemMS
			}
			if gap <= maxGap {
				return c.SessionID, true, nil
			}
		}
	}

	// Tier 3 (Summary-replacement compaction): n <= 3 and first user text >= 80 chars.
	if n <= 3 && utf8.RuneCountInString(req.FirstUserText) >= minSummaryUserTextLen {
		minTS := meta.CreatedAt - sessionCompactMaxGapSameSystemMS
		rows, err := tx.Query(`
			SELECT session_id, resp_anchor
			FROM session_turns
			WHERE created_at >= ? AND resp_anchor != ''
			ORDER BY created_at DESC LIMIT 20
		`, minTS)
		if err != nil {
			return "", false, fmt.Errorf("match tier 3 resp_anchor: %w", err)
		}
		defer rows.Close()

		for rows.Next() {
			var sid, anchor string
			if err := rows.Scan(&sid, &anchor); err != nil {
				return "", false, fmt.Errorf("scan tier 3 anchor: %w", err)
			}
			if anchor != "" && strings.Contains(req.FirstUserText, anchor) {
				return sid, true, nil
			}
		}
		if err := rows.Err(); err != nil {
			return "", false, fmt.Errorf("iterate tier 3 anchors: %w", err)
		}
	}

	// Fallback: start a brand-new session with stable ID derived from first request.
	return sessionIDFromRequestID(meta.RequestID), false, nil
}

func queryTurnCandidates(tx *sql.Tx, query string, args ...any) ([]turnCandidate, error) {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var cands []turnCandidate
	for rows.Next() {
		var (
			c      turnCandidate
			hasErr int
		)
		if err := rows.Scan(&c.SessionID, &c.CreatedAt, &c.SystemHash, &c.AfterReplyHash, &hasErr, &c.ToolCalls); err != nil {
			return nil, err
		}
		c.HasError = hasErr != 0
		cands = append(cands, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return cands, nil
}

func pickBestCandidate(cands []turnCandidate, systemHash string) *turnCandidate {
	if len(cands) == 0 {
		return nil
	}
	if systemHash != "" {
		for i := range cands {
			if cands[i].SystemHash == systemHash {
				return &cands[i]
			}
		}
	}
	return &cands[0]
}

func insertSessionTurnTx(tx *sql.Tx, meta sessionTurnMeta) (string, error) {
	sessionID, compacted, err := matchSessionTx(tx, meta)
	if err != nil {
		return "", err
	}
	if err := execSessionTurnInsert(tx, meta, sessionID, compacted); err != nil {
		return "", err
	}
	return sessionID, nil
}

// insertSessionTurnExplicitTx indexes a turn under a caller-supplied session id,
// bypassing hash-based matching (used for externally captured conversations).
func insertSessionTurnExplicitTx(tx *sql.Tx, meta sessionTurnMeta, sessionID string) error {
	return execSessionTurnInsert(tx, meta, sessionID, false)
}

func execSessionTurnInsert(tx *sql.Tx, meta sessionTurnMeta, sessionID string, compacted bool) error {
	_, err := tx.Exec(`
		INSERT OR IGNORE INTO session_turns (
			request_id, session_id, created_at, compacted, title, last_input_preview,
			messages_count, tool_calls, has_error, explicit_id, system_hash,
			input_hash, after_reply_hash, last_pair_hash, response_id, resp_anchor
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		meta.RequestID,
		sessionID,
		meta.CreatedAt,
		boolToInt(compacted),
		meta.Title,
		meta.LastInputPreview,
		meta.MessagesCount,
		meta.ToolCalls,
		boolToInt(meta.HasError),
		meta.ExplicitID,
		meta.SystemHash,
		meta.InputHash,
		meta.AfterReplyHash,
		meta.LastPairHash,
		meta.ResponseID,
		meta.RespAnchor,
	)
	if err != nil {
		return fmt.Errorf("insert session turn: %w", err)
	}
	return nil
}

// selectRequestBodyAnchorIndices returns the indices in records whose request_body
// must be loaded to reconstruct all steps. In a contiguous growing segment where
// step i+1 is not compacted and has strictly more messages than step i, step i+1's
// request_body already contains step i's entire message prefix, so only the segment
// tail needs to be read and JSON-parsed.
func selectRequestBodyAnchorIndices(records []rawSessionRecord) []int {
	if len(records) == 0 {
		return nil
	}
	anchors := make([]int, 0, 4)
	for i := range records {
		isLast := i == len(records)-1
		if isLast {
			anchors = append(anchors, i)
			continue
		}
		cur := records[i]
		next := records[i+1]
		if next.Compacted || next.MessagesCount <= cur.MessagesCount || cur.MessagesCount <= 0 ||
			cur.Path == "/responses" || cur.Path == "/v1/responses" {
			anchors = append(anchors, i)
		}
	}
	return anchors
}

// buildSessionDetail reconstructs the deduplicated workflow timeline.
// loadReqBody is an optional fallback loader called only if a step's persisted
// input_hash does not match the segment tail's prefix chain (guaranteeing 100% accuracy).
func buildSessionDetail(sessionID string, records []rawSessionRecord, loadReqBody func(reqID string) []byte) *SessionDetail {
	summary := SessionSummary{
		ID:         sessionID,
		RequestIDs: make([]string, 0, len(records)),
	}
	providersSet := make(map[string]struct{})
	modelsSet := make(map[string]struct{})

	detail := &SessionDetail{
		Steps: make([]SessionStep, 0, len(records)),
	}

	// Pre-parse each segment anchor's request_body once and map each step i to its anchor.
	parsedAnchors := make(map[int]parsedWorkflowRequest)
	stepAnchor := make([]int, len(records))
	anchorIdx := -1
	for i := len(records) - 1; i >= 0; i-- {
		if len(records[i].RequestBody) > 0 {
			anchorIdx = i
			parsedAnchors[i] = parseWorkflowRequest(records[i].RequestBody)
		}
		stepAnchor[i] = anchorIdx
	}

	// Parse response bodies in parallel across CPU cores for larger sessions.
	type parsedRespResult struct {
		msg    *WorkflowMessage
		errMsg string
	}
	parsedResps := make([]parsedRespResult, len(records))
	if len(records) >= 8 {
		workers := min(runtime.GOMAXPROCS(0), len(records))
		var next atomic.Int64
		var wg sync.WaitGroup
		for range workers {
			wg.Go(func() {
				for {
					idx := int(next.Add(1) - 1)
					if idx >= len(records) {
						return
					}
					m, e, _ := parseWorkflowResponse(records[idx].ResponseBody, records[idx].StatusCode)
					parsedResps[idx] = parsedRespResult{msg: m, errMsg: e}
				}
			})
		}
		wg.Wait()
	} else {
		for i, rec := range records {
			m, e, _ := parseWorkflowResponse(rec.ResponseBody, rec.StatusCode)
			parsedResps[i] = parsedRespResult{msg: m, errMsg: e}
		}
	}

	var (
		prevReqHashes   []string
		prevPrefixHash  string
		prevRespHash    string
		prevReqMsgCount int
	)

	for i, rec := range records {
		var req parsedWorkflowRequest
		if len(rec.RequestBody) > 0 {
			req = parsedAnchors[i]
		} else if aIdx := stepAnchor[i]; aIdx >= 0 {
			anchorReq := parsedAnchors[aIdx]
			hasSys := 0
			if anchorReq.SystemPrompt != "" {
				hasSys = 1
			}
			msgCount := rec.MessagesCount - hasSys
			hashMatches := (msgCount == 0 && rec.InputHash == "") ||
				(msgCount > 0 && msgCount <= len(anchorReq.Messages) && (rec.InputHash == "" || anchorReq.PrefixChain[msgCount-1] == rec.InputHash))
			if hashMatches {
				req = parsedWorkflowRequest{
					SystemPrompt:  anchorReq.SystemPrompt,
					SystemHash:    anchorReq.SystemHash,
					Messages:      anchorReq.Messages[:msgCount],
					MsgHashes:     anchorReq.MsgHashes[:msgCount],
					PrefixChain:   anchorReq.PrefixChain[:msgCount],
					FirstUserText: anchorReq.FirstUserText,
					TotalMsgCount: rec.MessagesCount,
				}
			} else if loadReqBody != nil {
				req = parseWorkflowRequest(loadReqBody(rec.ID))
			}
		} else if loadReqBody != nil {
			req = parseWorkflowRequest(loadReqBody(rec.ID))
		}

		respMsg, respErr := parsedResps[i].msg, parsedResps[i].errMsg
		if detail.SystemPrompt == "" && req.SystemPrompt != "" {
			detail.SystemPrompt = req.SystemPrompt
		}
		if summary.Title == "" {
			t := truncateRunes(strings.TrimSpace(req.FirstUserText), maxSessionTitleRunes)
			if t == "" {
				t = truncateRunes(strings.TrimSpace(req.SystemPrompt), maxSessionTitleRunes)
			}
			if t == "" {
				t = rec.Path
			}
			summary.Title = t
		}
		if i == 0 {
			summary.StartedAt = rec.CreatedAt
		}
		summary.LastActiveAt = rec.CreatedAt
		summary.Turns++
		summary.MessagesCount = max(summary.MessagesCount, req.TotalMsgCount)
		if respMsg != nil {
			summary.ToolCalls += len(respMsg.ToolCalls)
		}
		summary.TotalTokens += rec.TotalTokens
		summary.PromptTokens += rec.PromptTokens
		summary.CompletionTokens += rec.CompletionTokens
		summary.CachedTokens += rec.CachedTokens
		summary.TotalDurationMS += rec.DurationMS
		if rec.StatusCode >= 400 || respErr != "" {
			summary.ErrorCount++
		}
		if rec.Provider != "" {
			providersSet[rec.Provider] = struct{}{}
		}
		if rec.Model != "" {
			modelsSet[rec.Model] = struct{}{}
		}
		summary.RequestIDs = append(summary.RequestIDs, rec.ID)

		isCompacted := rec.Compacted
		if isCompacted {
			summary.CompactedCount++
		}
		var newMsgs []WorkflowMessage
		isPrefixContinuation := i > 0 && prevReqMsgCount > 0 &&
			len(req.PrefixChain) >= prevReqMsgCount &&
			req.PrefixChain[prevReqMsgCount-1] == prevPrefixHash

		if i == 0 {
			newMsgs = req.Messages
		} else if !isCompacted && isPrefixContinuation {
			start := prevReqMsgCount
			// Skip the echoed assistant response already rendered in the previous step.
			if start < len(req.Messages) && prevRespHash != "" && req.MsgHashes[start] == prevRespHash {
				start++
			} else if start < len(req.Messages) && prevRespHash != "" && req.Messages[start].Role == "assistant" {
				if detail.Steps[i-1].ResponseMessage != nil && similarAssistantMessage(req.Messages[start], *detail.Steps[i-1].ResponseMessage) {
					start++
				}
			}
			if start < len(req.Messages) {
				newMsgs = req.Messages[start:]
			}
		} else {
			prevSet := make(map[string]struct{}, len(prevReqHashes)+1)
			for _, h := range prevReqHashes {
				prevSet[h] = struct{}{}
			}
			if prevRespHash != "" {
				prevSet[prevRespHash] = struct{}{}
			}
			for idx, m := range req.Messages {
				if _, seen := prevSet[req.MsgHashes[idx]]; !seen {
					newMsgs = append(newMsgs, m)
				}
			}
		}

		step := SessionStep{
			Index:            i + 1,
			RequestID:        rec.ID,
			CreatedAt:        rec.CreatedAt,
			Provider:         rec.Provider,
			Model:            rec.Model,
			Path:             rec.Path,
			StatusCode:       rec.StatusCode,
			DurationMS:       rec.DurationMS,
			FromCache:        rec.FromCache,
			Compacted:        isCompacted,
			MessagesCount:    req.TotalMsgCount,
			TotalTokens:      rec.TotalTokens,
			PromptTokens:     rec.PromptTokens,
			CompletionTokens: rec.CompletionTokens,
			CachedTokens:     rec.CachedTokens,
			NewMessages:      newMsgs,
			ResponseMessage:  respMsg,
			ErrorMessage:     respErr,
		}
		detail.Steps = append(detail.Steps, step)

		prevReqHashes = req.MsgHashes
		prevReqMsgCount = len(req.Messages)
		if len(req.PrefixChain) > 0 {
			prevPrefixHash = req.PrefixChain[len(req.PrefixChain)-1]
		} else {
			prevPrefixHash = ""
		}
		if respMsg != nil {
			prevRespHash = hashWorkflowMessage(*respMsg)
		} else {
			prevRespHash = ""
		}
	}

	summary.Providers = slices.Sorted(maps.Keys(providersSet))
	summary.Models = slices.Sorted(maps.Keys(modelsSet))
	detail.SessionSummary = summary
	return detail
}

func sessionIDFromRequestID(reqID string) string {
	trimmed := strings.TrimPrefix(reqID, "req-")
	if len(trimmed) > 12 {
		trimmed = trimmed[:12]
	}
	return "sess-" + trimmed
}

func parseWorkflowRequest(raw []byte) parsedWorkflowRequest {
	out := parsedWorkflowRequest{
		LastAssistantIdx: -1,
	}
	if len(raw) == 0 {
		return out
	}

	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return out
	}

	// OpenAI Responses API previous_response_id.
	if v, ok := obj["previous_response_id"].(string); ok && strings.TrimSpace(v) != "" {
		out.PreviousResponseID = strings.TrimSpace(v)
	}

	// True explicit session identifiers only (prompt_cache_key is intentionally excluded).
	if v, ok := obj["conversation"].(string); ok && strings.TrimSpace(v) != "" {
		out.ExplicitSessionID = "conv:" + strings.TrimSpace(v)
	} else if meta, ok := obj["metadata"].(map[string]any); ok {
		if uid, ok := meta["user_id"].(string); ok && strings.Contains(uid, "session_") {
			out.ExplicitSessionID = "meta:" + strings.TrimSpace(uid)
		}
	}

	var systemParts []string
	if sysVal, exists := obj["system"]; exists && sysVal != nil {
		if txt := normalizeText(extractAnyText(sysVal)); txt != "" {
			systemParts = append(systemParts, txt)
		}
	}
	if instr, ok := obj["instructions"].(string); ok {
		if txt := normalizeText(instr); txt != "" {
			systemParts = append(systemParts, txt)
		}
	}

	if rawMsgs, ok := obj["messages"].([]any); ok {
		for _, item := range rawMsgs {
			mMap, ok := item.(map[string]any)
			if !ok {
				continue
			}
			role, _ := mMap["role"].(string)
			if role == "system" || role == "developer" {
				if txt := normalizeText(extractAnyText(mMap["content"])); txt != "" {
					systemParts = append(systemParts, txt)
				}
				continue
			}
			out.Messages = append(out.Messages, parseMessageMap(mMap)...)
		}
	} else if rawInput, exists := obj["input"]; exists && rawInput != nil {
		switch typed := rawInput.(type) {
		case string:
			if strings.TrimSpace(typed) != "" {
				out.Messages = append(out.Messages, WorkflowMessage{Role: "user", Content: typed})
			}
		case []any:
			for _, item := range typed {
				switch elem := item.(type) {
				case string:
					out.Messages = append(out.Messages, WorkflowMessage{Role: "user", Content: elem})
				case map[string]any:
					elemType, _ := elem["type"].(string)
					if elemType == "function_call_output" {
						out.Messages = append(out.Messages, WorkflowMessage{
							Role:       "tool",
							Content:    extractAnyText(elem["output"]),
							ToolCallID: stringField(elem, "call_id"),
						})
						continue
					}
					if elemType == "function_call" {
						out.Messages = append(out.Messages, WorkflowMessage{
							Role: "assistant",
							ToolCalls: []WorkflowToolCall{{
								ID:        stringField(elem, "call_id"),
								Name:      stringField(elem, "name"),
								Arguments: stringField(elem, "arguments"),
							}},
						})
						continue
					}
					role, _ := elem["role"].(string)
					if role == "system" || role == "developer" {
						if txt := normalizeText(extractAnyText(elem["content"])); txt != "" {
							systemParts = append(systemParts, txt)
						}
						continue
					}
					if role == "" {
						role = "user"
					}
					out.Messages = append(out.Messages, parseMessageMap(elem)...)
				}
			}
		}
	}

	if len(systemParts) > 0 {
		out.SystemPrompt = strings.Join(systemParts, "\n\n")
		out.SystemHash = shortSHA256(out.SystemPrompt)
		out.TotalMsgCount = len(out.Messages) + 1
	} else {
		out.TotalMsgCount = len(out.Messages)
	}

	out.MsgHashes = make([]string, len(out.Messages))
	out.PrefixChain = make([]string, len(out.Messages))
	cur := ""
	for i, m := range out.Messages {
		h := hashWorkflowMessage(m)
		out.MsgHashes[i] = h
		cur = shortSHA256(cur + "|" + h)
		out.PrefixChain[i] = cur

		if out.FirstUserText == "" && m.Role == "user" {
			if txt := normalizeText(m.Content); txt != "" {
				out.FirstUserText = txt
			}
		}
		if m.Role == "assistant" {
			out.LastAssistantIdx = i
		}
	}

	return out
}

func parseMessageMap(m map[string]any) []WorkflowMessage {
	role, _ := m["role"].(string)
	if role == "" {
		role = "user"
	}

	// Anthropic or OpenAI multimodal content block array.
	if blocks, ok := m["content"].([]any); ok {
		var (
			textParts      []string
			reasoningParts []string
			toolCalls      []WorkflowToolCall
			toolResults    []WorkflowMessage
		)
		for _, b := range blocks {
			bm, ok := b.(map[string]any)
			if !ok {
				continue
			}
			bType, _ := bm["type"].(string)
			switch bType {
			case "text", "input_text", "output_text":
				if t, ok := bm["text"].(string); ok && t != "" {
					textParts = append(textParts, t)
				}
			case "thinking":
				if t, ok := bm["thinking"].(string); ok && t != "" {
					reasoningParts = append(reasoningParts, t)
				}
			case "tool_use":
				name, _ := bm["name"].(string)
				id, _ := bm["id"].(string)
				args := ""
				if inputVal, exists := bm["input"]; exists && inputVal != nil {
					if rawArgs, err := json.Marshal(inputVal); err == nil {
						args = string(rawArgs)
					}
				}
				toolCalls = append(toolCalls, WorkflowToolCall{ID: id, Name: name, Arguments: args})
			case "tool_result":
				id, _ := bm["tool_use_id"].(string)
				toolResults = append(toolResults, WorkflowMessage{
					Role:       "tool",
					Content:    extractAnyText(bm["content"]),
					ToolCallID: id,
				})
			default:
				if t, ok := bm["text"].(string); ok && t != "" {
					textParts = append(textParts, t)
				}
			}
		}

		var res []WorkflowMessage
		if len(textParts) > 0 || len(reasoningParts) > 0 || len(toolCalls) > 0 {
			res = append(res, WorkflowMessage{
				Role:      role,
				Content:   strings.Join(textParts, "\n"),
				Reasoning: strings.Join(reasoningParts, "\n"),
				ToolCalls: toolCalls,
			})
		}
		res = append(res, toolResults...)
		if len(res) > 0 {
			return res
		}
	}

	msg := WorkflowMessage{
		Role:    role,
		Content: extractAnyText(m["content"]),
	}
	if rc, ok := m["reasoning_content"].(string); ok && rc != "" {
		msg.Reasoning = rc
	}
	if tcID, ok := m["tool_call_id"].(string); ok && tcID != "" {
		msg.ToolCallID = tcID
	}
	if name, ok := m["name"].(string); ok && name != "" {
		msg.ToolName = name
	}
	if rawTCs, ok := m["tool_calls"].([]any); ok {
		for _, item := range rawTCs {
			tcMap, ok := item.(map[string]any)
			if !ok {
				continue
			}
			id, _ := tcMap["id"].(string)
			fn, _ := tcMap["function"].(map[string]any)
			name, _ := fn["name"].(string)
			args, _ := fn["arguments"].(string)
			msg.ToolCalls = append(msg.ToolCalls, WorkflowToolCall{ID: id, Name: name, Arguments: args})
		}
	}

	return []WorkflowMessage{msg}
}

// parseWorkflowResponse parses OpenAI Chat Completions, OpenAI Responses, and Anthropic Messages
// (both JSON and SSE) and returns (assistantMsg, errorMessage, responsesAPIID).
func parseWorkflowResponse(raw []byte, statusCode int) (*WorkflowMessage, string, string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, "", ""
	}

	if bytes.HasPrefix(trimmed, []byte("data:")) || bytes.HasPrefix(trimmed, []byte("event:")) {
		msg, errMsg, respID := parseSSEResponse(trimmed)
		if errMsg == "" && statusCode >= 400 {
			errMsg = truncateRunes(string(trimmed), 300)
		}
		return msg, errMsg, respID
	}

	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		if statusCode >= 400 {
			return nil, truncateRunes(string(trimmed), 300), ""
		}
		return &WorkflowMessage{Role: "assistant", Content: string(trimmed)}, "", ""
	}

	if errObj, ok := obj["error"].(map[string]any); ok {
		if msg, ok := errObj["message"].(string); ok && msg != "" {
			return nil, msg, ""
		}
	}
	if statusCode >= 400 {
		return nil, truncateRunes(string(trimmed), 300), ""
	}

	// OpenAI Chat Completions format.
	if choices, ok := obj["choices"].([]any); ok && len(choices) > 0 {
		if c0, ok := choices[0].(map[string]any); ok {
			if msgMap, ok := c0["message"].(map[string]any); ok {
				parsed := parseMessageMap(msgMap)
				if len(parsed) > 0 {
					return &parsed[0], "", ""
				}
			}
			if txt, ok := c0["text"].(string); ok {
				return &WorkflowMessage{Role: "assistant", Content: txt}, "", ""
			}
		}
	}

	// OpenAI Responses API format (object == "response" or top-level output array).
	if output, ok := obj["output"].([]any); ok {
		respID := stringField(obj, "id")
		var (
			textParts []string
			toolCalls []WorkflowToolCall
		)
		for _, item := range output {
			im, ok := item.(map[string]any)
			if !ok {
				continue
			}
			switch stringField(im, "type") {
			case "message":
				if txt := extractAnyText(im["content"]); txt != "" {
					textParts = append(textParts, txt)
				}
			case "function_call":
				toolCalls = append(toolCalls, WorkflowToolCall{
					ID:        stringField(im, "call_id"),
					Name:      stringField(im, "name"),
					Arguments: stringField(im, "arguments"),
				})
			}
		}
		if len(textParts) > 0 || len(toolCalls) > 0 || respID != "" {
			return &WorkflowMessage{
				Role:      "assistant",
				Content:   strings.Join(textParts, "\n"),
				ToolCalls: toolCalls,
			}, "", respID
		}
	}

	// Anthropic Messages format.
	if _, ok := obj["content"].([]any); ok {
		parsed := parseMessageMap(map[string]any{
			"role":    cmp.Or(stringField(obj, "role"), "assistant"),
			"content": obj["content"],
		})
		if len(parsed) > 0 {
			return &parsed[0], "", ""
		}
	}

	return nil, "", ""
}

type sseEvent struct {
	Type        string `json:"type"`
	Index       *int   `json:"index"`
	OutputIndex *int   `json:"output_index"`
	Error       *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			ToolCalls        []struct {
				Index    *int   `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
	} `json:"choices"`
	Response *struct {
		ID string `json:"id"`
	} `json:"response"`
	Item *struct {
		Type   string `json:"type"`
		CallID string `json:"call_id"`
		Name   string `json:"name"`
	} `json:"item"`
	ContentBlock *struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"content_block"`
	Delta json.RawMessage `json:"delta"`
}

type sseAnthropicDelta struct {
	Type        string `json:"type"`
	Text        string `json:"text"`
	Thinking    string `json:"thinking"`
	PartialJSON string `json:"partial_json"`
}

var (
	sseKeyDelta        = []byte(`"delta"`)
	sseKeyContentBlock = []byte(`"content_block"`)
	sseKeyResponseDot  = []byte(`"response.`)
	sseKeyError        = []byte(`"error"`)
)

func parseSSEResponse(raw []byte) (*WorkflowMessage, string, string) {
	var (
		contentBuf   strings.Builder
		reasoningBuf strings.Builder
		toolCalls    = make(map[int]*WorkflowToolCall)
		nextIdx      int
		errMsg       string
		respID       string
	)

	for line := range bytes.SplitSeq(raw, []byte("\n")) {
		trimmed := bytes.TrimSpace(line)
		if !bytes.HasPrefix(trimmed, sseDataPrefix) {
			continue
		}
		payload := bytes.TrimSpace(trimmed[len(sseDataPrefix):])
		if len(payload) == 0 || bytes.Equal(payload, sseDonePayload) {
			continue
		}
		// Fast pre-filter: skip control/ping/stop/usage-only SSE lines before JSON unmarshaling.
		if !bytes.Contains(payload, sseKeyDelta) &&
			!bytes.Contains(payload, sseKeyContentBlock) &&
			!bytes.Contains(payload, sseKeyResponseDot) &&
			!bytes.Contains(payload, sseKeyError) {
			continue
		}

		var ev sseEvent
		if err := json.Unmarshal(payload, &ev); err != nil {
			continue
		}

		// Mid-stream SSE error event (Anthropic `event: error` or OpenAI error chunk).
		if ev.Error != nil {
			if ev.Error.Message != "" {
				errMsg = ev.Error.Message
			} else if ev.Error.Type != "" {
				errMsg = ev.Error.Type
			}
			continue
		}

		// OpenAI Chat Completions SSE chunk.
		if len(ev.Choices) > 0 {
			delta := &ev.Choices[0].Delta
			if delta.Content != "" {
				contentBuf.WriteString(delta.Content)
			}
			if delta.ReasoningContent != "" {
				reasoningBuf.WriteString(delta.ReasoningContent)
			}
			for _, tcEv := range delta.ToolCalls {
				idx := nextIdx
				if tcEv.Index != nil {
					idx = *tcEv.Index
				}
				tc, exists := toolCalls[idx]
				if !exists {
					tc = &WorkflowToolCall{}
					toolCalls[idx] = tc
					nextIdx = max(nextIdx, idx+1)
				}
				if tcEv.ID != "" {
					tc.ID = tcEv.ID
				}
				if tcEv.Function.Name != "" {
					tc.Name += tcEv.Function.Name
				}
				if tcEv.Function.Arguments != "" {
					tc.Arguments += tcEv.Function.Arguments
				}
			}
			continue
		}

		// Anthropic & OpenAI Responses SSE events.
		switch ev.Type {
		case "response.created", "response.completed":
			if ev.Response != nil && ev.Response.ID != "" {
				respID = ev.Response.ID
			}
		case "response.output_text.delta":
			var s string
			if err := json.Unmarshal(ev.Delta, &s); err == nil {
				contentBuf.WriteString(s)
			}
		case "response.output_item.added":
			idx := nextIdx
			if ev.OutputIndex != nil {
				idx = *ev.OutputIndex
			}
			if ev.Item != nil && ev.Item.Type == "function_call" {
				toolCalls[idx] = &WorkflowToolCall{
					ID:   ev.Item.CallID,
					Name: ev.Item.Name,
				}
				nextIdx = max(nextIdx, idx+1)
			}
		case "response.function_call_arguments.delta":
			idx := 0
			if ev.OutputIndex != nil {
				idx = *ev.OutputIndex
			}
			if tc, ok := toolCalls[idx]; ok {
				var s string
				if err := json.Unmarshal(ev.Delta, &s); err == nil {
					tc.Arguments += s
				}
			}
		case "content_block_start":
			idx := 0
			if ev.Index != nil {
				idx = *ev.Index
			}
			if ev.ContentBlock != nil {
				switch ev.ContentBlock.Type {
				case "text":
					if contentBuf.Len() > 0 {
						contentBuf.WriteByte('\n')
					}
				case "tool_use":
					toolCalls[idx] = &WorkflowToolCall{
						ID:   ev.ContentBlock.ID,
						Name: ev.ContentBlock.Name,
					}
				}
			}
		case "content_block_delta":
			idx := 0
			if ev.Index != nil {
				idx = *ev.Index
			}
			if len(ev.Delta) > 0 {
				var d sseAnthropicDelta
				if err := json.Unmarshal(ev.Delta, &d); err == nil {
					switch d.Type {
					case "text_delta":
						contentBuf.WriteString(d.Text)
					case "thinking_delta":
						reasoningBuf.WriteString(d.Thinking)
					case "input_json_delta":
						if tc, ok := toolCalls[idx]; ok {
							tc.Arguments += d.PartialJSON
						}
					}
				}
			}
		}
	}

	var finalToolCalls []WorkflowToolCall
	for _, idx := range slices.Sorted(maps.Keys(toolCalls)) {
		if tc := toolCalls[idx]; tc != nil {
			finalToolCalls = append(finalToolCalls, *tc)
		}
	}

	if contentBuf.Len() == 0 && reasoningBuf.Len() == 0 && len(finalToolCalls) == 0 {
		return nil, errMsg, respID
	}

	return &WorkflowMessage{
		Role:      "assistant",
		Content:   contentBuf.String(),
		Reasoning: reasoningBuf.String(),
		ToolCalls: finalToolCalls,
	}, errMsg, respID
}

func extractAnyText(v any) string {
	switch typed := v.(type) {
	case string:
		return typed
	case []any:
		var parts []string
		for _, item := range typed {
			switch elem := item.(type) {
			case string:
				if elem != "" {
					parts = append(parts, elem)
				}
			case map[string]any:
				if t, ok := elem["text"].(string); ok && t != "" {
					parts = append(parts, t)
				} else if c, ok := elem["content"].(string); ok && c != "" {
					parts = append(parts, c)
				}
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

func normalizeText(s string) string {
	if strings.Contains(s, "\r\n") {
		s = strings.ReplaceAll(s, "\r\n", "\n")
	}
	return strings.TrimSpace(s)
}

func normalizeToolArgs(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}"
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return trimmed
	}
	canonical, err := json.Marshal(parsed)
	if err != nil {
		return trimmed
	}
	return string(canonical)
}

// hashWorkflowMessage computes a stable 64-bit hash of a message, intentionally
// excluding Reasoning/thinking so client-side stripping does not break chains.
func hashWorkflowMessage(m WorkflowMessage) string {
	var b strings.Builder
	b.WriteString(m.Role)
	b.WriteByte('|')
	b.WriteString(normalizeText(m.Content))
	if m.ToolCallID != "" {
		b.WriteByte('|')
		b.WriteString(m.ToolCallID)
	}
	for _, tc := range m.ToolCalls {
		b.WriteByte('|')
		b.WriteString(tc.ID)
		b.WriteByte(':')
		b.WriteString(tc.Name)
		b.WriteByte(':')
		b.WriteString(normalizeToolArgs(tc.Arguments))
	}
	return shortSHA256(b.String())
}

func similarAssistantMessage(a, b WorkflowMessage) bool {
	if a.Role != "assistant" || b.Role != "assistant" {
		return false
	}
	if len(a.ToolCalls) != len(b.ToolCalls) {
		return false
	}
	for i := range a.ToolCalls {
		if a.ToolCalls[i].Name != b.ToolCalls[i].Name {
			return false
		}
		if a.ToolCalls[i].ID != "" && b.ToolCalls[i].ID != "" && a.ToolCalls[i].ID != b.ToolCalls[i].ID {
			return false
		}
	}
	return normalizeText(a.Content) == normalizeText(b.Content)
}

func shortSHA256(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	i := 0
	for idx := range s {
		if i == maxRunes {
			return s[:idx]
		}
		i++
	}
	return s
}

func stringField(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

package menshen

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	sessionCompactMaxGapSameSystemMS = 6 * 60 * 60 * 1000 // 6 hours when system prompt matches
	sessionCompactMaxGapDiffSystemMS = 30 * 60 * 1000     // 30 minutes when system prompt differs
	sessionSingleTurnRepeatGapMS     = 5 * 60 * 1000      // 5 minutes for identical 1-turn prompts (e.g. "hi")
	minAnchorTextLen                 = 24
	minSummaryOverlapLen             = 40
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
	PromptTokens     int64
	CompletionTokens int64
	TotalTokens      int64
	CachedTokens     int64
	RequestBody      []byte
	ResponseBody     []byte
}

type parsedWorkflowRequest struct {
	ExplicitSessionID string
	SystemPrompt      string
	SystemHash        string
	Messages          []WorkflowMessage
	MsgHashes         []string
	FirstUserText     string
	FirstUserHash     string
	TailHashes        []string
	TotalMsgCount     int // includes system prompt if present
}

type sessionAcc struct {
	id               string
	title            string
	explicitID       string
	firstUserHash    string
	systemHash       string
	lastMsgCount     int
	lastTailHashes   []string
	lastRespHash     string
	lastRespText     string
	lastActiveAt     int64
	startedAt        int64
	turns            int
	maxMessagesCount int
	toolCalls        int
	totalTokens      int64
	promptTokens     int64
	completionTokens int64
	cachedTokens     int64
	totalDurationMS  int64
	errorCount       int
	compactedCount   int
	providers        map[string]struct{}
	models           map[string]struct{}
	requestIDs       []string
	compactedSteps   map[string]bool
}

func buildSessions(records []rawSessionRecord) ([]SessionSummary, map[string]map[string]bool) {
	sessions := make([]*sessionAcc, 0)
	compactedBySession := make(map[string]map[string]bool)

	for _, rec := range records {
		req := parseWorkflowRequest(rec.RequestBody)
		respMsg, respErr := parseWorkflowResponse(rec.ResponseBody, rec.StatusCode)

		matched, compacted := matchSession(sessions, rec, req)
		if matched == nil {
			title := truncateRunes(strings.TrimSpace(req.FirstUserText), 140)
			if title == "" {
				title = truncateRunes(strings.TrimSpace(req.SystemPrompt), 140)
			}
			if title == "" {
				title = rec.Path
			}
			matched = &sessionAcc{
				id:             sessionIDFromRequestID(rec.ID),
				title:          title,
				explicitID:     req.ExplicitSessionID,
				firstUserHash:  req.FirstUserHash,
				systemHash:     req.SystemHash,
				startedAt:      rec.CreatedAt,
				providers:      make(map[string]struct{}),
				models:         make(map[string]struct{}),
				compactedSteps: make(map[string]bool),
			}
			sessions = append(sessions, matched)
		}

		if compacted {
			matched.compactedCount++
			matched.compactedSteps[rec.ID] = true
			if req.FirstUserHash != "" {
				matched.firstUserHash = req.FirstUserHash
			}
		}

		matched.turns++
		matched.lastActiveAt = rec.CreatedAt
		matched.lastMsgCount = len(req.Messages)
		matched.maxMessagesCount = max(matched.maxMessagesCount, req.TotalMsgCount)
		if req.SystemHash != "" {
			matched.systemHash = req.SystemHash
		}
		if len(req.TailHashes) > 0 {
			matched.lastTailHashes = req.TailHashes
		}
		if respMsg != nil {
			matched.toolCalls += len(respMsg.ToolCalls)
			respText := strings.TrimSpace(respMsg.Content)
			if len(respText) >= minAnchorTextLen || len(respMsg.ToolCalls) > 0 {
				matched.lastRespHash = hashWorkflowMessage(*respMsg)
			} else {
				matched.lastRespHash = ""
			}
			if len(respText) >= minSummaryOverlapLen {
				matched.lastRespText = respText
			} else {
				matched.lastRespText = ""
			}
		} else {
			matched.lastRespHash = ""
			matched.lastRespText = ""
		}

		matched.totalTokens += rec.TotalTokens
		matched.promptTokens += rec.PromptTokens
		matched.completionTokens += rec.CompletionTokens
		matched.cachedTokens += rec.CachedTokens
		matched.totalDurationMS += rec.DurationMS
		if rec.StatusCode >= 400 || respErr != "" {
			matched.errorCount++
		}
		if rec.Provider != "" {
			matched.providers[rec.Provider] = struct{}{}
		}
		if rec.Model != "" {
			matched.models[rec.Model] = struct{}{}
		}
		matched.requestIDs = append(matched.requestIDs, rec.ID)
	}

	summaries := make([]SessionSummary, 0, len(sessions))
	for _, s := range sessions {
		compactedBySession[s.id] = s.compactedSteps
		summaries = append(summaries, SessionSummary{
			ID:               s.id,
			Title:            s.title,
			Turns:            s.turns,
			MessagesCount:    s.maxMessagesCount,
			ToolCalls:        s.toolCalls,
			TotalTokens:      s.totalTokens,
			PromptTokens:     s.promptTokens,
			CompletionTokens: s.completionTokens,
			CachedTokens:     s.cachedTokens,
			TotalDurationMS:  s.totalDurationMS,
			StartedAt:        s.startedAt,
			LastActiveAt:     s.lastActiveAt,
			Providers:        slices.Sorted(maps.Keys(s.providers)),
			Models:           slices.Sorted(maps.Keys(s.models)),
			ErrorCount:       s.errorCount,
			CompactedCount:   s.compactedCount,
			RequestIDs:       s.requestIDs,
		})
	}

	// Order by most recently active first.
	slices.SortFunc(summaries, func(a, b SessionSummary) int {
		if c := cmp.Compare(b.LastActiveAt, a.LastActiveAt); c != 0 {
			return c
		}
		return cmp.Compare(b.StartedAt, a.StartedAt)
	})

	return summaries, compactedBySession
}

func matchSession(sessions []*sessionAcc, rec rawSessionRecord, req parsedWorkflowRequest) (*sessionAcc, bool) {
	// Rule 0: Explicit session identifier (if provided by client protocol metadata).
	if req.ExplicitSessionID != "" {
		for i := len(sessions) - 1; i >= 0; i-- {
			if sessions[i].explicitID == req.ExplicitSessionID {
				return sessions[i], false
			}
		}
	}

	// Rule 1: Same first user message fingerprint.
	if req.FirstUserHash != "" {
		for i := len(sessions) - 1; i >= 0; i-- {
			s := sessions[i]
			if s.firstUserHash != req.FirstUserHash {
				continue
			}

			msgCount := len(req.Messages)
			if msgCount >= s.lastMsgCount {
				// Avoid merging unrelated repeated 1-turn prompts like "hi" across time.
				if msgCount <= 1 && s.lastMsgCount <= 1 && rec.CreatedAt-s.lastActiveAt > sessionSingleTurnRepeatGapMS {
					break
				}
				return s, false
			}

			// Message count dropped: check tail overlap (sliding-window compaction) before starting a new session.
			if hasAnyOverlap(req.MsgHashes, s.lastTailHashes) || (s.lastRespHash != "" && slices.Contains(req.MsgHashes, s.lastRespHash)) {
				return s, true
			}
			// Same first user prompt but count dropped with no overlap => fresh session.
			break
		}
	}

	// Rule 2: Compact continuation where even the first user message changed
	// (e.g. summary replacement or sliding-window truncation).
	for i := len(sessions) - 1; i >= 0; i-- {
		s := sessions[i]
		gap := rec.CreatedAt - s.lastActiveAt
		sameSystem := req.SystemHash != "" && req.SystemHash == s.systemHash
		maxGap := int64(sessionCompactMaxGapDiffSystemMS)
		if sameSystem {
			maxGap = sessionCompactMaxGapSameSystemMS
		}
		if gap < 0 || gap > maxGap {
			continue
		}

		// 2a. Tail message overlap or previous assistant response carried forward as anchor.
		if hasAnyOverlap(req.MsgHashes, s.lastTailHashes) || (s.lastRespHash != "" && slices.Contains(req.MsgHashes, s.lastRespHash)) {
			return s, true
		}

		// 2b. Summary-replacement compact: previous turn's response text is embedded in current first user message.
		if s.lastRespText != "" && req.FirstUserText != "" && containsSummaryAnchor(req.FirstUserText, s.lastRespText) {
			return s, true
		}
	}

	return nil, false
}

func buildSessionDetail(records []rawSessionRecord, summary SessionSummary, compactedSteps map[string]bool) *SessionDetail {
	detail := &SessionDetail{
		SessionSummary: summary,
		Steps:          make([]SessionStep, 0, len(records)),
	}

	var (
		prevReqHashes   []string
		prevRespHash    string
		prevReqMsgCount int
	)

	for i, rec := range records {
		req := parseWorkflowRequest(rec.RequestBody)
		respMsg, respErr := parseWorkflowResponse(rec.ResponseBody, rec.StatusCode)
		if detail.SystemPrompt == "" && req.SystemPrompt != "" {
			detail.SystemPrompt = req.SystemPrompt
		}

		isCompacted := compactedSteps[rec.ID]
		var newMsgs []WorkflowMessage
		if i == 0 {
			newMsgs = req.Messages
		} else if isCompacted || len(req.Messages) < prevReqMsgCount {
			isCompacted = true
			// Keep only messages not already seen at the end of the previous request or previous response.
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
		} else {
			start := prevReqMsgCount
			// If the first new message is just the assistant response we already rendered in the previous step, skip it.
			if start < len(req.Messages) && prevRespHash != "" && req.MsgHashes[start] == prevRespHash {
				start++
			} else if start < len(req.Messages) && prevRespHash != "" && req.Messages[start].Role == "assistant" {
				// Fallback when SSE stream slightly differs in whitespace/serialization from echoed assistant message.
				if i > 0 && detail.Steps[i-1].ResponseMessage != nil && similarAssistantMessage(req.Messages[start], *detail.Steps[i-1].ResponseMessage) {
					start++
				}
			}
			if start < len(req.Messages) {
				newMsgs = req.Messages[start:]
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
		if respMsg != nil {
			prevRespHash = hashWorkflowMessage(*respMsg)
		} else {
			prevRespHash = ""
		}
	}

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
	var out parsedWorkflowRequest
	if len(raw) == 0 {
		return out
	}

	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return out
	}

	// Explicit session metadata if present.
	if v, ok := obj["prompt_cache_key"].(string); ok && strings.TrimSpace(v) != "" {
		out.ExplicitSessionID = "pck:" + strings.TrimSpace(v)
	} else if v, ok := obj["conversation"].(string); ok && strings.TrimSpace(v) != "" {
		out.ExplicitSessionID = "conv:" + strings.TrimSpace(v)
	} else if meta, ok := obj["metadata"].(map[string]any); ok {
		if uid, ok := meta["user_id"].(string); ok && strings.Contains(uid, "session_") {
			out.ExplicitSessionID = "meta:" + strings.TrimSpace(uid)
		}
	}

	var systemParts []string
	if sysVal, exists := obj["system"]; exists && sysVal != nil {
		if txt := strings.TrimSpace(extractAnyText(sysVal)); txt != "" {
			systemParts = append(systemParts, txt)
		}
	}
	if instr, ok := obj["instructions"].(string); ok && strings.TrimSpace(instr) != "" {
		systemParts = append(systemParts, strings.TrimSpace(instr))
	}

	if rawMsgs, ok := obj["messages"].([]any); ok {
		for _, item := range rawMsgs {
			mMap, ok := item.(map[string]any)
			if !ok {
				continue
			}
			role, _ := mMap["role"].(string)
			if role == "system" || role == "developer" {
				if txt := strings.TrimSpace(extractAnyText(mMap["content"])); txt != "" {
					systemParts = append(systemParts, txt)
				}
				continue
			}
			parsed := parseMessageMap(mMap)
			out.Messages = append(out.Messages, parsed...)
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
					role, _ := elem["role"].(string)
					if role == "system" || role == "developer" {
						if txt := strings.TrimSpace(extractAnyText(elem["content"])); txt != "" {
							systemParts = append(systemParts, txt)
						}
						continue
					}
					if role == "" {
						role = "user"
					}
					out.Messages = append(out.Messages, WorkflowMessage{
						Role:    role,
						Content: extractAnyText(elem["content"]),
					})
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
	for i, m := range out.Messages {
		out.MsgHashes[i] = hashWorkflowMessage(m)
		if out.FirstUserHash == "" && m.Role == "user" {
			txt := strings.TrimSpace(m.Content)
			if txt != "" {
				out.FirstUserText = txt
				out.FirstUserHash = shortSHA256(txt)
			}
		}
	}

	// Collect tail anchor hashes (last up to 2 meaningful messages) for compact detection.
	for i := len(out.Messages) - 1; i >= 0 && len(out.TailHashes) < 2; i-- {
		m := out.Messages[i]
		if len(strings.TrimSpace(m.Content)) >= minAnchorTextLen || len(m.ToolCalls) > 0 || m.ToolCallID != "" {
			out.TailHashes = append(out.TailHashes, out.MsgHashes[i])
		}
	}

	return out
}

func parseMessageMap(m map[string]any) []WorkflowMessage {
	role, _ := m["role"].(string)
	if role == "" {
		role = "user"
	}

	// Anthropic content block array can mix text, thinking, tool_use, and tool_result in one message.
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
			case "text":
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

func parseWorkflowResponse(raw []byte, statusCode int) (*WorkflowMessage, string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, ""
	}

	// SSE stream response.
	if bytes.HasPrefix(trimmed, []byte("data:")) || bytes.HasPrefix(trimmed, []byte("event:")) {
		return parseSSEResponse(trimmed), ""
	}

	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		if statusCode >= 400 {
			return nil, truncateRunes(string(trimmed), 300)
		}
		return &WorkflowMessage{Role: "assistant", Content: string(trimmed)}, ""
	}

	if errObj, ok := obj["error"].(map[string]any); ok {
		if msg, ok := errObj["message"].(string); ok && msg != "" {
			return nil, msg
		}
	}
	if statusCode >= 400 {
		return nil, truncateRunes(string(trimmed), 300)
	}

	// OpenAI Chat Completions format.
	if choices, ok := obj["choices"].([]any); ok && len(choices) > 0 {
		if c0, ok := choices[0].(map[string]any); ok {
			if msgMap, ok := c0["message"].(map[string]any); ok {
				parsed := parseMessageMap(msgMap)
				if len(parsed) > 0 {
					return &parsed[0], ""
				}
			}
			if txt, ok := c0["text"].(string); ok {
				return &WorkflowMessage{Role: "assistant", Content: txt}, ""
			}
		}
	}

	// Anthropic Messages format.
	if _, ok := obj["content"].([]any); ok {
		parsed := parseMessageMap(map[string]any{
			"role":    cmp.Or(stringField(obj, "role"), "assistant"),
			"content": obj["content"],
		})
		if len(parsed) > 0 {
			return &parsed[0], ""
		}
	}

	return nil, ""
}

func parseSSEResponse(raw []byte) *WorkflowMessage {
	var (
		contentBuf   strings.Builder
		reasoningBuf strings.Builder
		toolCalls    = make(map[int]*WorkflowToolCall)
		toolOrder    []int
		nextIdx      int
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

		var ev map[string]any
		if err := json.Unmarshal(payload, &ev); err != nil {
			continue
		}

		// OpenAI SSE chunk.
		if choices, ok := ev["choices"].([]any); ok && len(choices) > 0 {
			c0, _ := choices[0].(map[string]any)
			delta, _ := c0["delta"].(map[string]any)
			if delta != nil {
				if c, ok := delta["content"].(string); ok {
					contentBuf.WriteString(c)
				}
				if rc, ok := delta["reasoning_content"].(string); ok {
					reasoningBuf.WriteString(rc)
				}
				if tcs, ok := delta["tool_calls"].([]any); ok {
					for _, item := range tcs {
						tcMap, ok := item.(map[string]any)
						if !ok {
							continue
						}
						idx := nextIdx
						if f, ok := tcMap["index"].(float64); ok {
							idx = int(f)
						}
						tc, exists := toolCalls[idx]
						if !exists {
							tc = &WorkflowToolCall{}
							toolCalls[idx] = tc
							toolOrder = append(toolOrder, idx)
							nextIdx = max(nextIdx, idx+1)
						}
						if id, ok := tcMap["id"].(string); ok && id != "" {
							tc.ID = id
						}
						if fn, ok := tcMap["function"].(map[string]any); ok {
							if name, ok := fn["name"].(string); ok && name != "" {
								tc.Name += name
							}
							if args, ok := fn["arguments"].(string); ok && args != "" {
								tc.Arguments += args
							}
						}
					}
				}
			}
			continue
		}

		// Anthropic SSE events.
		evType, _ := ev["type"].(string)
		switch evType {
		case "content_block_start":
			idx := 0
			if f, ok := ev["index"].(float64); ok {
				idx = int(f)
			}
			if cb, ok := ev["content_block"].(map[string]any); ok {
				if cbType, _ := cb["type"].(string); cbType == "tool_use" {
					tc := &WorkflowToolCall{
						ID:   stringField(cb, "id"),
						Name: stringField(cb, "name"),
					}
					toolCalls[idx] = tc
					toolOrder = append(toolOrder, idx)
				}
			}
		case "content_block_delta":
			idx := 0
			if f, ok := ev["index"].(float64); ok {
				idx = int(f)
			}
			if delta, ok := ev["delta"].(map[string]any); ok {
				switch stringField(delta, "type") {
				case "text_delta":
					contentBuf.WriteString(stringField(delta, "text"))
				case "thinking_delta":
					reasoningBuf.WriteString(stringField(delta, "thinking"))
				case "input_json_delta":
					if tc, ok := toolCalls[idx]; ok {
						tc.Arguments += stringField(delta, "partial_json")
					}
				}
			}
		}
	}

	slices.Sort(toolOrder)
	var finalToolCalls []WorkflowToolCall
	for _, idx := range toolOrder {
		if tc := toolCalls[idx]; tc != nil {
			finalToolCalls = append(finalToolCalls, *tc)
		}
	}

	if contentBuf.Len() == 0 && reasoningBuf.Len() == 0 && len(finalToolCalls) == 0 {
		return nil
	}

	return &WorkflowMessage{
		Role:      "assistant",
		Content:   contentBuf.String(),
		Reasoning: reasoningBuf.String(),
		ToolCalls: finalToolCalls,
	}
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

func hashWorkflowMessage(m WorkflowMessage) string {
	var b strings.Builder
	b.WriteString(m.Role)
	b.WriteByte('|')
	b.WriteString(strings.TrimSpace(m.Content))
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
		b.WriteString(strings.TrimSpace(tc.Arguments))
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
	return strings.TrimSpace(a.Content) == strings.TrimSpace(b.Content)
}

func hasAnyOverlap(haystack, needles []string) bool {
	if len(haystack) == 0 || len(needles) == 0 {
		return false
	}
	for _, n := range needles {
		if slices.Contains(haystack, n) {
			return true
		}
	}
	return false
}

func containsSummaryAnchor(userText, prevRespText string) bool {
	// Take a distinctive slice from the previous response (e.g. first 80 non-space chars).
	normResp := strings.TrimSpace(prevRespText)
	if len(normResp) < minSummaryOverlapLen {
		return false
	}
	anchor := truncateRunes(normResp, 80)
	if utf8.RuneCountInString(anchor) < 24 {
		return false
	}
	return strings.Contains(userText, anchor)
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

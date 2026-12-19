// Package copilot captures GitHub Copilot CLI hook output and reports model
// invocations to menshen's /__ingest endpoint.
package copilot

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/jiacai2050/menshen/internal/hookutil"
)

type Payload = hookutil.Payload
type Usage = hookutil.Usage

// Event is one line of Copilot CLI's events.jsonl.
type Event struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	Timestamp string          `json:"timestamp"`
	Data      json.RawMessage `json:"data"`
}

type usageRecordData struct {
	Usage usageRecord `json:"usage"`
}

type usageRecord struct {
	Accounting      usageAccounting `json:"accounting"`
	Model           string          `json:"model"`
	Duration        int64           `json:"duration"`
	InputTokens     int64           `json:"inputTokens"`
	OutputTokens    int64           `json:"outputTokens"`
	CacheReadTokens int64           `json:"cacheReadTokens"`
	FinishReason    string          `json:"finishReason"`
}

type usageAccounting struct {
	SourceSessionID string `json:"sourceSessionId"`
	Sequence        int    `json:"sequence"`
	UsageID         string `json:"usageId"`
}

type assistantMessageData struct {
	APICallID     string        `json:"apiCallId"`
	Content       string        `json:"content"`
	ReasoningText string        `json:"reasoningText"`
	ToolRequests  []toolRequest `json:"toolRequests"`
}

type toolRequest struct {
	ToolCallID string          `json:"toolCallId"`
	Name       string          `json:"name"`
	Arguments  json.RawMessage `json:"arguments"`
}

type userMessageData struct {
	Content string `json:"content"`
}

type toolCompleteData struct {
	ToolCallID string          `json:"toolCallId"`
	Success    bool            `json:"success"`
	Result     *toolResultData `json:"result"`
	Error      json.RawMessage `json:"error"`
}

type toolResultData struct {
	Content string `json:"content"`
}

type mergedAssistant struct {
	content   strings.Builder
	reasoning strings.Builder
	toolCalls []map[string]any
}

func (m *mergedAssistant) add(a assistantMessageData) {
	if a.Content != "" {
		m.content.WriteString(a.Content)
	}
	if a.ReasoningText != "" {
		m.reasoning.WriteString(a.ReasoningText)
	}
	for _, tr := range a.ToolRequests {
		args := strings.TrimSpace(string(tr.Arguments))
		if args == "" || args == "null" {
			args = "{}"
		}
		m.toolCalls = append(m.toolCalls, map[string]any{
			"id":   tr.ToolCallID,
			"type": "function",
			"function": map[string]any{
				"name":      tr.Name,
				"arguments": args,
			},
		})
	}
}

// ParseEvents decodes the JSONL events file, skipping blank/invalid lines.
func ParseEvents(data []byte) []Event {
	var events []Event
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var e Event
		if json.Unmarshal([]byte(line), &e) == nil && e.Type != "" {
			events = append(events, e)
		}
	}
	return events
}

// MapUsage converts Copilot's OpenAI-style counters to menshen usage.
// Unlike Antigravity, Copilot's inputTokens already includes cacheReadTokens
// and cacheWriteTokens, so we must NOT add cacheReadTokens again.
func MapUsage(u usageRecord) Usage {
	return Usage{
		PromptTokens:     u.InputTokens,
		CompletionTokens: u.OutputTokens,
		TotalTokens:      u.InputTokens + u.OutputTokens,
		CachedTokens:     u.CacheReadTokens,
	}
}

func payloadID(eventID string) string {
	return "copilot-" + eventID
}

// groupAssistantByCallID indexes assistant.message chunks across the entire
// event list because session.usage_record can be written slightly before its
// matching assistant.message.
func groupAssistantByCallID(events []Event) map[string]*mergedAssistant {
	out := make(map[string]*mergedAssistant)
	for _, e := range events {
		if e.Type != "assistant.message" {
			continue
		}
		var a assistantMessageData
		if json.Unmarshal(e.Data, &a) != nil || a.APICallID == "" {
			continue
		}
		m, ok := out[a.APICallID]
		if !ok {
			m = &mergedAssistant{}
			out[a.APICallID] = m
		}
		m.add(a)
	}
	return out
}

func buildRequestMessages(events []Event, excludeCallID string) []map[string]any {
	var systemContent string
	var msgs []map[string]any
	assistantIdx := make(map[string]int)

	for _, e := range events {
		switch e.Type {
		case "system.message":
			var s userMessageData
			if json.Unmarshal(e.Data, &s) == nil && s.Content != "" {
				systemContent = s.Content
			}
		case "user.message":
			var u userMessageData
			if json.Unmarshal(e.Data, &u) == nil {
				msgs = append(msgs, map[string]any{"role": "user", "content": u.Content})
			}
		case "assistant.message":
			var a assistantMessageData
			if json.Unmarshal(e.Data, &a) != nil || (excludeCallID != "" && a.APICallID == excludeCallID) {
				continue
			}
			if a.APICallID != "" {
				if idx, ok := assistantIdx[a.APICallID]; ok {
					m := msgs[idx]
					if a.Content != "" {
						prev, _ := m["content"].(string)
						m["content"] = prev + a.Content
					}
					if len(a.ToolRequests) > 0 {
						tmp := &mergedAssistant{}
						tmp.add(a)
						existing, _ := m["tool_calls"].([]map[string]any)
						m["tool_calls"] = append(existing, tmp.toolCalls...)
					}
					continue
				}
			}
			tmp := &mergedAssistant{}
			tmp.add(a)
			m := map[string]any{"role": "assistant", "content": tmp.content.String()}
			if len(tmp.toolCalls) > 0 {
				m["tool_calls"] = tmp.toolCalls
			}
			if a.APICallID != "" {
				assistantIdx[a.APICallID] = len(msgs)
			}
			msgs = append(msgs, m)
		case "tool.execution_complete":
			var tc toolCompleteData
			if json.Unmarshal(e.Data, &tc) != nil {
				continue
			}
			content := ""
			if tc.Result != nil {
				content = tc.Result.Content
			}
			if content == "" && len(tc.Error) > 0 && string(tc.Error) != "null" {
				content = string(tc.Error)
			}
			msgs = append(msgs, map[string]any{
				"role":         "tool",
				"tool_call_id": tc.ToolCallID,
				"content":      content,
			})
		}
	}

	if systemContent != "" {
		return append([]map[string]any{{"role": "system", "content": systemContent}}, msgs...)
	}
	return msgs
}

// BuildPayloads maps all session.usage_record events after lastEventID into
// ingest Payloads. If lastEventID is empty or not found in events, all usage
// records are returned and the gateway's atomic INSERT OR IGNORE deduplicates.
func BuildPayloads(sessionID string, events []Event, lastEventID string) []Payload {
	assistants := groupAssistantByCallID(events)

	startIdx := 0
	if lastEventID != "" {
		for i, e := range events {
			if e.ID == lastEventID {
				startIdx = i + 1
				break
			}
		}
	}

	var payloads []Payload
	for i := startIdx; i < len(events); i++ {
		e := events[i]
		if e.Type != "session.usage_record" || e.ID == "" {
			continue
		}
		var rec usageRecordData
		if json.Unmarshal(e.Data, &rec) != nil || rec.Usage.Model == "" {
			continue
		}
		if _, err := time.Parse(time.RFC3339, e.Timestamp); err != nil {
			continue
		}
		assistant := assistants[rec.Usage.Accounting.UsageID]
		// Copilot can flush session.usage_record slightly before its matching
		// assistant.message. Stop here so we do not emit an empty reply or
		// advance the cursor past it before the reply arrives.
		if rec.Usage.Accounting.UsageID != "" && assistant == nil {
			break
		}
		payloads = append(payloads, buildOnePayload(sessionID, events[:i], e, rec.Usage, assistant))
	}
	return payloads
}

func buildOnePayload(sessionID string, history []Event, e Event, u usageRecord, assistant *mergedAssistant) Payload {
	usage := MapUsage(u)
	id := payloadID(e.ID)

	reqBody, _ := json.Marshal(map[string]any{
		"model":    u.Model,
		"messages": buildRequestMessages(history, u.Accounting.UsageID),
		"stream":   false,
	})

	message := map[string]any{"role": "assistant", "content": ""}
	var finishReason string
	if assistant != nil {
		message["content"] = assistant.content.String()
		if r := assistant.reasoning.String(); r != "" {
			message["reasoning_content"] = r
		}
		if len(assistant.toolCalls) > 0 {
			message["tool_calls"] = assistant.toolCalls
			finishReason = "tool_calls"
		}
	}
	if u.FinishReason != "" {
		finishReason = u.FinishReason
	}
	if finishReason == "" {
		finishReason = "stop"
	}

	respBody, _ := json.Marshal(map[string]any{
		"id":      id,
		"object":  "chat.completion",
		"model":   u.Model,
		"choices": []map[string]any{{"index": 0, "message": message, "finish_reason": finishReason}},
		"usage": map[string]any{
			"prompt_tokens":     usage.PromptTokens,
			"completion_tokens": usage.CompletionTokens,
			"total_tokens":      usage.TotalTokens,
			"prompt_tokens_details": map[string]any{
				"cached_tokens": usage.CachedTokens,
			},
		},
	})

	return Payload{
		ID:           id,
		Source:       "copilot",
		SessionID:    sessionID,
		Model:        u.Model,
		Provider:     "copilot",
		Path:         "/copilot/events",
		CreatedAt:    e.Timestamp,
		StatusCode:   200,
		DurationMS:   u.Duration,
		RequestBody:  reqBody,
		ResponseBody: respBody,
		Usage:        &usage,
	}
}

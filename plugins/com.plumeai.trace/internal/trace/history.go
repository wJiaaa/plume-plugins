// history.go 在目标会话缺乏本地遥测记录时，通过 sessions.read/messages 分页拉取历史消息，
// 还原为只读调用轨迹条目（user / context / thinking / assistant / tool-call / tool-result）。
package trace

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	historyPageLimit = 100
	historyMaxPages  = 20
)

type rawHistoryContent struct {
	Type       string          `json:"type"`
	Text       string          `json:"text,omitempty"`
	Thinking   string          `json:"thinking,omitempty"`
	ID         string          `json:"id,omitempty"`
	Name       string          `json:"name,omitempty"`
	Input      json.RawMessage `json:"input,omitempty"`
	RawInput   string          `json:"rawInput,omitempty"`
	ToolUseID  string          `json:"toolUseId,omitempty"`
	Content    string          `json:"content,omitempty"`
	Summary    string          `json:"summary,omitempty"`
	Status     string          `json:"status,omitempty"`
	IsError    bool            `json:"isError,omitempty"`
	DurationMs int64           `json:"durationMs,omitempty"`
}

type rawHistoryUsage struct {
	Input      int     `json:"input"`
	Output     int     `json:"output"`
	CacheRead  int     `json:"cacheRead"`
	CacheWrite int     `json:"cacheWrite"`
	CostUSD    float64 `json:"costUsd,omitempty"`
}

type rawHistoryMessage struct {
	Role         string              `json:"role"`
	Content      []rawHistoryContent `json:"content"`
	DisplayText  string              `json:"displayText,omitempty"`
	Synthetic    bool                `json:"synthetic,omitempty"`
	Timestamp    int64               `json:"timestamp"`
	Provider     string              `json:"provider,omitempty"`
	Model        string              `json:"model,omitempty"`
	Usage        *rawHistoryUsage    `json:"usage,omitempty"`
	StopReason   string              `json:"stopReason,omitempty"`
	ErrorMessage string              `json:"errorMessage,omitempty"`
	StartedAt    int64               `json:"startedAt,omitempty"`
	FinishedAt   int64               `json:"finishedAt,omitempty"`
}

func (m rawHistoryMessage) text() string {
	var b strings.Builder
	for _, part := range m.Content {
		if part.Type == "text" {
			b.WriteString(part.Text)
		}
	}
	return b.String()
}

func (m rawHistoryMessage) spokenText() string {
	if strings.TrimSpace(m.DisplayText) != "" {
		return m.DisplayText
	}
	return m.text()
}

func (m rawHistoryMessage) thinkingText() string {
	var b strings.Builder
	for _, part := range m.Content {
		if part.Type == "thinking" {
			b.WriteString(part.Thinking)
		}
	}
	return b.String()
}

func (m rawHistoryMessage) isToolResultOnly() bool {
	if m.Role != "user" || len(m.Content) == 0 {
		return false
	}
	for _, part := range m.Content {
		if part.Type != "tool_result" {
			return false
		}
	}
	return true
}

// LoadHistoryEntries 分页调用 sessions.read/messages 并将历史消息还原为只读 TraceEntry 列表。
func LoadHistoryEntries(ctx context.Context, host *pluginsdk.Host, sessionID string) ([]TraceEntry, error) {
	if host == nil || strings.TrimSpace(sessionID) == "" {
		return nil, nil
	}
	var rawMessages []json.RawMessage
	offset := 0
	for pageIdx := 0; pageIdx < historyMaxPages; pageIdx++ {
		page, err := host.Sessions().Messages(ctx, pluginsdk.SessionMessagesRequest{
			SessionID: sessionID,
			Offset:    offset,
			Limit:     historyPageLimit,
			Start:     pluginapi.SessionMessagesStartHead,
			View:      pluginapi.SessionMessagesViewFull,
		})
		if err != nil {
			return nil, err
		}
		if len(page.Messages) == 0 {
			break
		}
		rawMessages = append(rawMessages, page.Messages...)
		if page.NextOffset > offset {
			offset = page.NextOffset
		} else {
			offset += len(page.Messages)
		}
		if !page.HasMore {
			break
		}
	}
	if len(rawMessages) == 0 {
		return nil, nil
	}
	return BuildHistoryEntries(sessionID, rawMessages), nil
}

// BuildHistoryEntries 将原始会话消息 JSON 列表转换为归一化只读 TraceEntry 列表。
func BuildHistoryEntries(sessionID string, rawMessages []json.RawMessage) []TraceEntry {
	if len(rawMessages) == 0 {
		return nil
	}
	var (
		events    []pluginapi.TelemetryEvent
		seq       int64
		turnIdx   int
		stepInRun int
		callNames = make(map[string]string)
	)
	nextSeq := func() int64 {
		seq++
		return seq
	}

	for _, raw := range rawMessages {
		var msg rawHistoryMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			continue
		}
		ts := msg.FinishedAt
		if ts <= 0 {
			ts = msg.Timestamp
		}
		started := msg.StartedAt
		if started <= 0 {
			started = ts
		}
		dur := int64(0)
		if ts > started {
			dur = ts - started
		}

		switch msg.Role {
		case "user":
			if !msg.isToolResultOnly() {
				spoken := strings.TrimSpace(msg.spokenText())
				if spoken != "" {
					src := pluginapi.TelemetrySourceUser
					sum := firstLineSummary(spoken, 120)
					if msg.Synthetic {
						src = pluginapi.TelemetrySourceContext
						if sum == "" {
							sum = "injected context"
						}
					} else {
						turnIdx++
						stepInRun = 0
						if sum == "" {
							sum = "user message"
						}
					}
					events = append(events, pluginapi.TelemetryEvent{
						Seq:       nextSeq(),
						SessionID: sessionID,
						At:        ts,
						Source:    src,
						Status:    pluginapi.TelemetryStatusDone,
						Summary:   sum,
						Input:     ClipRunes(spoken, MaxSnippetRunes),
					})
				}
			}
			for _, blk := range msg.Content {
				if blk.Type != "tool_result" {
					continue
				}
				toolName := strings.TrimSpace(blk.Name)
				if toolName == "" {
					toolName = callNames[blk.ToolUseID]
				}
				status := pluginapi.TelemetryStatusDone
				switch blk.Status {
				case "stopped":
					status = pluginapi.TelemetryStatusInterrupted
				case "denied":
					status = pluginapi.TelemetryStatusCancelled
				default:
					if blk.IsError {
						status = pluginapi.TelemetryStatusError
					}
				}
				sum := strings.TrimSpace(blk.Summary)
				if sum == "" {
					if toolName != "" {
						sum = fmt.Sprintf("%s %s", toolName, status)
					} else {
						sum = fmt.Sprintf("tool result %s", status)
					}
				}
				resDur := blk.DurationMs
				if resDur < 0 {
					resDur = 0
				}
				events = append(events, pluginapi.TelemetryEvent{
					Seq:        nextSeq(),
					SessionID:  sessionID,
					At:         ts,
					Source:     pluginapi.TelemetrySourceToolResult,
					Status:     status,
					Summary:    ClipRunes(sum, 240),
					Output:     ClipRunes(blk.Content, MaxSnippetRunes),
					ToolName:   toolName,
					CallID:     blk.ToolUseID,
					DurationMs: resDur,
				})
			}

		case "assistant":
			if turnIdx == 0 {
				turnIdx = 1
			}
			stepInRun++
			reqID := fmt.Sprintf("hist-t%d-s%d", turnIdx, stepInRun)

			thinking := strings.TrimSpace(msg.thinkingText())
			body := strings.TrimSpace(msg.text())
			errMsg := strings.TrimSpace(msg.ErrorMessage)
			hasTools := false
			for _, blk := range msg.Content {
				if blk.Type == "tool_use" {
					hasTools = true
					break
				}
			}

			stepStatus := pluginapi.TelemetryStatusDone
			switch msg.StopReason {
			case "error":
				stepStatus = pluginapi.TelemetryStatusError
			case "aborted":
				stepStatus = pluginapi.TelemetryStatusCancelled
			default:
				if errMsg != "" {
					stepStatus = pluginapi.TelemetryStatusError
				}
			}

			var stepUsage *pluginapi.TelemetryUsage
			if msg.Usage != nil {
				stepUsage = &pluginapi.TelemetryUsage{
					Input:      msg.Usage.Input,
					Output:     msg.Usage.Output,
					CacheRead:  msg.Usage.CacheRead,
					CacheWrite: msg.Usage.CacheWrite,
					CostUSD:    msg.Usage.CostUSD,
				}
			}

			// 为每步有效模型响应补出对应 request 条目，确保历史只读会话同样具备时间线上行蓝色条与完整 Token/费用汇总。
			if thinking != "" || body != "" || errMsg != "" || hasTools || stepUsage != nil || msg.StopReason != "" {
				reqSum := fmt.Sprintf("request step %d", stepInRun)
				if msg.StopReason != "" {
					reqSum = fmt.Sprintf("request step %d -> %s", stepInRun, msg.StopReason)
				}
				var reqMeta *pluginapi.TelemetryRequestMeta
				if msg.StopReason != "" {
					reqMeta = &pluginapi.TelemetryRequestMeta{StopReason: msg.StopReason}
				}
				events = append(events, pluginapi.TelemetryEvent{
					Seq:        nextSeq(),
					SessionID:  sessionID,
					At:         ts,
					Source:     pluginapi.TelemetrySourceRequest,
					Status:     stepStatus,
					Summary:    reqSum,
					Detail:     ClipRunes(errMsg, MaxSnippetRunes),
					RequestID:  reqID,
					Provider:   msg.Provider,
					Model:      msg.Model,
					StartedAt:  started,
					FinishedAt: ts,
					DurationMs: dur,
					Usage:      cloneUsage(stepUsage),
					Request:    reqMeta,
				})
			}

			if thinking != "" {
				events = append(events, pluginapi.TelemetryEvent{
					Seq:        nextSeq(),
					SessionID:  sessionID,
					At:         ts,
					Source:     pluginapi.TelemetrySourceThinking,
					Status:     pluginapi.TelemetryStatusDone,
					Summary:    fmt.Sprintf("thinking (%d chars)", utf8.RuneCountInString(thinking)),
					Output:     ClipRunes(thinking, MaxSnippetRunes),
					RequestID:  reqID,
					Provider:   msg.Provider,
					Model:      msg.Model,
					StartedAt:  started,
					FinishedAt: ts,
					DurationMs: dur,
				})
			}
			if body != "" || errMsg != "" {
				sum := "assistant reply"
				if msg.StopReason != "" {
					sum = fmt.Sprintf("assistant reply (%s)", msg.StopReason)
				}
				events = append(events, pluginapi.TelemetryEvent{
					Seq:        nextSeq(),
					SessionID:  sessionID,
					At:         ts,
					Source:     pluginapi.TelemetrySourceAssistant,
					Status:     stepStatus,
					Summary:    sum,
					Detail:     ClipRunes(errMsg, MaxSnippetRunes),
					Output:     ClipRunes(body, MaxSnippetRunes),
					RequestID:  reqID,
					Provider:   msg.Provider,
					Model:      msg.Model,
					StartedAt:  started,
					FinishedAt: ts,
					DurationMs: dur,
					Usage:      cloneUsage(stepUsage),
				})
			}
			for _, blk := range msg.Content {
				if blk.Type != "tool_use" {
					continue
				}
				if blk.ID != "" && blk.Name != "" {
					callNames[blk.ID] = blk.Name
				}
				events = append(events, pluginapi.TelemetryEvent{
					Seq:       nextSeq(),
					SessionID: sessionID,
					At:        ts,
					Source:    pluginapi.TelemetrySourceToolCall,
					Status:    pluginapi.TelemetryStatusDone,
					Summary:   "tool " + blk.Name,
					Input:     ClipRunes(formatHistoryToolInput(blk), MaxSnippetRunes),
					ToolName:  blk.Name,
					CallID:    blk.ID,
					RequestID: reqID,
					Provider:  msg.Provider,
					Model:     msg.Model,
					StartedAt: started,
				})
			}
		}
	}
	return BuildEntries(events)
}

func formatHistoryToolInput(blk rawHistoryContent) string {
	trimmed := bytes.TrimSpace(blk.Input)
	if len(trimmed) > 0 && string(trimmed) != "null" {
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, trimmed, "", "  "); err == nil {
			return pretty.String()
		}
		return string(trimmed)
	}
	return strings.TrimSpace(blk.RawInput)
}

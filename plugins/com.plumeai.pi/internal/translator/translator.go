// Package translator 将 Pi --mode rpc JSON 事件流与桥接扩展文件事件翻译为 Plume v2.2 EngineTurnEvent 及终态结果。
package translator

import (
	"encoding/json"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/bridge"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	maxTextChunkBytes   = 64 * 1024
	maxToolOutputBytes  = 240 * 1024
	maxErrorRunesFormat = 512
)

// Options 配置单回合 Pi 事件翻译器的输出回调与当前模型上下文窗口大小。
type Options struct {
	Emit          func(pluginapi.EngineTurnEvent) error
	ContextWindow int
}

// Translator 维护单回合流式翻译状态（须由调用方保证串行调用）。
type Translator struct {
	emit          func(pluginapi.EngineTurnEvent) error
	contextWindow int

	turnCount      int
	settled        bool
	settledAborted bool
	lastError      string

	textBuf     strings.Builder
	thinkingBuf strings.Builder
	msgSawText  bool
	msgSawThink bool

	activeToolByIdx map[int]string
	lastPartialByID map[string]string
	lastContextUsed int
	totalInput      int
	totalOutput     int
	totalCacheRead  int
	totalCacheWrite int
	currentMsgUsage protocol.PiUsage
	hasCurMsgUsage  bool
}

// New 创建单回合 Pi 事件翻译器。
func New(opts Options) *Translator {
	return &Translator{
		emit:            opts.Emit,
		contextWindow:   opts.ContextWindow,
		activeToolByIdx: make(map[int]string),
		lastPartialByID: make(map[string]string),
	}
}

// Settled 报告是否已收到 Pi 的终态 agent_settled 事件。
func (t *Translator) Settled() bool { return t.settled }

// SettledAborted 报告 agent_settled 是否标记为中止结束。
func (t *Translator) SettledAborted() bool { return t.settledAborted }

// HandleEvent 消费一条 Pi 会话事件并实时发射对应的 Plume EngineTurnEvent。
func (t *Translator) HandleEvent(ev protocol.RawEvent) error {
	switch ev.Type {
	case protocol.EventTurnStart:
		t.turnCount++
		if t.turnCount > 1 {
			return t.send(pluginapi.EngineTurnEvent{Kind: "step_start"})
		}
		return nil

	case protocol.EventMessageStart:
		t.msgSawText = false
		t.msgSawThink = false
		t.hasCurMsgUsage = false
		t.currentMsgUsage = protocol.PiUsage{}
		clear(t.activeToolByIdx)
		return nil

	case protocol.EventMessageUpdate:
		return t.handleMessageUpdate(ev.Raw)

	case protocol.EventMessageEnd:
		return t.handleMessageEnd(ev.Raw)

	case protocol.EventToolExecutionStart:
		return t.handleToolStart(ev.Raw)

	case protocol.EventToolExecutionUpdate:
		return t.handleToolUpdate(ev.Raw)

	case protocol.EventToolExecutionEnd:
		return t.handleToolEnd(ev.Raw)

	case protocol.EventAutoRetryStart:
		return t.handleAutoRetryStart(ev.Raw)

	case protocol.EventAutoRetryEnd:
		return t.handleAutoRetryEnd(ev.Raw)

	case protocol.EventCompactionEnd:
		return t.handleCompactionEnd(ev.Raw)

	case protocol.EventExtensionError:
		return t.handleExtensionError(ev.Raw)

	case protocol.EventAgentSettled:
		var payload struct {
			Aborted bool `json:"aborted"`
		}
		_ = json.Unmarshal(ev.Raw, &payload)
		t.settled = true
		t.settledAborted = payload.Aborted
		return nil

	default:
		return nil
	}
}

func (t *Translator) handleMessageUpdate(raw json.RawMessage) error {
	var msg struct {
		Usage *protocol.PiUsage `json:"usage"`
		Inner struct {
			Type         string          `json:"type"`
			ContentIndex int             `json:"contentIndex"`
			Delta        string          `json:"delta"`
			ID           string          `json:"id"`
			ToolName     string          `json:"toolName"`
			Reason       string          `json:"reason"`
			Error        json.RawMessage `json:"error"`
		} `json:"assistantMessageEvent"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		return nil
	}
	if msg.Usage != nil && usageNonZero(*msg.Usage) {
		t.currentMsgUsage = *msg.Usage
		t.hasCurMsgUsage = true
		t.maybeEmitContextEstimate(*msg.Usage)
	}

	switch msg.Inner.Type {
	case "text_delta":
		if msg.Inner.Delta != "" {
			t.msgSawText = true
			t.textBuf.WriteString(msg.Inner.Delta)
			return t.emitChunkedText("text", msg.Inner.Delta)
		}
	case "thinking_delta":
		if msg.Inner.Delta != "" {
			t.msgSawThink = true
			t.thinkingBuf.WriteString(msg.Inner.Delta)
			return t.emitChunkedText("thinking", msg.Inner.Delta)
		}
	case "toolcall_start":
		id := strings.TrimSpace(msg.Inner.ID)
		name := strings.TrimSpace(msg.Inner.ToolName)
		if id != "" {
			t.activeToolByIdx[msg.Inner.ContentIndex] = id
		}
		if id != "" || name != "" {
			return t.send(pluginapi.EngineTurnEvent{
				Kind:       "tool_use_start",
				ToolCallID: id,
				ToolName:   name,
			})
		}
	case "toolcall_delta":
		if msg.Inner.Delta != "" {
			callID := t.activeToolByIdx[msg.Inner.ContentIndex]
			return t.send(pluginapi.EngineTurnEvent{
				Kind:       "tool_use_delta",
				ToolCallID: callID,
				Text:       clampUTF8(msg.Inner.Delta, maxTextChunkBytes),
			})
		}
	case "error":
		if errText := extractErrorText(msg.Inner.Error, msg.Inner.Reason); errText != "" {
			t.lastError = errText
		}
	}
	return nil
}

func (t *Translator) handleMessageEnd(raw json.RawMessage) error {
	var payload struct {
		Message struct {
			Role         string            `json:"role"`
			StopReason   string            `json:"stopReason"`
			ErrorMessage string            `json:"errorMessage"`
			Usage        *protocol.PiUsage `json:"usage"`
			Content      json.RawMessage   `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	if payload.Message.Role != "assistant" {
		return nil
	}

	var u protocol.PiUsage
	if payload.Message.Usage != nil && usageNonZero(*payload.Message.Usage) {
		u = *payload.Message.Usage
	} else if t.hasCurMsgUsage {
		u = t.currentMsgUsage
	}
	if usageNonZero(u) {
		t.totalInput += u.Input
		t.totalOutput += u.Output
		t.totalCacheRead += u.CacheRead
		t.totalCacheWrite += u.CacheWrite
		t.maybeEmitContextEstimate(u)
	}
	t.hasCurMsgUsage = false

	// 对非流式返回或扩展直接生成的 assistant 消息，从最终 content 块补齐正文与思考内容。
	if !t.msgSawText || !t.msgSawThink {
		text, thinking := extractAssistantContent(payload.Message.Content)
		if !t.msgSawThink && thinking != "" {
			t.thinkingBuf.WriteString(thinking)
			_ = t.emitChunkedText("thinking", thinking)
		}
		if !t.msgSawText && text != "" {
			t.textBuf.WriteString(text)
			_ = t.emitChunkedText("text", text)
		}
	}

	if payload.Message.StopReason == "error" || strings.TrimSpace(payload.Message.ErrorMessage) != "" {
		msg := strings.TrimSpace(payload.Message.ErrorMessage)
		if msg == "" {
			msg = "assistant response ended with error"
		}
		t.lastError = msg
	}
	return nil
}

func (t *Translator) handleToolStart(raw json.RawMessage) error {
	var payload struct {
		ToolCallID string          `json:"toolCallId"`
		ToolName   string          `json:"toolName"`
		Args       json.RawMessage `json:"args"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	callID := strings.TrimSpace(payload.ToolCallID)
	name := clampUTF8(strings.TrimSpace(payload.ToolName), 128)
	input := sanitizeToolInput(payload.Args)
	return t.send(pluginapi.EngineTurnEvent{
		Kind:       "tool_start",
		ToolCallID: callID,
		ToolName:   name,
		ToolInput:  input,
	})
}

func (t *Translator) handleToolUpdate(raw json.RawMessage) error {
	var payload struct {
		ToolCallID    string          `json:"toolCallId"`
		ToolName      string          `json:"toolName"`
		PartialResult json.RawMessage `json:"partialResult"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	callID := strings.TrimSpace(payload.ToolCallID)
	full := extractToolResultText(payload.PartialResult)
	if full == "" {
		return nil
	}
	delta := full
	if callID != "" {
		prev := t.lastPartialByID[callID]
		if prev != "" && strings.HasPrefix(full, prev) {
			delta = full[len(prev):]
		} else if prev == full {
			delta = ""
		}
		t.lastPartialByID[callID] = full
	}
	if delta == "" {
		return nil
	}
	return t.send(pluginapi.EngineTurnEvent{
		Kind:       "tool_output_delta",
		ToolCallID: callID,
		ToolName:   clampUTF8(strings.TrimSpace(payload.ToolName), 128),
		ToolOutput: clampUTF8(delta, maxToolOutputBytes),
	})
}

func (t *Translator) handleToolEnd(raw json.RawMessage) error {
	var payload struct {
		ToolCallID string          `json:"toolCallId"`
		ToolName   string          `json:"toolName"`
		Result     json.RawMessage `json:"result"`
		IsError    bool            `json:"isError"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	callID := strings.TrimSpace(payload.ToolCallID)
	if callID != "" {
		delete(t.lastPartialByID, callID)
	}
	output := extractToolResultText(payload.Result)
	return t.send(pluginapi.EngineTurnEvent{
		Kind:       "tool_done",
		ToolCallID: callID,
		ToolName:   clampUTF8(strings.TrimSpace(payload.ToolName), 128),
		ToolOutput: clampUTF8(output, maxToolOutputBytes),
		IsError:    payload.IsError,
	})
}

func (t *Translator) handleAutoRetryStart(raw json.RawMessage) error {
	var payload struct {
		Attempt      int    `json:"attempt"`
		MaxAttempts  int    `json:"maxAttempts"`
		DelayMs      int    `json:"delayMs"`
		ErrorMessage string `json:"errorMessage"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	return t.send(pluginapi.EngineTurnEvent{
		Kind:         "retry",
		Text:         FormatErrorText(payload.ErrorMessage),
		Attempt:      max(0, payload.Attempt),
		MaxAttempts:  max(0, payload.MaxAttempts),
		RetryAfterMs: max(0, payload.DelayMs),
	})
}

func (t *Translator) handleAutoRetryEnd(raw json.RawMessage) error {
	var payload struct {
		Success    bool   `json:"success"`
		FinalError string `json:"finalError"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	if !payload.Success && strings.TrimSpace(payload.FinalError) != "" {
		t.lastError = strings.TrimSpace(payload.FinalError)
	}
	return nil
}

func (t *Translator) handleCompactionEnd(raw json.RawMessage) error {
	var payload struct {
		Result       *protocol.PiCompactionResult `json:"result"`
		Aborted      bool                         `json:"aborted"`
		ErrorMessage string                       `json:"errorMessage"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	if payload.Result != nil {
		return t.send(pluginapi.EngineTurnEvent{
			Kind: "compaction",
			Text: clampUTF8(strings.TrimSpace(payload.Result.Summary), maxTextChunkBytes),
		})
	}
	if !payload.Aborted && strings.TrimSpace(payload.ErrorMessage) != "" {
		return t.send(pluginapi.EngineTurnEvent{
			Kind: "warning",
			Text: FormatErrorText(payload.ErrorMessage),
		})
	}
	return nil
}

func (t *Translator) handleExtensionError(raw json.RawMessage) error {
	var payload struct {
		Event string `json:"event"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	msg := strings.TrimSpace(payload.Error)
	if msg == "" {
		return nil
	}
	if payload.Event != "" {
		msg = "extension(" + payload.Event + "): " + msg
	}
	return t.send(pluginapi.EngineTurnEvent{
		Kind: "warning",
		Text: FormatErrorText(msg),
	})
}

// EmitBridgeFileEvent 将桥接扩展捕获的文件变更快照翻译并发送为 v2.2 file_will_write / file_changed 事件。
func (t *Translator) EmitBridgeFileEvent(ev bridge.FileEvent) error {
	diffPath := strings.TrimSpace(ev.DiffPath)
	if diffPath == "" || strings.ContainsRune(diffPath, '\x00') || len(diffPath) > 4096 {
		return nil
	}
	if ev.Kind != "file_will_write" && ev.Kind != "file_changed" {
		return nil
	}
	out := pluginapi.EngineTurnEvent{
		Kind:       ev.Kind,
		ToolCallID: strings.TrimSpace(ev.ToolCallID),
		DiffPath:   diffPath,
	}
	if len(ev.DiffOld) <= pluginapi.MaxEngineDiffBytes {
		out.DiffOld = enginekit.SanitizeUTF8(ev.DiffOld)
	}
	if len(ev.DiffNew) <= pluginapi.MaxEngineDiffBytes {
		out.DiffNew = enginekit.SanitizeUTF8(ev.DiffNew)
	}
	pre := pluginapi.EngineFilePreImageState(strings.TrimSpace(ev.PreImageState))
	if pluginapi.ValidEngineFilePreImageState(pre) {
		out.PreImageState = pre
	}
	return t.send(out)
}

// EmitContextUsage 直接发送一次从 get_session_stats 获取的精准上下文窗口估算。
func (t *Translator) EmitContextUsage(usedTokens, windowTokens int) error {
	if usedTokens <= 0 || windowTokens <= 0 {
		return nil
	}
	t.lastContextUsed = usedTokens
	return t.send(pluginapi.EngineTurnEvent{
		Kind:         "context_estimate",
		UsedTokens:   usedTokens,
		WindowTokens: windowTokens,
	})
}

// Finalize 汇总本回合终态 EngineTurnResult（含严格 StopReason、正文/思考摘要与累计 Token 用量）。
func (t *Translator) Finalize(aborted bool, fallbackErr string) pluginapi.EngineTurnResult {
	stopReason := "done"
	errMsg := strings.TrimSpace(fallbackErr)
	if errMsg == "" {
		errMsg = strings.TrimSpace(t.lastError)
	}
	if aborted || t.settledAborted {
		stopReason = "aborted"
		errMsg = ""
	} else if errMsg != "" {
		stopReason = "error"
	}
	return pluginapi.EngineTurnResult{
		StopReason:       stopReason,
		ErrorMessage:     FormatErrorText(errMsg),
		Text:             clampUTF8(t.textBuf.String(), maxToolOutputBytes),
		Thinking:         clampUTF8(t.thinkingBuf.String(), maxToolOutputBytes),
		InputTokens:      t.totalInput,
		OutputTokens:     t.totalOutput,
		CacheReadTokens:  t.totalCacheRead,
		CacheWriteTokens: t.totalCacheWrite,
	}
}

func (t *Translator) maybeEmitContextEstimate(u protocol.PiUsage) {
	if t.contextWindow <= 0 {
		return
	}
	used := u.Input + u.CacheRead + u.CacheWrite
	if used <= 0 {
		used = u.TotalTokens
	}
	if used <= 0 || used == t.lastContextUsed {
		return
	}
	t.lastContextUsed = used
	_ = t.send(pluginapi.EngineTurnEvent{
		Kind:         "context_estimate",
		UsedTokens:   used,
		WindowTokens: t.contextWindow,
	})
}

func (t *Translator) emitChunkedText(kind, text string) error {
	for _, piece := range enginekit.SplitUTF8ByMaxBytes(text, maxTextChunkBytes) {
		if err := t.send(pluginapi.EngineTurnEvent{Kind: kind, Text: piece}); err != nil {
			return err
		}
	}
	return nil
}

func (t *Translator) send(ev pluginapi.EngineTurnEvent) error {
	if t == nil || t.emit == nil {
		return nil
	}
	return t.emit(ev)
}

func usageNonZero(u protocol.PiUsage) bool {
	return u.Input > 0 || u.Output > 0 || u.CacheRead > 0 || u.CacheWrite > 0 || u.TotalTokens > 0
}

func extractAssistantContent(raw json.RawMessage) (text string, thinking string) {
	if len(raw) == 0 {
		return "", ""
	}
	var plain string
	if json.Unmarshal(raw, &plain) == nil {
		return plain, ""
	}
	var blocks []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		Thinking string `json:"thinking"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return "", ""
	}
	var tb, thb strings.Builder
	for _, b := range blocks {
		switch b.Type {
		case "text":
			tb.WriteString(b.Text)
		case "thinking":
			thb.WriteString(b.Thinking)
		}
	}
	return tb.String(), thb.String()
}

func extractToolResultText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Details json.RawMessage `json:"details"`
	}
	if json.Unmarshal(raw, &res) == nil {
		var parts []string
		for _, c := range res.Content {
			if c.Type == "text" && c.Text != "" {
				parts = append(parts, c.Text)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "\n")
		}
		trimmed := strings.TrimSpace(string(res.Details))
		if trimmed != "" && trimmed != "{}" && trimmed != "null" {
			return trimmed
		}
	}
	var plain string
	if json.Unmarshal(raw, &plain) == nil {
		return plain
	}
	return ""
}

func sanitizeToolInput(raw json.RawMessage) json.RawMessage {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if len(trimmed) <= pluginapi.MaxPayloadBytes && json.Valid([]byte(trimmed)) {
		return json.RawMessage(trimmed)
	}
	fallback, _ := json.Marshal(map[string]any{
		"_truncated": true,
		"preview":    clampUTF8(trimmed, 4096),
	})
	return fallback
}

func extractErrorText(raw json.RawMessage, reason string) string {
	if len(raw) > 0 {
		var s string
		if json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
		var obj struct {
			ErrorMessage string `json:"errorMessage"`
			Message      string `json:"message"`
		}
		if json.Unmarshal(raw, &obj) == nil {
			if strings.TrimSpace(obj.ErrorMessage) != "" {
				return strings.TrimSpace(obj.ErrorMessage)
			}
			if strings.TrimSpace(obj.Message) != "" {
				return strings.TrimSpace(obj.Message)
			}
		}
	}
	return strings.TrimSpace(reason)
}

// FormatErrorMessage 将任意错误转为单行、UTF-8 合法且有界的展示文本。
func FormatErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	return FormatErrorText(err.Error())
}

// FormatErrorText 清理并截断错误消息文本。
func FormatErrorText(raw string) string {
	clean := strings.TrimSpace(enginekit.SanitizeUTF8(raw))
	if clean == "" {
		return ""
	}
	clean = strings.ReplaceAll(clean, "\r\n", " ")
	clean = strings.ReplaceAll(clean, "\n", " ")
	runes := []rune(clean)
	if len(runes) > maxErrorRunesFormat {
		return strings.TrimSpace(string(runes[:maxErrorRunesFormat])) + "..."
	}
	return clean
}

func clampUTF8(s string, maxBytes int) string {
	if s == "" || maxBytes <= 0 {
		return ""
	}
	s = enginekit.SanitizeUTF8(s)
	if len(s) <= maxBytes {
		return s
	}
	chunks := enginekit.SplitUTF8ByMaxBytes(s, maxBytes)
	if len(chunks) == 0 {
		return ""
	}
	return chunks[0]
}

// translator.go 定义单回合 Codex 通知流翻译状态机核心入口、超限事件收口与终态结果构建。
package translator

import (
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type toolCallState struct {
	toolCallID string
	toolName   string
	processID  string
	started    bool
	completed  bool
}

type parsedTokenBreakdown struct {
	totalTokens           int
	inputTokens           int
	cachedInputTokens     int
	cacheWriteInputTokens int
	outputTokens          int
	reasoningOutputTokens int
}

// Options 配置单回合 TurnTranslator 的事件输出与忽略回合集合。
type Options struct {
	Emit            func(ev pluginapi.EngineTurnEvent) error
	IgnoredTurnIDs  map[string]bool
	OnWarning       func(message string, raw map[string]any)
	OnModelRerouted func(fromModel, toModel, reason string)
}

// TurnTranslator 负责把单回合的 Codex app-server 通知流翻译为 Plume EngineTurnEvent 与 EngineTurnResult。
type TurnTranslator struct {
	emitFn            func(ev pluginapi.EngineTurnEvent) error
	ignoredTurnIDs    map[string]bool
	onWarningFn       func(message string, raw map[string]any)
	onModelReroutedFn func(fromModel, toModel, reason string)

	CodexTurnID      string
	ReroutedModel    string
	IsCompleted      bool
	CompletionStatus string
	CompletionError  *TurnError
	LastError        *TurnError
	Warnings         []string
	notices          []NoticeEntry

	expectedTurnID              string
	textBuffer                  string
	thinkingBuffer              string
	turnCommittedTextPrefix     string
	turnCommittedThinkingPrefix string
	stepCommittedText           string
	stepCommittedThinking       string
	stepCurrentText             string
	stepCurrentThinking         string
	stepHasTools                bool
	lastFinalAnswerText         string
	agentMessageEmitted         map[string]string
	reasoningEmittedLen         map[string]int
	openAgentMessages           map[string]*openDraftState
	openReasonings              map[string]*openDraftState
	asyncAgentMessages          map[string]bool
	pendingAgentLeadingWS       map[string]string
	currentReasoningItemID      string
	toolStates                  map[string]*toolCallState
	fileWillWriteEmitted        map[string]bool
	cachedFileChanges           map[string][]any
	subagents                   map[string]*codexSubagentState
	subagentOrder               []string
	planUpdateSeq               int
	compactionSeq               int
	guardianSeq                 int
	retryAttempt                int

	hasTokenUsage     bool
	inputTokens       int
	outputTokens      int
	cacheReadTokens   int
	cacheWriteTokens  int
	prevTotalUsage    *parsedTokenBreakdown
	lastTokenUsageKey string
}

// New 创建单回合 Codex 通知流翻译状态机。
func New(opts Options) *TurnTranslator {
	return &TurnTranslator{
		emitFn:                opts.Emit,
		ignoredTurnIDs:        opts.IgnoredTurnIDs,
		onWarningFn:           opts.OnWarning,
		onModelReroutedFn:     opts.OnModelRerouted,
		agentMessageEmitted:   make(map[string]string),
		reasoningEmittedLen:   make(map[string]int),
		openAgentMessages:     make(map[string]*openDraftState),
		openReasonings:        make(map[string]*openDraftState),
		asyncAgentMessages:    make(map[string]bool),
		pendingAgentLeadingWS: make(map[string]string),
		toolStates:            make(map[string]*toolCallState),
		fileWillWriteEmitted:  make(map[string]bool),
		cachedFileChanges:     make(map[string][]any),
		subagents:             make(map[string]*codexSubagentState),
	}
}

// SetExpectedTurnID 绑定当前回合期望的 Codex turnId，此后不匹配的旧回合或串扰通知一律忽略。
func (t *TurnTranslator) SetExpectedTurnID(turnID string) {
	trimmed := strings.TrimSpace(turnID)
	if trimmed == "" {
		return
	}
	t.expectedTurnID = trimmed
	t.CodexTurnID = trimmed
}

// HandleNotification 处理单条标准 Codex 通知。
func (t *TurnTranslator) HandleNotification(method string, params map[string]any) error {
	if t.shouldIgnoreTurnID(extractNotificationTurnID(params)) {
		return nil
	}
	switch method {
	case "turn/started":
		t.handleTurnStarted(params)
	case "turn/completed":
		return t.handleTurnCompleted(params)
	case "item/reasoning/summaryPartAdded":
		return t.handleReasoningSummaryPartAdded(params)
	case "item/reasoning/summaryTextDelta", "item/reasoning/textDelta":
		return t.handleReasoningTextDelta(params)
	case "item/agentMessage/delta":
		return t.handleAgentMessageDelta(params)
	case "item/commandExecution/outputDelta":
		return t.handleCommandOutputDelta(params)
	case "item/fileChange/outputDelta":
		return t.handleFileChangeOutputDelta(params)
	case "item/fileChange/patchUpdated":
		return t.handleFileChangePatchUpdated(params)
	case "item/mcpToolCall/progress":
		return t.handleMcpToolCallProgress(params)
	case "item/autoApprovalReview/completed":
		return t.handleAutoApprovalReviewCompleted(params)
	case "item/plan/delta":
		return t.handlePlanDelta(params)
	case "item/started":
		return t.handleItemLifecycle("started", params)
	case "item/updated":
		return t.handleItemLifecycle("updated", params)
	case "item/completed":
		return t.handleItemLifecycle("completed", params)
	case "turn/plan/updated":
		return t.handleTurnPlanUpdated(params)
	case "thread/compacted":
		return t.handleThreadCompacted(params)
	case "thread/tokenUsage/updated":
		return t.handleTokenUsageUpdated(params)
	case "model/rerouted":
		return t.handleModelRerouted(params)
	case "hook/completed":
		return t.handleHookCompleted(params)
	case "error":
		return t.handleErrorNotification(params)
	case "warning":
		t.handleTypedWarningNotification("warning", params)
	case "configWarning":
		t.handleTypedWarningNotification("config_warning", params)
	case "deprecationNotice":
		t.handleTypedWarningNotification("deprecation_notice", params)
	case "guardianWarning":
		t.handleTypedWarningNotification("guardian_warning", params)
	}
	return nil
}

// HandleOversizedNotification 处理超限截断通知：收口 turn/completed，并为挂起工具卡补发 tool_done。
func (t *TurnTranslator) HandleOversizedNotification(ev protocol.OversizedNotification) error {
	turnID := strings.TrimSpace(ev.TurnID)
	if turnID == "" && ev.Turn != nil {
		turnID = strings.TrimSpace(asString(ev.Turn["id"]))
	}
	if t.shouldIgnoreTurnID(turnID) {
		return nil
	}

	if ev.Method == "turn/completed" {
		t.IsCompleted = true
		if turnID != "" && t.CodexTurnID == "" {
			t.CodexTurnID = turnID
		}
		if st := asString(ev.Turn["status"]); st != "" {
			t.CompletionStatus = st
		}
		if ev.Turn != nil {
			t.CompletionError = toTurnError(ev.Turn["error"])
		}
		if err := t.CloseUnfinishedTools(t.CompletionStatus == "interrupted", nil); err != nil {
			return err
		}
		return nil
	}

	if ev.Method == "item/completed" && ev.ItemID != "" {
		switch ev.ItemType {
		case "agentMessage":
			t.completeOpenAgentMessage(ev.ItemID)
		case "reasoning":
			t.completeOpenReasoning(ev.ItemID)
		}
		st, ok := t.toolStates[ev.ItemID]
		if !ok || !st.started || st.completed {
			return nil
		}
		isError := ev.ItemStatus == "failed" || ev.ItemStatus == "declined"
		st.completed = true
		return t.emit(pluginapi.EngineTurnEvent{
			Kind:       "tool_done",
			ToolCallID: ev.ItemID,
			ToolName:   st.toolName,
			ToolOutput: oversizedResultOmitted,
			IsError:    isError,
		})
	}
	return nil
}

// BuildResult 汇总本回合停止原因、错误说明、累积正文/思考与 token 用量，严格满足 256 KiB 载荷上限。
func (t *TurnTranslator) BuildResult(overrideStopReason, overrideErrorMessage string) pluginapi.EngineTurnResult {
	stopReason := t.resolveStopReason(overrideStopReason)
	rawErr := t.resolveErrorMessage(stopReason, overrideErrorMessage)
	res := pluginapi.EngineTurnResult{StopReason: stopReason}
	if rawErr != "" {
		res.ErrorMessage = truncateJSONSafeUTF8(rawErr, maxEventTextBytes, errorTruncSuffix, maxResultJSONBytes)
	}
	if t.textBuffer != "" {
		res.Text = truncateJSONSafeUTF8(t.textBuffer, maxEventTextBytes, textTruncSuffix, maxResultJSONBytes)
	}
	if t.thinkingBuffer != "" {
		res.Thinking = truncateJSONSafeUTF8(t.thinkingBuffer, maxEventTextBytes, textTruncSuffix, maxResultJSONBytes)
	}
	if t.hasTokenUsage {
		res.InputTokens = t.inputTokens
		res.OutputTokens = t.outputTokens
		res.CacheReadTokens = t.cacheReadTokens
		res.CacheWriteTokens = t.cacheWriteTokens
	}
	return enforceTurnResultPayloadBudget(res)
}

func (t *TurnTranslator) shouldIgnoreTurnID(turnID string) bool {
	if turnID == "" {
		return false
	}
	if t.ignoredTurnIDs != nil && t.ignoredTurnIDs[turnID] {
		return true
	}
	return t.expectedTurnID != "" && turnID != t.expectedTurnID
}

func (t *TurnTranslator) emit(ev pluginapi.EngineTurnEvent) error {
	if t.emitFn == nil {
		return nil
	}
	return t.emitFn(ev)
}

func (t *TurnTranslator) emitText(text string) error {
	if text == "" {
		return nil
	}
	for _, chunk := range SplitUTF8Chunks(text, maxTextChunkBytes) {
		if err := t.emit(pluginapi.EngineTurnEvent{Kind: "text", Text: chunk}); err != nil {
			return err
		}
	}
	t.textBuffer += text
	t.stepCurrentText += text
	return nil
}

func (t *TurnTranslator) emitThinking(text string) error {
	if text == "" {
		return nil
	}
	for _, chunk := range SplitUTF8Chunks(text, maxTextChunkBytes) {
		if err := t.emit(pluginapi.EngineTurnEvent{Kind: "thinking", Text: chunk}); err != nil {
			return err
		}
	}
	t.thinkingBuffer += text
	t.stepCurrentThinking += text
	return nil
}

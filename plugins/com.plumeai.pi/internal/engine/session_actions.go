// session_actions.go 实现 Pi 原生上下文压缩（action="compact"）、隔离单轮生成（action="oneshot"）与自动会话标题（action="title"）。
package engine

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/translator"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	compactRPCTimeout = 2 * time.Minute
	oneshotTimeout    = 90 * time.Second
	maxTitleRunes     = 30
)

// RunCompactTurn 执行 action="compact" 原生上下文压缩动作。
func (c *SessionCoordinator) RunCompactTurn(ctx context.Context, run TurnRun) pluginapi.EngineTurnResult {
	if _, early := c.probeReadyCLI(ctx); early != nil {
		return *early
	}
	req := run.Request()
	binding, found, _ := c.bindings.Load(ctx, req.SessionID, run.SessionStore())
	if !found || strings.TrimSpace(binding.SessionFile) == "" {
		if c.pool.GetSession(req.SessionID) == nil {
			return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: "no active pi session to compact"}
		}
	}

	cwd := strings.TrimSpace(req.CWD)
	if cwd == "" {
		cwd = strings.TrimSpace(binding.CWD)
	}
	sp, release, err := c.pool.AcquireSession(ctx, host.SessionAcquireSpec{
		SessionID:   req.SessionID,
		CWD:         cwd,
		SessionFile: binding.SessionFile,
		ReadOnly:    req.ReadOnly,
	})
	if err != nil {
		return abortOrErrorResult(ctx, err)
	}
	defer release()

	res, err := sp.Client.Compact(ctx, strings.TrimSpace(req.Text), compactRPCTimeout)
	if err != nil {
		return abortOrErrorResult(ctx, err)
	}
	_ = run.Emit(ctx, pluginapi.EngineTurnEvent{
		Kind: "compaction",
		Text: strings.TrimSpace(res.Summary),
	})
	out := pluginapi.EngineTurnResult{
		StopReason: "done",
		Text:       strings.TrimSpace(res.Summary),
	}
	if res.Usage != nil {
		out.InputTokens = res.Usage.Input
		out.OutputTokens = res.Usage.Output
		out.CacheReadTokens = res.Usage.CacheRead
		out.CacheWriteTokens = res.Usage.CacheWrite
	}
	return out
}

// RunOneshotTurn 执行 action="oneshot" 隔离无工具单轮文本生成（不污染常规会话状态）。
func (c *SessionCoordinator) RunOneshotTurn(ctx context.Context, run TurnRun) pluginapi.EngineTurnResult {
	if _, early := c.probeReadyCLI(ctx); early != nil {
		return *early
	}
	req := run.Request()
	promptText := strings.TrimSpace(enginekit.SanitizeUTF8(req.Text))
	if tc := strings.TrimSpace(enginekit.SanitizeUTF8(req.TurnContext)); tc != "" {
		promptText = "<plume_turn_context>\n" + tc + "\n</plume_turn_context>\n\n" + promptText
	}
	if sys := strings.TrimSpace(enginekit.SanitizeUTF8(req.SystemPromptAppend)); sys != "" {
		promptText = "<instructions>\n" + sys + "\n</instructions>\n\n" + promptText
	}
	return c.executeIsolatedOneshot(ctx, req.ModelID, req.ThinkingEffort, promptText, run)
}

// RunTitleTurn 执行 action="title" 自动会话标题生成并清洗后发射 session_title 事件。
func (c *SessionCoordinator) RunTitleTurn(ctx context.Context, run TurnRun) pluginapi.EngineTurnResult {
	if _, early := c.probeReadyCLI(ctx); early != nil {
		return *early
	}
	req := run.Request()
	userMsg, assistantMsg := splitTitleInput(req.Text, req.DisplayText)
	promptText := enginekit.BuildTitlePrompt(userMsg, assistantMsg)
	res := c.executeIsolatedOneshot(ctx, req.ModelID, "off", promptText, nil)
	if res.StopReason != "done" {
		return res
	}
	title := enginekit.CleanSessionTitle(res.Text, maxTitleRunes)
	if title != "" {
		_ = run.Emit(ctx, pluginapi.EngineTurnEvent{
			Kind: "session_title",
			Text: title,
		})
		res.Text = title
		// 若常规会话进程存活，顺手同步 Pi 会话名称。
		if sp := c.pool.GetSession(req.SessionID); sp != nil && sp.Client != nil && !sp.Client.IsClosed() {
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			_ = sp.Client.SetSessionName(sctx, title, 3*time.Second)
			cancel()
		}
	}
	return res
}

func (c *SessionCoordinator) executeIsolatedOneshot(ctx context.Context, modelID, thinkingEffort, promptText string, streamRun TurnRun) pluginapi.EngineTurnResult {
	if c.pool == nil {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: "pi process pool unavailable"}
	}
	octx, cancel := context.WithTimeout(ctx, oneshotTimeout)
	defer cancel()

	settings := c.readSettings(octx)
	args := host.BuildOneshotLaunchArgs(settings.ExtraArgs)
	eph, err := c.pool.SpawnEphemeral(octx, "", args)
	if err != nil {
		return abortOrErrorResult(octx, err)
	}
	defer eph.Close()

	if strings.TrimSpace(modelID) != "" {
		if prov, mid, ok := SplitModelID(modelID); ok {
			_, _ = eph.Client.SetModel(octx, prov, mid, 15*time.Second)
		}
	}
	if eff := NormalizeThinkingEffort(thinkingEffort, settings.DefaultThinking); eff != "" {
		_ = eph.Client.SetThinkingLevel(octx, eff, 10*time.Second)
	}

	var emitFn func(pluginapi.EngineTurnEvent) error
	if streamRun != nil {
		emitFn = func(ev pluginapi.EngineTurnEvent) error { return streamRun.Emit(octx, ev) }
	}
	trans := translator.New(translator.Options{Emit: emitFn})
	var transMu sync.Mutex
	settledCh := make(chan struct{})
	var settledOnce sync.Once
	markSettled := func() { settledOnce.Do(func() { close(settledCh) }) }

	wq := newSerialQueue()
	eph.Client.SetHandlers(func(ev protocol.RawEvent) {
		wq.Enqueue(func() {
			transMu.Lock()
			_ = trans.HandleEvent(ev)
			done := trans.Settled()
			transMu.Unlock()
			if done {
				markSettled()
			}
		})
	}, nil)
	defer func() {
		eph.Client.SetHandlers(nil, nil)
		wq.Drain()
	}()

	promptResp, perr := eph.Client.Prompt(octx, promptText, nil, "", promptRPCTimeout)
	if perr != nil {
		return abortOrErrorResult(octx, perr)
	}
	var transportErr string
	if promptResp.Disposition != "handled" {
		select {
		case <-settledCh:
		case <-eph.Client.Closed():
			if err := eph.Client.CloseErr(); err != nil {
				transportErr = err.Error()
			}
		case <-octx.Done():
			actx, acancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = eph.Client.Abort(actx, 3*time.Second)
			acancel()
		}
	}
	wq.Drain()
	transMu.Lock()
	res := trans.Finalize(ctx.Err() != nil, transportErr)
	transMu.Unlock()
	return res
}

func splitTitleInput(text, displayText string) (string, string) {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "{") {
		var parsed struct {
			UserMessage      string `json:"userMessage"`
			AssistantMessage string `json:"assistantMessage"`
		}
		if json.Unmarshal([]byte(trimmed), &parsed) == nil && strings.TrimSpace(parsed.UserMessage) != "" {
			return parsed.UserMessage, parsed.AssistantMessage
		}
	}
	if trimmed != "" {
		return trimmed, strings.TrimSpace(displayText)
	}
	return strings.TrimSpace(displayText), ""
}

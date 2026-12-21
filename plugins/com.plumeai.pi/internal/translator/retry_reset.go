// retry_reset.go 实现 Pi 自动重试（auto_retry_start）场景下的延迟流重置与单步工具边界守卫。
package translator

import (
	"encoding/json"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func (t *Translator) advanceStepBoundary() {
	t.stepTextStart = t.textBuf.Len()
	t.stepThinkStart = t.thinkingBuf.Len()
	t.stepHasTools = false
	t.pendingRetryReset = false
	t.pendingRetryWS.Reset()
}

func (t *Translator) markStepToolActivity() {
	t.stepHasTools = true
	t.pendingRetryReset = false
	t.pendingRetryWS.Reset()
}

func (t *Translator) armLazyRetryReset() {
	if t.stepHasTools {
		return
	}
	if t.textBuf.Len() > t.stepTextStart || t.thinkingBuf.Len() > t.stepThinkStart {
		t.pendingRetryReset = true
		t.pendingRetryWS.Reset()
	}
}

func (t *Translator) consumePendingRetryReset(kind, delta string) (out string, deferEmit bool, err error) {
	if !t.pendingRetryReset {
		return delta, false, nil
	}
	if strings.TrimSpace(delta) == "" {
		if kind == "text" {
			t.pendingRetryWS.WriteString(delta)
		}
		return "", true, nil
	}
	t.pendingRetryReset = false
	t.lastError = ""

	// 回退当前步尚未落盘的半截缓冲并通知宿主清空当前流气泡。
	if t.textBuf.Len() > t.stepTextStart {
		prefix := t.textBuf.String()[:t.stepTextStart]
		t.textBuf.Reset()
		t.textBuf.WriteString(prefix)
	}
	if t.thinkingBuf.Len() > t.stepThinkStart {
		prefix := t.thinkingBuf.String()[:t.stepThinkStart]
		t.thinkingBuf.Reset()
		t.thinkingBuf.WriteString(prefix)
	}
	if err := t.send(pluginapi.EngineTurnEvent{Kind: "reset"}); err != nil {
		return "", false, err
	}
	if kind == "text" && t.pendingRetryWS.Len() > 0 {
		delta = t.pendingRetryWS.String() + delta
	}
	t.pendingRetryWS.Reset()
	return delta, false, nil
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
	t.armLazyRetryReset()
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
	if payload.Success {
		// 重试已恢复，清除上一次失败尝试遗留的 lastError，避免终态被误判为 error。
		t.lastError = ""
		return nil
	}
	t.pendingRetryReset = false
	t.pendingRetryWS.Reset()
	if strings.TrimSpace(payload.FinalError) != "" {
		t.lastError = strings.TrimSpace(payload.FinalError)
	}
	return nil
}

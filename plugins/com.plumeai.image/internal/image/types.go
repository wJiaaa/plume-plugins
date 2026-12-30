// types.go 定义 com.plumeai.image 领域常量、卡片单图载荷 CardShot、进度载荷、错误分类、
// 工具结果详情 ToolOutputDetails、受控卡片 RPC 动作协议与纯标准库参数归一化辅助。
package image

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	// ErrorHintBilling 表示模型额度用完或触发限流。
	ErrorHintBilling = "check-billing"
	// ErrorHintKey 表示当前 API 密钥无权限使用目标模型。
	ErrorHintKey = "check-key"
	// ErrorHintBlocked 表示请求被内容安全策略拒绝。
	ErrorHintBlocked = "blocked"

	// MaxImageCount 限制单次生图最大张数。
	MaxImageCount = 4

	// RPCMethodAction 是生图工具卡受控交互动作的统一 UI RPC 方法名。
	RPCMethodAction = "image.action"

	// ActionCopy 等常量定义 image.action 支持的 5 类标准卡片交互动作。
	ActionCopy    = "copy"
	ActionAttach  = "attach"
	ActionSaveAs  = "save_as"
	ActionReveal  = "reveal"
	ActionOpenTab = "open_tab"

	maxErrorDetailRunes = 400
)

// RetryInfo 描述生图网络不稳定等待重试时的状态。
type RetryInfo struct {
	Attempt int    `json:"attempt"`
	DelayMs int64  `json:"delayMs"`
	Reason  string `json:"reason,omitempty"`
}

// ErrorInfo 描述需向用户呈现具体处理建议的结构化生图错误。
type ErrorInfo struct {
	Hint         string `json:"hint,omitempty"`
	Summary      string `json:"summary"`
	Detail       string `json:"detail,omitempty"`
	RetryAfterMs int64  `json:"retryAfterMs,omitempty"`
}

// CardShot 描述 image_generate 工具返回给对话流 image-card 卡片的单张成图展示载荷。
type CardShot struct {
	ID            string `json:"id"`
	MediaRef      string `json:"mediaRef"`
	ThumbRef      string `json:"thumbRef,omitempty"`
	MIME          string `json:"mime,omitempty"`
	Width         int    `json:"width,omitempty"`
	Height        int    `json:"height,omitempty"`
	Title         string `json:"title,omitempty"`
	Prompt        string `json:"prompt,omitempty"`
	RevisedPrompt string `json:"revisedPrompt,omitempty"`
	Model         string `json:"model,omitempty"`
	ModelName     string `json:"modelName,omitempty"`
	AspectRatio   string `json:"aspectRatio,omitempty"`
	SessionID     string `json:"sessionId,omitempty"`
	ToolCallID    string `json:"toolCallId,omitempty"`
	BatchIndex    int    `json:"batchIndex,omitempty"`
	CreatedAtUnix int64  `json:"createdAtUnix,omitempty"`
}

// ToolOutputDetails 是通过 ToolResult.Details 传给宿主 image-card 工具卡渲染的结构化载荷。
type ToolOutputDetails struct {
	Title          string     `json:"title,omitempty"`
	Prompt         string     `json:"prompt"`
	Model          string     `json:"model"`
	ModelName      string     `json:"modelName,omitempty"`
	Protocol       string     `json:"protocol,omitempty"`
	AspectRatio    string     `json:"aspectRatio,omitempty"`
	Quality        string     `json:"quality,omitempty"`
	Background     string     `json:"background,omitempty"`
	Count          int        `json:"count"`
	RequestedCount int        `json:"requestedCount,omitempty"`
	Edit           bool       `json:"edit,omitempty"`
	DurationMs     int64      `json:"durationMs,omitempty"`
	ShapeHint      float64    `json:"shapeHint,omitempty"`
	SourceMedias   []string   `json:"sourceMedias,omitempty"`
	MediaRefs      []string   `json:"mediaRefs,omitempty"`
	RevisedPrompt  string     `json:"revisedPrompt,omitempty"`
	Items          []CardShot `json:"items,omitempty"`
	Status         string     `json:"status,omitempty"`
	StatusTone     string     `json:"statusTone,omitempty"`
	Error          string     `json:"error,omitempty"`
	ErrorText      string     `json:"errorText,omitempty"`
	ErrorInfo      *ErrorInfo `json:"errorInfo,omitempty"`
}

// ProgressPayload 是执行期间经 ToolProgress 推送给对话卡片的实时进度元数据。
type ProgressPayload struct {
	Stage       string     `json:"stage"`
	Model       string     `json:"model,omitempty"`
	ModelName   string     `json:"modelName,omitempty"`
	AspectRatio string     `json:"aspectRatio,omitempty"`
	Quality     string     `json:"quality,omitempty"`
	Count       int        `json:"count"`
	Edit        bool       `json:"edit,omitempty"`
	StartedAt   int64      `json:"startedAt,omitempty"`
	ShapeHint   float64    `json:"shapeHint,omitempty"`
	Retry       *RetryInfo `json:"retry,omitempty"`
	Prompt      string     `json:"prompt,omitempty"`
}

// ActionRequest 描述 image.action 卡片交互动作的 RPC 入参。
type ActionRequest struct {
	Action       string `json:"action"`
	MediaRef     string `json:"mediaRef"`
	SessionID    string `json:"sessionId,omitempty"`
	Filename     string `json:"filename,omitempty"`
	Text         string `json:"text,omitempty"`
	Append       *bool  `json:"append,omitempty"`
	OpenSession  *bool  `json:"openSession,omitempty"`
	GestureToken string `json:"gestureToken,omitempty"`
}

// ActionResponse 描述 image.action 卡片交互动作的 RPC 返回载荷。
type ActionResponse struct {
	OK        bool   `json:"ok"`
	Action    string `json:"action"`
	Status    string `json:"status"`
	Message   string `json:"message,omitempty"`
	Path      string `json:"path,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
}

// NormalizeCount 将生图张数钳制在 [1, MaxImageCount] 合法范围内。
func NormalizeCount(n int) int {
	if n <= 0 {
		return 1
	}
	if n > MaxImageCount {
		return MaxImageCount
	}
	return n
}

// NormalizeQuality 归一化质量档位（low|medium|high|max），未知或空值保持空以便由模型使用默认档。
func NormalizeQuality(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "low":
		return "low"
	case "medium":
		return "medium"
	case "high":
		return "high"
	case "max":
		return "max"
	default:
		return ""
	}
}

// NormalizeBackground 归一化背景模式（opaque|transparent），未知或空值保持空。
func NormalizeBackground(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "opaque":
		return "opaque"
	case "transparent":
		return "transparent"
	default:
		return ""
	}
}

// AspectRatioToSize 将常见宽高比映射为生图协议标准像素尺寸串；空值返回空串以便沿用宿主默认尺寸。
func AspectRatioToSize(ratio string) string {
	clean := strings.TrimSpace(strings.ToLower(ratio))
	switch clean {
	case "", "auto":
		return ""
	case "1:1", "square":
		return "1024x1024"
	case "16:9", "landscape", "3:2":
		return "1536x1024"
	case "9:16", "portrait", "2:3":
		return "1024x1536"
	case "4:3":
		return "1280x960"
	case "3:4":
		return "960x1280"
	case "21:9":
		return "1792x768"
	default:
		if isPixelSizeLiteral(clean) {
			return clean
		}
		return "1024x1024"
	}
}

func isPixelSizeLiteral(s string) bool {
	left, right, ok := strings.Cut(s, "x")
	if !ok || left == "" || right == "" {
		return false
	}
	w, errW := strconv.Atoi(left)
	h, errH := strconv.Atoi(right)
	return errW == nil && errH == nil && w > 0 && h > 0
}

// LastProgressPayload 从换行分隔的实时输出日志中提取最后一行合法的 ProgressPayload。
func LastProgressPayload(raw string) (ProgressPayload, bool) {
	if strings.TrimSpace(raw) == "" {
		return ProgressPayload{}, false
	}
	lines := strings.Split(raw, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		var p ProgressPayload
		if json.Unmarshal([]byte(line), &p) == nil && (p.Stage != "" || p.Count > 0 || p.Model != "" || p.StartedAt > 0) {
			return p, true
		}
	}
	return ProgressPayload{}, false
}

// ClassifyErrorMessage 基于协议错误码与上游错误文本分类生图失败原因（billing / key / blocked）。
func ClassifyErrorMessage(code pluginapi.Code, message string, retryAfterMs int64) *ErrorInfo {
	detail := truncateRunes(strings.TrimSpace(message), maxErrorDetailRunes)
	if detail == "" && code == "" {
		return nil
	}
	if detail == "" {
		detail = string(code)
	}
	if retryAfterMs < 0 {
		retryAfterMs = 0
	}
	low := strings.ToLower(detail)

	if isPolicyBlockedError(low) {
		return &ErrorInfo{
			Hint:    ErrorHintBlocked,
			Summary: detail,
			Detail:  detail,
		}
	}
	if isBillingOrQuotaError(code, low) {
		return &ErrorInfo{
			Hint:         ErrorHintBilling,
			Summary:      detail,
			Detail:       detail,
			RetryAfterMs: retryAfterMs,
		}
	}
	if isAuthOrKeyError(code, low) {
		return &ErrorInfo{
			Hint:    ErrorHintKey,
			Summary: detail,
			Detail:  detail,
		}
	}
	return &ErrorInfo{
		Summary:      detail,
		Detail:       detail,
		RetryAfterMs: retryAfterMs,
	}
}

// ClassifyToolError 将上游生图错误（含 *pluginapi.Error 与普通错误）映射为结构化 ErrorInfo。
func ClassifyToolError(err error) *ErrorInfo {
	if err == nil {
		return nil
	}
	var perr *pluginapi.Error
	if errors.As(err, &perr) && perr != nil {
		msg := strings.TrimSpace(perr.Message)
		if msg == "" {
			msg = perr.Error()
		}
		return ClassifyErrorMessage(perr.Code, msg, int64(perr.RetryAfterMs))
	}
	return ClassifyErrorMessage("", err.Error(), 0)
}

func isPolicyBlockedError(low string) bool {
	for _, kw := range []string{
		"content_policy", "content policy", "safety", "moderation",
		"nsfw", "rejected", "blocked", "prohibited", "policy violation",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func isBillingOrQuotaError(code pluginapi.Code, low string) bool {
	if code == pluginapi.CodeQuotaExceeded {
		return true
	}
	for _, kw := range []string{
		"insufficient_quota", "billing", "rate_limit", "rate limit",
		"quota exceeded", "quota_exceeded", "too many requests",
		"429", "402", "payment required", "out of credits",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func isAuthOrKeyError(code pluginapi.Code, low string) bool {
	if code == pluginapi.CodePermissionDenied || code == pluginapi.CodeUntrusted {
		return true
	}
	for _, kw := range []string{
		"invalid_api_key", "invalid api key", "unauthorized",
		"authentication", "forbidden", "401", "403", "api key",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	count := 0
	for idx := range s {
		if count == maxRunes {
			return s[:idx]
		}
		count++
	}
	return s
}

// input.go 负责将 Plume 回合文本与媒体附件列表转换为 Codex turn/start 所需的 UserInput 数组。
package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/translator"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

var (
	supportedLocalImageExts = map[string]bool{
		".png":  true,
		".jpg":  true,
		".jpeg": true,
		".gif":  true,
		".webp": true,
	}
	supportedImageMIMEs = map[string]bool{
		"image/png":  true,
		"image/jpeg": true,
		"image/jpg":  true,
		"image/gif":  true,
		"image/webp": true,
	}
	reWindowsAbsPath    = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
	reHTTPURI           = regexp.MustCompile(`(?i)^https?://`)
	reFileURI           = regexp.MustCompile(`(?i)^file://`)
	rePlumeMediaURI     = regexp.MustCompile(`(?i)^plume-media://`)
	reTitleThinkBlock   = regexp.MustCompile(`(?is)<think>.*?</think>`)
	reTitlePrefix       = regexp.MustCompile(`(?i)^(?:对话标题|会话标题|标题|title|session\s+title|chat\s+title)\s*[:：\-—]\s*`)
	reTitleMarkdownLead = regexp.MustCompile(`^[#>*\-\s]+`)
	reTitleWS           = regexp.MustCompile(`\s+`)
)

// BuildCodexUserInput 清洗文本并按栅格图片白名单转换附件，不支持的格式（如 .svg、plume-media://）追加为文本说明。
func BuildCodexUserInput(text string, attachments []pluginapi.MediaRef) []map[string]any {
	return BuildCodexUserInputWithMedia(context.Background(), text, attachments, nil)
}

// BuildCodexUserInputWithMedia 在保留本地/HTTP 图片路径直传的同时，支持通过 media.rw 读取沙箱 MediaURI 转为 data URL 图像块。
func BuildCodexUserInputWithMedia(ctx context.Context, text string, attachments []pluginapi.MediaRef, reader MediaReader) []map[string]any {
	baseText := translator.SanitizeUTF8(text)
	var mediaInputs []map[string]any
	var fallbackNotes []string

	tryReadMediaURI := func(att pluginapi.MediaRef, mimeType string) bool {
		mURI := strings.TrimSpace(att.MediaURI)
		if reader == nil || mURI == "" {
			return false
		}
		if norm := normalizeMIME(mimeType); norm != "" && !supportedImageMIMEs[norm] {
			return false
		}
		raw, readMime, tooLarge, err := reader.ReadMedia(ctx, mURI)
		if err != nil || tooLarge || len(raw) == 0 {
			return false
		}
		actualMime := normalizeMIME(readMime)
		if actualMime == "" {
			actualMime = normalizeMIME(mimeType)
		}
		if !supportedImageMIMEs[actualMime] {
			return false
		}
		dataURL := "data:" + actualMime + ";base64," + base64.StdEncoding.EncodeToString(raw)
		mediaInputs = append(mediaInputs, map[string]any{"type": "image", "url": dataURL})
		return true
	}

	for _, att := range attachments {
		uri := strings.TrimSpace(att.URI)
		mimeType := strings.TrimSpace(att.MimeType)
		if uri == "" {
			if !tryReadMediaURI(att, mimeType) && strings.TrimSpace(att.MediaURI) != "" {
				fallbackNotes = append(fallbackNotes, formatFallbackAttachmentNote(att))
			}
			continue
		}

		if rePlumeMediaURI.MatchString(uri) {
			if !tryReadMediaURI(att, mimeType) {
				fallbackNotes = append(fallbackNotes, formatFallbackAttachmentNote(att))
			}
			continue
		}
		if reHTTPURI.MatchString(uri) {
			if isSupportedImageAttachment(uri, mimeType, false) {
				mediaInputs = append(mediaInputs, map[string]any{"type": "image", "url": uri})
			} else {
				fallbackNotes = append(fallbackNotes, formatFallbackAttachmentNote(att))
			}
			continue
		}
		if reFileURI.MatchString(uri) {
			if localPath, ok := fileURIToLocalPath(uri); ok && isSupportedImageAttachment(localPath, mimeType, true) {
				mediaInputs = append(mediaInputs, map[string]any{"type": "localImage", "path": localPath})
			} else if !tryReadMediaURI(att, mimeType) {
				fallbackNotes = append(fallbackNotes, formatFallbackAttachmentNote(att))
			}
			continue
		}
		if isAbsoluteLocalPath(uri) {
			if isSupportedImageAttachment(uri, mimeType, true) {
				mediaInputs = append(mediaInputs, map[string]any{"type": "localImage", "path": uri})
			} else {
				fallbackNotes = append(fallbackNotes, formatFallbackAttachmentNote(att))
			}
			continue
		}
		if !tryReadMediaURI(att, mimeType) {
			fallbackNotes = append(fallbackNotes, formatFallbackAttachmentNote(att))
		}
	}

	noteBlock := ""
	if len(fallbackNotes) > 0 {
		noteBlock = translator.SanitizeUTF8(strings.Join(fallbackNotes, "\n"))
	}
	combined := baseText
	if baseText != "" && noteBlock != "" {
		combined = baseText + "\n\n" + noteBlock
	} else if baseText == "" {
		combined = noteBlock
	}

	inputs := make([]map[string]any, 0, 1+len(mediaInputs))
	if combined != "" || len(mediaInputs) == 0 {
		inputs = append(inputs, map[string]any{"type": "text", "text": combined})
	}
	inputs = append(inputs, mediaInputs...)
	return inputs
}

func isSupportedImageAttachment(uri, mimeType string, isLocal bool) bool {
	normMime := normalizeMIME(mimeType)
	ext := extractPathExtension(uri)
	if isLocal {
		if ext != "" {
			if !supportedLocalImageExts[ext] {
				return false
			}
			if normMime != "" && !supportedImageMIMEs[normMime] {
				return false
			}
			return true
		}
		return normMime != "" && supportedImageMIMEs[normMime]
	}
	if normMime != "" {
		if !supportedImageMIMEs[normMime] {
			return false
		}
		if ext != "" && !supportedLocalImageExts[ext] {
			return false
		}
		return true
	}
	return ext != "" && supportedLocalImageExts[ext]
}

func normalizeMIME(raw string) string {
	if idx := strings.IndexByte(raw, ';'); idx >= 0 {
		raw = raw[:idx]
	}
	return strings.ToLower(strings.TrimSpace(raw))
}

func extractPathExtension(uriOrPath string) string {
	clean := uriOrPath
	if idx := strings.IndexAny(clean, "?#"); idx >= 0 {
		clean = clean[:idx]
	}
	clean = strings.ReplaceAll(clean, `\`, "/")
	base := path.Base(clean)
	dot := strings.LastIndexByte(base, '.')
	if dot <= 0 {
		return ""
	}
	return strings.ToLower(base[dot:])
}

func isAbsoluteLocalPath(v string) bool {
	return strings.HasPrefix(v, "/") || reWindowsAbsPath.MatchString(v)
}

func fileURIToLocalPath(rawURI string) (string, bool) {
	u, err := url.Parse(rawURI)
	if err != nil || !strings.EqualFold(u.Scheme, "file") {
		return "", false
	}
	// 兼容 Windows file://C:/... 形式（url.Parse 会将盘符解析为 Host="C:"）。
	if len(u.Host) == 2 && u.Host[1] == ':' && ((u.Host[0] >= 'A' && u.Host[0] <= 'Z') || (u.Host[0] >= 'a' && u.Host[0] <= 'z')) {
		if u.Path == "" {
			return "", false
		}
		return u.Host + u.Path, true
	}
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		return "", false
	}
	p := u.Path
	if p == "" {
		return "", false
	}
	// Windows file:///C:/... 规范去掉前导斜杠。
	if len(p) >= 3 && p[0] == '/' && reWindowsAbsPath.MatchString(p[1:]) {
		p = p[1:]
	}
	return p, true
}

func formatFallbackAttachmentNote(att pluginapi.MediaRef) string {
	uri := translator.SanitizeUTF8(strings.TrimSpace(att.URI))
	if uri == "" {
		uri = translator.SanitizeUTF8(strings.TrimSpace(att.MediaURI))
	}
	mime := translator.SanitizeUTF8(strings.TrimSpace(att.MimeType))
	alt := translator.SanitizeUTF8(strings.TrimSpace(att.Alt))
	var b strings.Builder
	fmt.Fprintf(&b, "[附件: %s", uri)
	if mime != "" {
		fmt.Fprintf(&b, " (%s)", mime)
	}
	if alt != "" {
		fmt.Fprintf(&b, " - %s", alt)
	}
	b.WriteByte(']')
	return b.String()
}

func splitCodexTitlePayload(text, displayText string) (string, string) {
	var parsed struct {
		UserMessage      string `json:"userMessage"`
		AssistantMessage string `json:"assistantMessage"`
	}
	if strings.HasPrefix(strings.TrimSpace(text), "{") && json.Unmarshal([]byte(text), &parsed) == nil && parsed.UserMessage != "" {
		return parsed.UserMessage, parsed.AssistantMessage
	}
	if strings.TrimSpace(text) != "" {
		return text, displayText
	}
	return displayText, ""
}

func buildCodexTitlePrompt(userMsg, assistantMsg string) string {
	u := truncateTitleRunes(strings.TrimSpace(userMsg), maxTitleInputRunes)
	a := truncateTitleRunes(strings.TrimSpace(assistantMsg), maxTitleInputRunes)
	var b strings.Builder
	b.WriteString("请根据以下对话内容生成一个简短的纯文本对话标题（不超过 18 个字，与用户语言一致）。只输出标题文本，不要加引号、序号、Markdown 或任何解释。\n\n用户：")
	b.WriteString(u)
	if a != "" {
		b.WriteString("\n\n助手：")
		b.WriteString(a)
	}
	return b.String()
}

func cleanCodexSessionTitle(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	s := reTitleThinkBlock.ReplaceAllString(raw, "")
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") {
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			s = s[idx+1:]
		}
		if end := strings.Index(s, "```"); end >= 0 {
			s = s[:end]
		}
	}
	for _, line := range strings.Split(s, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			s = trimmed
			break
		}
	}
	s = reTitleMarkdownLead.ReplaceAllString(s, "")
	s = reTitlePrefix.ReplaceAllString(s, "")
	s = strings.TrimSpace(s)
	s = strings.Trim(s, `"'“”‘’《》「」『』*_`+"`")
	s = reTitleWS.ReplaceAllString(strings.TrimSpace(s), " ")
	s = strings.TrimRight(s, "。.!！?？;；:：,，")
	runes := []rune(strings.TrimSpace(s))
	if len(runes) < minTitleOutputRunes {
		return ""
	}
	if len(runes) > maxTitleOutputRunes {
		return strings.TrimSpace(string(runes[:maxTitleOutputRunes]))
	}
	return string(runes)
}

func truncateTitleRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

type turnCompletedInfo struct {
	turnID         string
	status         string
	errorMsg       string
	codexErrorInfo any
}

func extractTurnIDFromParams(params map[string]any) string {
	if params == nil {
		return ""
	}
	if s := strings.TrimSpace(strVal(params["turnId"])); s != "" {
		return s
	}
	if turn, ok := params["turn"].(map[string]any); ok {
		if s := strings.TrimSpace(strVal(turn["id"])); s != "" {
			return s
		}
	}
	return ""
}

func extractTurnCompletedInfo(params map[string]any) turnCompletedInfo {
	info := turnCompletedInfo{status: "completed"}
	if params == nil {
		return info
	}
	info.turnID = extractTurnIDFromParams(params)
	src := params
	if turn, ok := params["turn"].(map[string]any); ok {
		src = turn
	}
	if s := strings.TrimSpace(strVal(src["status"])); s != "" {
		info.status = s
	}
	if rawErr := src["error"]; rawErr != nil {
		info.errorMsg = formatRawTurnError(rawErr)
		if rec, ok := rawErr.(map[string]any); ok {
			info.codexErrorInfo = rec["codexErrorInfo"]
		}
	}
	return info
}

func extractResolvedRequestID(params map[string]any) (protocol.RPCID, bool) {
	if params == nil {
		return protocol.RPCID{}, false
	}
	rawVal, ok := params["requestId"]
	if !ok {
		rawVal, ok = params["id"]
	}
	if !ok || rawVal == nil {
		return protocol.RPCID{}, false
	}
	b, err := json.Marshal(rawVal)
	if err != nil {
		return protocol.RPCID{}, false
	}
	return protocol.ParseRPCID(b)
}

func formatRawTurnError(raw any) string {
	if raw == nil {
		return ""
	}
	if s, ok := raw.(string); ok {
		return translator.FormatCodexError(&translator.TurnError{Message: s}).Message
	}
	if rec, ok := raw.(map[string]any); ok {
		te := &translator.TurnError{
			Message:           strVal(rec["message"]),
			CodexErrorInfo:    rec["codexErrorInfo"],
			AdditionalDetails: strVal(rec["additionalDetails"]),
		}
		return translator.FormatCodexError(te).Message
	}
	return ""
}

func isAbortErr(ctx context.Context, err error) bool {
	if ctx != nil && ctx.Err() != nil {
		return true
	}
	return errors.Is(err, context.Canceled)
}

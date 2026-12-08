// session_context.go 实现宿主上下文向 Codex 的适配：首轮交接摘要拼装、media.rw 分块读图与回合辅助参数归一。
package engine

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/translator"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	maxAttachmentImageBytes = 16 * 1024 * 1024
	mediaReadChunkBytes     = 180 * 1024
)

// MediaReader 抽象按 mediaURI 只读读取受控附件字节的能力（由 SDKTurnRun 通过 media.rw 实现）。
type MediaReader interface {
	ReadMedia(ctx context.Context, uri string) (data []byte, mime string, tooLarge bool, err error)
}

func stripParamKey(params map[string]any, drop string) map[string]any {
	out := make(map[string]any, len(params))
	for k, v := range params {
		if k != drop {
			out[k] = v
		}
	}
	return out
}

func hashShortString(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(trimmed))
	return hex.EncodeToString(sum[:8])
}

// PrependBriefingToUserText 在新建线程（如 fork 或中途切入 Codex）首轮时，将交接摘要前置到用户输入。
// 当用户以 `/` 显式发起斜杠命令时不加前缀，避免破坏斜杠命令解析。
func PrependBriefingToUserText(userText, briefing string, shouldDeliver bool) (string, bool) {
	if !shouldDeliver {
		return userText, false
	}
	b := strings.TrimSpace(briefing)
	if b == "" {
		return userText, false
	}
	if strings.HasPrefix(strings.TrimSpace(userText), "/") {
		return userText, false
	}
	block := "<plume_context_briefing>\n" + translator.SanitizeUTF8(b) + "\n</plume_context_briefing>"
	if strings.TrimSpace(userText) == "" {
		return block, true
	}
	return block + "\n\n" + userText, true
}

func readMediaChunkedViaHost(ctx context.Context, h *pluginsdk.Host, uri string) ([]byte, string, bool, error) {
	if h == nil || strings.TrimSpace(uri) == "" {
		return nil, "", false, nil
	}
	var (
		offset   int
		buf      []byte
		mimeType string
	)
	for {
		payload, err := json.Marshal(map[string]any{
			"mediaRef": uri,
			"uri":      uri,
			"offset":   offset,
			"maxBytes": mediaReadChunkBytes,
		})
		if err != nil {
			return nil, "", false, err
		}
		res, err := h.Capability(ctx, pluginapi.CapMediaRW, "read", "", "", payload)
		if err != nil {
			return nil, "", false, err
		}
		var chunk struct {
			MIME       string `json:"mime"`
			MimeType   string `json:"mimeType"`
			DataBase64 string `json:"dataBase64"`
			Size       int    `json:"size"`
			NextOffset int    `json:"nextOffset"`
			EOF        bool   `json:"eof"`
		}
		if err := json.Unmarshal(res.Data, &chunk); err != nil {
			return nil, "", false, err
		}
		if chunk.Size > maxAttachmentImageBytes {
			return nil, "", true, nil
		}
		if mimeType == "" {
			mimeType = strings.TrimSpace(chunk.MimeType)
			if mimeType == "" {
				mimeType = strings.TrimSpace(chunk.MIME)
			}
		}
		if chunk.DataBase64 != "" {
			decoded, derr := base64.StdEncoding.DecodeString(chunk.DataBase64)
			if derr != nil {
				return nil, "", false, derr
			}
			if len(buf)+len(decoded) > maxAttachmentImageBytes {
				return nil, "", true, nil
			}
			buf = append(buf, decoded...)
		}
		if chunk.EOF || chunk.NextOffset <= offset {
			break
		}
		offset = chunk.NextOffset
	}
	return buf, mimeType, false, nil
}

func normalizeCWDForCompare(raw string) string {
	norm := strings.TrimSpace(raw)
	if norm == "" {
		return ""
	}
	if reWindowsAbsPath.MatchString(norm) {
		norm = strings.ReplaceAll(norm, `\`, "/")
		norm = strings.ToLower(norm[:1]) + norm[1:]
		if len(norm) > 3 {
			norm = strings.TrimRight(norm, "/")
		}
		return norm
	}
	if len(norm) > 1 {
		norm = strings.TrimRight(norm, "/")
	}
	return norm
}

func normalizeServiceTier(raw any) (string, bool) {
	s, ok := raw.(string)
	if !ok {
		return "", false
	}
	lower := strings.ToLower(strings.TrimSpace(s))
	switch lower {
	case "priority", "fast":
		return "fast", true
	case "default", "flex", "ultrafast":
		return lower, true
	default:
		return "", false
	}
}

func resolveValidatedEffort(requested, settingsDefault string, meta *CachedModelMeta) string {
	cand := normalizeEffortSetting(requested)
	if cand == "" {
		cand = normalizeEffortSetting(settingsDefault)
	}
	if cand == "" && meta != nil {
		cand = meta.DefaultEffort
	}
	if cand == "" {
		return ""
	}
	if meta != nil && len(meta.SupportedEfforts) > 0 {
		for _, e := range meta.SupportedEfforts {
			if e == cand {
				return cand
			}
		}
		if meta.DefaultEffort != "" {
			for _, e := range meta.SupportedEfforts {
				if e == meta.DefaultEffort {
					return meta.DefaultEffort
				}
			}
		}
		return meta.SupportedEfforts[0]
	}
	return cand
}

func normalizeEffortSetting(raw string) string {
	norm := strings.ToLower(strings.TrimSpace(raw))
	if norm == "" || norm == "auto" {
		return ""
	}
	if validReasoningEfforts[norm] {
		return norm
	}
	return ""
}

const maxServerOverloadRetries = 3

type hostExtendedOps interface {
	GetCachedConfig() (protocol.EffectiveConfigSummary, bool)
	ListBackgroundTerminals(ctx context.Context, threadID, codexVersion string) ([]protocol.BackgroundTerminal, error)
	TerminateBackgroundTerminals(ctx context.Context, threadID, codexVersion string) int
	CleanBackgroundTerminals(ctx context.Context, threadID, codexVersion string)
	UpdateThreadSettings(ctx context.Context, threadID string, patch map[string]any, codexVersion string) error
	SetThreadName(ctx context.Context, threadID, name, codexVersion string) error
}

func resolveTurnSummaryParam(h SessionHost) (string, bool) {
	if ext, ok := h.(hostExtendedOps); ok {
		if cfg, has := ext.GetCachedConfig(); has && cfg.IsThirdPartyProvider() {
			if cfg.ReasoningSummary != "" {
				return cfg.ReasoningSummary, true
			}
			return "", false
		}
	}
	return "auto", true
}

func isServerOverloadedTurn(st turnTerminalState) bool {
	if st.kind != "completed" || st.status != "failed" {
		return false
	}
	tag := strings.ToLower(strings.TrimSpace(protocol.CodexErrorInfoTag(st.codexErrorInfo)))
	if tag == "serveroverloaded" || tag == "server_overloaded" {
		return true
	}
	lower := strings.ToLower(st.errorMsg)
	return strings.Contains(lower, "serveroverloaded") || strings.Contains(lower, "server_overloaded")
}

func waitRetryDelay(ctx context.Context, transportErrCh <-chan struct{}, delay time.Duration) bool {
	if delay <= 0 {
		select {
		case <-transportErrCh:
			return false
		default:
			return ctx == nil || ctx.Err() == nil
		}
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	if ctx == nil {
		select {
		case <-timer.C:
			return true
		case <-transportErrCh:
			return false
		}
	}
	select {
	case <-timer.C:
		return true
	case <-transportErrCh:
		return false
	case <-ctx.Done():
		return false
	}
}

func parseThreadResponse(raw json.RawMessage, fallbackID string) ensuredThreadResult {
	var rec map[string]any
	_ = json.Unmarshal(raw, &rec)
	tid := ""
	if thread, ok := rec["thread"].(map[string]any); ok {
		tid = strings.TrimSpace(strVal(thread["id"]))
	}
	if tid == "" {
		tid = strings.TrimSpace(strVal(rec["threadId"]))
	}
	if tid == "" {
		tid = fallbackID
	}
	model := strings.TrimSpace(strVal(rec["model"]))
	if model == "" {
		if thread, ok := rec["thread"].(map[string]any); ok {
			model = strings.TrimSpace(strVal(thread["model"]))
		}
	}
	tier, hasTier := normalizeServiceTier(rec["serviceTier"])
	return ensuredThreadResult{threadID: tid, model: model, serviceTier: tier, hasTier: hasTier}
}

func (c *SessionCoordinator) persistThreadState(ctx context.Context, store KVStore, threadID, cwd, model, effort, mcpFP string, mcpNames []string, devInstrHash string, briefingDelivered bool) {
	if store == nil {
		return
	}
	var existingTurnIDs []string
	if raw, found, gerr := store.Get(ctx, SessionThreadStateKey); gerr == nil && found && len(raw) > 0 {
		var prev StoredThreadState
		if json.Unmarshal(raw, &prev) == nil && strings.TrimSpace(prev.ThreadID) == strings.TrimSpace(threadID) {
			existingTurnIDs = prev.TurnIDs
		}
	}
	if err := store.Set(ctx, SessionThreadStateKey, StoredThreadState{
		ThreadID: threadID, CWD: cwd, Model: model, Effort: effort,
		MCPFingerprint: mcpFP, MCPServerNames: append([]string(nil), mcpNames...),
		DevInstrHash: devInstrHash, BriefingDelivered: briefingDelivered,
		TurnIDs: append([]string(nil), existingTurnIDs...), UpdatedAtMs: time.Now().UnixMilli(),
	}); err != nil && c.logger != nil {
		c.logger.Warn("Failed to persist codex session thread state", "threadId", threadID, "error", err.Error())
	}
}

func makeChildNotificationCallback(
	enqueue func(func()),
	transMu interface {
		Lock()
		Unlock()
	},
	trans *translator.TurnTranslator,
	logger interface{ Warn(msg string, kv ...any) },
	threadID, turnID string,
) func(childTID, method string, params map[string]any) {
	return func(childTID, method string, params map[string]any) {
		enqueue(func() {
			transMu.Lock()
			err := trans.HandleChildNotification(childTID, method, params)
			transMu.Unlock()
			if err != nil && logger != nil {
				logger.Warn("Codex child notification handler error", "threadId", threadID, "childThreadId", childTID, "turnId", turnID, "error", err.Error())
			}
		})
	}
}

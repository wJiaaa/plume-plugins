// session_context.go 实现宿主上下文向 Codex 的适配：HTTP MCP 配置映射与指纹、首轮交接摘要拼装与 media.rw 分块读图。
package engine

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strconv"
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

// BuildCodexMCPConfig 将宿主透传的 HTTP MCP 服务器列表映射为 Codex 点分键 `mcp_servers.<name>` 覆盖对象，
// 仅增改指定服务器而不覆盖用户 ~/.codex/config.toml 中原有的其他 MCP 服务器，同时返回不含敏感头明文的指纹。
func BuildCodexMCPConfig(servers []pluginapi.EngineMCPServer) (map[string]any, string) {
	cfg, fp, _ := BuildCodexMCPConfigWithNames(servers)
	return cfg, fp
}

// BuildCodexMCPConfigWithNames 与 BuildCodexMCPConfig 相同，并额外返回排序去重后的服务器名列表。
func BuildCodexMCPConfigWithNames(servers []pluginapi.EngineMCPServer) (map[string]any, string, []string) {
	if len(servers) == 0 {
		return nil, "", nil
	}
	type normalizedServer struct {
		key     string
		rawURL  string
		headers map[string]string
	}
	byName := make(map[string]normalizedServer, len(servers))
	for _, srv := range servers {
		name := strings.TrimSpace(srv.Name)
		rawURL := strings.TrimSpace(srv.URL)
		if name == "" || rawURL == "" {
			continue
		}
		cfgKey, ok := formatMCPConfigKey(name)
		if !ok {
			continue
		}
		var hdrs map[string]string
		if len(srv.Headers) > 0 {
			hdrs = make(map[string]string, len(srv.Headers))
			for k, v := range srv.Headers {
				tk := strings.TrimSpace(k)
				if tk != "" {
					hdrs[tk] = v
				}
			}
			if len(hdrs) == 0 {
				hdrs = nil
			}
		}
		byName[name] = normalizedServer{key: cfgKey, rawURL: rawURL, headers: hdrs}
	}
	if len(byName) == 0 {
		return nil, "", nil
	}
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	sort.Strings(names)

	cfg := make(map[string]any, len(names))
	fpEntries := make([]string, 0, len(names))
	for _, name := range names {
		item := byName[name]
		entry := map[string]any{"url": item.rawURL}
		var fpBuf strings.Builder
		fpBuf.WriteString(name)
		fpBuf.WriteByte('\x00')
		fpBuf.WriteString(item.rawURL)
		if len(item.headers) > 0 {
			entry["http_headers"] = item.headers
			hkeys := make([]string, 0, len(item.headers))
			for k := range item.headers {
				hkeys = append(hkeys, k)
			}
			sort.Strings(hkeys)
			for _, k := range hkeys {
				fpBuf.WriteByte('\x01')
				fpBuf.WriteString(k)
				fpBuf.WriteByte('\x02')
				fpBuf.WriteString(item.headers[k])
			}
		}
		cfg[item.key] = entry
		fpEntries = append(fpEntries, fpBuf.String())
	}
	sum := sha256.Sum256([]byte(strings.Join(fpEntries, "\n")))
	return cfg, hex.EncodeToString(sum[:8]), names
}

func formatMCPConfigKey(name string) (string, bool) {
	if name == "" || containsControlChar(name) {
		return "", false
	}
	bare := true
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			bare = false
			break
		}
	}
	if bare {
		return "mcp_servers." + name, true
	}
	return "mcp_servers." + strconv.Quote(name), true
}

func mergeDisabledMCPConfig(currentCfg map[string]any, currentNames, prevNames []string) (map[string]any, bool) {
	if len(prevNames) == 0 {
		return currentCfg, false
	}
	active := make(map[string]bool, len(currentNames))
	for _, n := range currentNames {
		active[n] = true
	}
	var removed []string
	for _, old := range prevNames {
		if old != "" && !active[old] {
			removed = append(removed, old)
		}
	}
	if len(removed) == 0 {
		return currentCfg, false
	}
	merged := make(map[string]any, len(currentCfg)+len(removed))
	for k, v := range currentCfg {
		merged[k] = v
	}
	for _, old := range removed {
		if key, ok := formatMCPConfigKey(old); ok {
			merged[key] = map[string]any{"enabled": false}
		}
	}
	return merged, true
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

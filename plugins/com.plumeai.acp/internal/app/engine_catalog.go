// engine_catalog.go 负责将各 ACP 槽位发现的模型与斜杠命令转换为严格满足 v2.3 协议 Schema 的引擎元数据，
// 按真实 engineID 标注并执行跨槽位总量上限（模型 <= 256、命令 <= 128）及 256 KiB 载荷双预算清洗。
package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	maxEngineModels       = 256
	maxEngineCommands     = 128
	maxModelNameRunes     = 128
	maxThinkingOptions    = 16
	maxThinkingIDRunes    = 64
	maxThinkingLabelRunes = 80
	maxCommandNameRunes   = 64
	maxCommandDescRunes   = 256
	maxCommandHintRunes   = 128
)

func toEngineModels(engineID string, models []antigravity.DiscoveredModel) []pluginapi.EngineModel {
	eid := strings.ToLower(strings.TrimSpace(engineID))
	if eid == "" {
		eid = presets.EngineAntigravity
	}
	limit := len(models)
	if limit > maxEngineModels {
		limit = maxEngineModels
	}
	out := make([]pluginapi.EngineModel, 0, limit)
	for _, m := range models[:limit] {
		modelID := sanitizeDisplayText(m.ID, maxModelNameRunes)
		if modelID == "" {
			continue
		}
		name := sanitizeDisplayText(m.Name, maxModelNameRunes)
		if name == "" {
			name = modelID
		}
		em := pluginapi.EngineModel{
			EngineID:         eid,
			ModelID:          modelID,
			Name:             name,
			ContextWindow:    m.ContextWindow,
			SupportsThinking: len(m.ThinkingOptions) > 0,
			SupportsImages:   m.SupportsVision,
			SupportsTools:    true,
		}
		if len(m.ThinkingOptions) > 0 {
			optLimit := len(m.ThinkingOptions)
			if optLimit > maxThinkingOptions {
				optLimit = maxThinkingOptions
			}
			em.ThinkingOptions = make([]pluginapi.EngineThinkingOption, 0, optLimit)
			for _, lv := range m.ThinkingOptions[:optLimit] {
				id := sanitizeDisplayText(lv, maxThinkingIDRunes)
				if id == "" {
					continue
				}
				label := sanitizeDisplayText(thinkingLabel(id), maxThinkingLabelRunes)
				if label == "" {
					label = id
				}
				em.ThinkingOptions = append(em.ThinkingOptions, pluginapi.EngineThinkingOption{
					ID:        id,
					Label:     label,
					IsDefault: lv == m.DefaultThinking,
				})
			}
		}
		out = append(out, em)
	}
	return out
}

func catalogFromSnapshot(engineID string, snap enginekit.CatalogSnapshot) antigravity.DiscoveredCatalog {
	models := make([]antigravity.DiscoveredModel, 0, len(snap.Models))
	for _, m := range snap.Models {
		thinkOpts := make([]string, 0, len(m.ThinkingOptions))
		defThink := ""
		for _, opt := range m.ThinkingOptions {
			thinkOpts = append(thinkOpts, opt.ID)
			if opt.IsDefault && defThink == "" {
				defThink = opt.ID
			}
		}
		models = append(models, antigravity.DiscoveredModel{
			ID:              m.ModelID,
			Name:            m.Name,
			ThinkingOptions: thinkOpts,
			DefaultThinking: defThink,
			ContextWindow:   m.ContextWindow,
			SupportsVision:  m.SupportsImages,
		})
	}
	return antigravity.DiscoveredCatalog{
		SchemaVersion: snap.SchemaVersion,
		EngineID:      engineID,
		Fingerprint:   snap.Fingerprint,
		Version:       snap.Version,
		Models:        models,
		Commands:      slashCommandsFromEngine(snap.Commands),
		FetchedAtMs:   snap.FetchedAtMs,
	}
}

func slashCommandsFromEngine(cmds []pluginapi.EngineSlashCommand) []acpkit.SlashCommand {
	if len(cmds) == 0 {
		return nil
	}
	out := make([]acpkit.SlashCommand, 0, len(cmds))
	for _, c := range cmds {
		item := acpkit.SlashCommand{
			Name:        c.Name,
			Description: c.Description,
		}
		if c.ArgumentHint != "" {
			item.Input = &acpkit.SlashCommandInput{Hint: c.ArgumentHint}
		}
		out = append(out, item)
	}
	return out
}

func toEngineSlashCommands(engineID string, dialect acpkit.Dialect, cmds []acpkit.SlashCommand) []pluginapi.EngineSlashCommand {
	eid := strings.ToLower(strings.TrimSpace(engineID))
	if eid == "" {
		eid = presets.EngineAntigravity
	}
	filtered := cmds
	if dialect != nil {
		filtered = dialect.FilterSlashCommands(cmds)
	} else {
		filtered = antigravity.FilterSlashCommands(cmds)
	}
	capLimit := min(len(filtered), min(maxEngineCommands, pluginapi.MaxEngineSlashCommands))
	out := make([]pluginapi.EngineSlashCommand, 0, capLimit)
	seen := make(map[string]struct{}, len(filtered))
	for _, c := range filtered {
		if len(out) >= maxEngineCommands || len(out) >= pluginapi.MaxEngineSlashCommands {
			break
		}
		name := sanitizeSlashCommandName(c.Name)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		item := pluginapi.EngineSlashCommand{
			EngineID:    eid,
			Name:        name,
			Description: sanitizeDisplayText(c.Description, maxCommandDescRunes),
		}
		if c.Input != nil {
			item.ArgumentHint = sanitizeDisplayText(c.Input.Hint, maxCommandHintRunes)
		}
		out = append(out, item)
	}
	return out
}

func sanitizeSlashCommandName(raw string) string {
	s := strings.TrimLeft(strings.TrimSpace(raw), "/")
	if s == "" {
		return ""
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if r == utf8.RuneError || r < 0x20 || r == 0x7f || unicode.IsSpace(r) || unicode.IsControl(r) {
			return ""
		}
		if n >= maxCommandNameRunes {
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

func sanitizeDisplayText(raw string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if !utf8.ValidString(raw) {
		raw = strings.ToValidUTF8(raw, "")
	}
	var b strings.Builder
	b.Grow(min(len(raw), maxRunes*4))
	prevSpace := true
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) || unicode.IsSpace(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	clean := strings.TrimSpace(b.String())
	if utf8.RuneCountInString(clean) <= maxRunes {
		return clean
	}
	runes := []rune(clean)
	if maxRunes <= 1 {
		return string(runes[:maxRunes])
	}
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}

func thinkingLabel(level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "low":
		return "Low"
	case "medium":
		return "Medium"
	case "high":
		return "High"
	case "xhigh", "max":
		return "Max"
	case "minimal":
		return "Minimal"
	case "off", "none", "disabled":
		return "Off"
	default:
		return level
	}
}

const (
	payloadTruncSuffix     = "\n[...truncated at 256 KiB protocol limit]"
	maxOpaqueRefBytes      = 128
	maxToolNameRunes       = 128
	maxDiffPathBytes       = 4096
	safePayloadJSONBudget  = pluginapi.MaxPayloadBytes - 4096
	safeEventSingleBudget  = pluginapi.MaxPayloadBytes - 4096
	safeResultSingleBudget = pluginapi.MaxPayloadBytes - 4096
)

func sanitizeOpaqueRef(raw string) string {
	clean := sanitizeDisplayText(raw, maxOpaqueRefBytes)
	if clean == "" {
		return ""
	}
	if len(clean) <= maxOpaqueRefBytes {
		return clean
	}
	sum := sha256.Sum256([]byte(raw))
	suffix := "-" + hex.EncodeToString(sum[:6])
	head := sliceUTF8Bytes(clean, maxOpaqueRefBytes-len(suffix))
	return head + suffix
}

func truncatePayloadText(text string, maxRawBytes, maxJSONBytes int) string {
	if text == "" {
		return ""
	}
	if !utf8.ValidString(text) {
		text = strings.ToValidUTF8(text, "")
	}
	if len(text) <= maxRawBytes {
		if encoded, err := json.Marshal(text); err == nil && len(encoded) <= maxJSONBytes {
			return text
		}
	}
	sufJSON, _ := json.Marshal(payloadTruncSuffix)
	sufJSONBody := len(sufJSON) - 2
	jsonBodyMax := maxJSONBytes - 2
	if jsonBodyMax < 0 {
		jsonBodyMax = 0
	}
	if maxRawBytes <= len(payloadTruncSuffix) || jsonBodyMax <= sufJSONBody {
		return sliceUTF8AndJSONBytes(text, maxRawBytes, jsonBodyMax)
	}
	head := sliceUTF8AndJSONBytes(text, maxRawBytes-len(payloadTruncSuffix), jsonBodyMax-sufJSONBody)
	return head + payloadTruncSuffix
}

func sliceUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || s == "" {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func sliceUTF8AndJSONBytes(s string, maxUTF8, maxJSON int) string {
	usedUTF8, usedJSON, end := 0, 0, 0
	for i, r := range s {
		rLen := utf8.RuneLen(r)
		jLen := jsonEscapedRuneBytes(r)
		if usedUTF8+rLen > maxUTF8 || usedJSON+jLen > maxJSON {
			break
		}
		usedUTF8 += rLen
		usedJSON += jLen
		end = i + rLen
	}
	return s[:end]
}

func jsonEscapedRuneBytes(r rune) int {
	switch r {
	case '"', '\\', '\b', '\f', '\n', '\r', '\t':
		return 2
	case '<', '>', '&':
		return 6
	}
	if r < 0x20 {
		return 6
	}
	return utf8.RuneLen(r)
}

func sanitizeToolInputRaw(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	if len(raw) <= pluginapi.MaxPayloadBytes && json.Valid(raw) {
		return raw
	}
	fallback, _ := json.Marshal(map[string]any{
		"_truncated":    true,
		"originalBytes": len(raw),
	})
	return fallback
}

// sanitizeTurnEvent 确保所有流式事件严格满足 v2.3 DecodeEngineTurnEvent 256 KiB、前像枚举与字段合法性约束。
func sanitizeTurnEvent(ev pluginapi.EngineTurnEvent) pluginapi.EngineTurnEvent {
	ev = acpkit.SanitizeTurnEvent(ev)
	if ev.ToolCallID != "" {
		ev.ToolCallID = sanitizeOpaqueRef(ev.ToolCallID)
	}
	if ev.ToolName != "" {
		ev.ToolName = sanitizeDisplayText(ev.ToolName, maxToolNameRunes)
		if ev.ToolName == "" {
			ev.ToolName = "tool"
		}
	}
	if ev.DiffPath != "" {
		ev.DiffPath = strings.ReplaceAll(ev.DiffPath, "\x00", "")
		if len(ev.DiffPath) > maxDiffPathBytes {
			ev.DiffPath = sliceUTF8Bytes(ev.DiffPath, maxDiffPathBytes)
		}
	}
	ev.Text = truncatePayloadText(ev.Text, safeEventSingleBudget, safePayloadJSONBudget)
	ev.ToolOutput = truncatePayloadText(ev.ToolOutput, safeEventSingleBudget, safePayloadJSONBudget)
	ev.DiffOld = truncatePayloadText(ev.DiffOld, pluginapi.MaxEngineDiffBytes, safePayloadJSONBudget)
	ev.DiffNew = truncatePayloadText(ev.DiffNew, pluginapi.MaxEngineDiffBytes, safePayloadJSONBudget)
	ev.ToolInput = sanitizeToolInputRaw(ev.ToolInput)
	return ev
}

// sanitizeTurnResult 确保终态回合结果严格满足 v2.3 DecodeEngineTurnResult 256 KiB 载荷约束。
func sanitizeTurnResult(res pluginapi.EngineTurnResult) pluginapi.EngineTurnResult {
	res = acpkit.SanitizeTurnResult(res)
	res.Text = truncatePayloadText(res.Text, safeResultSingleBudget, safePayloadJSONBudget)
	res.Thinking = truncatePayloadText(res.Thinking, safeResultSingleBudget, safePayloadJSONBudget)
	res.ErrorMessage = truncatePayloadText(res.ErrorMessage, safeResultSingleBudget, safePayloadJSONBudget)
	return res
}

func appendBounded(buf *strings.Builder, chunk string) {
	if chunk == "" || buf.Len() >= maxStreamBufBytes {
		return
	}
	rem := maxStreamBufBytes - buf.Len()
	if len(chunk) > rem {
		chunk = sliceUTF8Bytes(chunk, rem)
	}
	buf.WriteString(chunk)
}

func extractChunkText(upd map[string]any) string {
	if c, ok := upd["content"].(map[string]any); ok {
		if t, ok := c["text"].(string); ok && t != "" {
			return t
		}
		switch strings.ToLower(strings.TrimSpace(strField(c, "type"))) {
		case "resource":
			if res, ok := c["resource"].(map[string]any); ok {
				if t := strField(res, "text"); t != "" {
					return t
				}
			}
		case "resource_link":
			if label := strField(c, "title", "name", "uri"); label != "" {
				return label
			}
		}
	}
	return strField(upd, "text", "delta")
}

func strField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func intField(m map[string]any, keys ...string) int {
	for _, k := range keys {
		switch v := m[k].(type) {
		case float64:
			if v >= 0 {
				return int(v)
			}
		case int:
			if v >= 0 {
				return v
			}
		case int64:
			if v >= 0 {
				return int(v)
			}
		}
	}
	return 0
}

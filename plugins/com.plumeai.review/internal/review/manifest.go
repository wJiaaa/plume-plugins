// manifest.go 定义 com.plumeai.review 的 v2 清单声明、工具 JSON Schema、
// native_settings 设置表单与 StartPaneItem 构造逻辑。
package review

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	pluginPriority        = 40
	settingsKVKey         = "settings"
	settingsDocID         = "settings"
	toolCardSlotID        = "review-brief-card"
	toolCardEntry         = "ui/BriefCard.tsx"
	toolLineSlotID        = "review-brief-tool-line"
	startPaneSlotID       = "review-intent"
	selectDefaultEffortID = "default_effort"
	openIntentActionID    = "open_intent"
	openPreviewActionID   = "open_preview"
	briefStateRPCMethod   = "brief.state"
	filePreviewTarget     = "file_preview"
	reviewCommandName     = "review"
	reviewCommandUsage    = "[target] [--effort low|medium|high] [--comment]"
	startPaneSubMaxRunes  = 120
)

var briefInputSchema = json.RawMessage(`{
	"type": "object",
	"properties": {
		"background": {
			"type": ["string", "array"],
			"items": {"type": "string"},
			"description": "Problem context, motivation, and goal of the changes under review."
		},
		"decisions": {
			"type": ["string", "array"],
			"items": {"type": "string"},
			"description": "Key design decisions, trade-offs, and constraints already agreed upon."
		},
		"implementation": {
			"type": ["string", "array"],
			"items": {"type": "string"},
			"description": "Concise summary of what was changed and how it works."
		},
		"files": {
			"type": ["array", "string"],
			"items": {"type": "string"},
			"description": "List of changed or target file paths included in this review."
		},
		"out_of_scope": {
			"type": ["string", "array"],
			"items": {"type": "string"},
			"description": "Explicitly excluded changes, deferred follow-ups, or areas reviewers should not flag."
		},
		"unverified": {
			"type": ["string", "array"],
			"items": {"type": "string"},
			"description": "Tests, environments, or edge cases not yet verified."
		},
		"focus": {
			"type": ["string", "array"],
			"items": {"type": "string"},
			"description": "Specific risks, invariants, or questions reviewers should prioritize."
		}
	},
	"required": ["background", "implementation"]
}`)

func buildBriefToolLineRaw() json.RawMessage {
	raw, err := json.Marshal(uischema.ToolLineRule{
		Tool:       BriefToolName,
		Verb:       manifestBriefVerbEN,
		VerbByLang: map[string]string{"zh": manifestBriefVerbZH},
		TargetExpr: "details.relPath || args.background",
	})
	if err != nil {
		panic("review: marshal tool_line rule: " + err.Error())
	}
	return raw
}

func normalizeIdentity(id pluginapi.Identity) pluginapi.Identity {
	id.ID = strings.TrimSpace(id.ID)
	if id.ID == "" {
		id.ID = PluginID
	}
	id.Version = strings.TrimSpace(id.Version)
	if id.Version == "" {
		id.Version = PluginVersion
	}
	if id.API == (pluginapi.VersionRange{}) {
		id.API = PluginAPIRange
	}
	return id
}

func cloneSettingsPtr(src *Settings) *Settings {
	if src == nil {
		return nil
	}
	cp := Settings{DefaultEffort: src.DefaultEffort}
	return &cp
}

func buildManifest(id pluginapi.Identity) pluginapi.Manifest {
	return pluginapi.Manifest{
		ManifestVersion: pluginapi.ManifestVersion,
		ID:              id.ID,
		Version:         id.Version,
		DisplayName:     manifestDisplayNameZH,
		Description:     manifestDescriptionZH,
		Category:        pluginapi.CategoryWorkflow,
		Icon:            "file-search",
		API:             id.API,
		Runtime:         pluginapi.RuntimeNativeBin,
		Activation: pluginapi.ActivationSpec{
			Mode: pluginapi.ActivationOnDemand,
		},
		Capabilities: []pluginapi.CapabilityGrant{
			{
				Name:   pluginapi.CapSessionsRead,
				Reason: "Verify top-level session role and read user utterances and approved plan metadata",
			},
			{
				Name:   pluginapi.CapScratchWrite,
				Reason: "Atomically write structured review intent brief to session scratch review/intent.md",
			},
			{
				Name:   pluginapi.CapToolsList,
				Reason: "Discover available delegate tools for /review orchestration",
			},
			{
				Name:   pluginapi.CapStoreRead,
				Reason: "Read persisted default review effort preference",
			},
			{
				Name:   pluginapi.CapStoreWrite,
				Reason: "Persist default review effort preference",
			},
			{
				Name:   pluginapi.CapUIPublish,
				Reason: "Publish native settings form, live review brief card updates, and start pane review intent summary items",
			},
			{
				Name:   pluginapi.CapUIHostAction,
				Reason: "Open review/intent.md file preview in the host panel",
			},
		},
		Tools: []pluginapi.ToolDef{
			{
				Name:         BriefToolName,
				Title:        manifestBriefTitleEN,
				Description:  "Write a structured code-review brief to <scratchDir>/review/intent.md (automatically appending session user utterances and any approved plan summary) so reviewers share verified intent, scope boundaries, and focus areas.",
				ReadOnly:     false,
				TopLevelOnly: true,
				InputSchema:  append(json.RawMessage(nil), briefInputSchema...),
			},
		},
		Commands: []pluginapi.CommandDecl{
			{
				Name:        reviewCommandName,
				Prefix:      "/",
				Title:       manifestDisplayNameZH,
				Description: manifestCommandDescZH,
				Usage:       reviewCommandUsage,
			},
		},
		Events: []pluginapi.EventHook{
			pluginapi.EventSessionDeleted,
			pluginapi.EventSessionArchived,
		},
		UISlots: []pluginapi.UISlotDecl{
			{
				Kind:         pluginapi.UISlotToolCard,
				ID:           toolCardSlotID,
				Presentation: pluginapi.PresentationTSX,
				Entry:        toolCardEntry,
				Title:        manifestBriefTitleZH,
				Icon:         "file-search",
				Tools:        []string{BriefToolName},
				Order:        pluginPriority,
				Locales: map[string]pluginapi.UISlotText{
					"en": {Title: manifestBriefTitleEN},
				},
			},
			{
				Kind:     pluginapi.UISlotToolLine,
				ID:       toolLineSlotID,
				Title:    manifestBriefTitleZH,
				Icon:     "file-search",
				Tools:    []string{BriefToolName},
				Order:    pluginPriority,
				ToolLine: buildBriefToolLineRaw(),
				Locales: map[string]pluginapi.UISlotText{
					"en": {Title: manifestBriefTitleEN},
				},
			},
			{
				Kind:  pluginapi.UISlotNativeSettings,
				ID:    settingsDocID,
				Title: manifestDisplayNameZH,
				Icon:  "file-search",
				Order: pluginPriority,
				Locales: map[string]pluginapi.UISlotText{
					"en": {Title: manifestPluginTitleEN},
				},
			},
			{
				Kind:  pluginapi.UISlotStartPaneItem,
				ID:    startPaneSlotID,
				Title: manifestBriefTitleZH,
				Icon:  "file-search",
				Order: pluginPriority,
				Locales: map[string]pluginapi.UISlotText{
					"en": {Title: manifestBriefTitleEN},
				},
			},
		},
	}
}

func buildCommandDecls(locale string, effort Effort) []pluginapi.CommandDecl {
	txt := textsForLocale(locale)
	effLabel := effortLabelForLocale(txt, effort)
	return []pluginapi.CommandDecl{
		{
			Name:        reviewCommandName,
			Prefix:      "/",
			Title:       txt.pluginName,
			Description: formatCommandDesc(txt, effLabel),
			Usage:       reviewCommandUsage,
		},
	}
}

func buildSettingsDocument(locale string, cfg Settings) uischema.Document {
	txt := textsForLocale(locale)
	eff := cfg.EffectiveDefaultEffort()
	desc := effortDescForLocale(txt, eff)
	return uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotNativeSettings,
		ID:            settingsDocID,
		Title:         txt.pluginName,
		Badge:         effortLabelForLocale(txt, eff),
		Icon:          "file-search",
		Priority:      pluginPriority,
		Nodes: []uischema.Node{
			{
				Kind:    uischema.NodeSelect,
				ID:      selectDefaultEffortID,
				Label:   txt.effortLabel,
				Tooltip: desc,
				Value:   string(eff),
				Options: []uischema.Option{
					{ID: string(EffortLow), Label: txt.effortLow},
					{ID: string(EffortMedium), Label: txt.effortMedium},
					{ID: string(EffortHigh), Label: txt.effortHigh},
				},
				SubmitOnChange: true,
			},
			{
				Kind:  uischema.NodeText,
				Text:  desc,
				Muted: true,
			},
			{
				Kind:  uischema.NodeKV,
				Key:   txt.usageLabel,
				Value: txt.usageHint,
				Mono:  true,
			},
		},
	}
}

func applySettingsAction(cur Settings, values map[string]json.RawMessage) (Settings, error) {
	next := Settings{DefaultEffort: cur.EffectiveDefaultEffort()}
	rawVal, ok, err := readStringValue(values, selectDefaultEffortID, "defaultEffort")
	if err != nil {
		return Settings{}, err
	}
	if !ok {
		return next, nil
	}
	eff, valid := ParseEffort(rawVal)
	if !valid {
		return Settings{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, fmt.Sprintf("invalid review effort %q", rawVal))
	}
	next.DefaultEffort = eff
	return next, nil
}

func readStringValue(values map[string]json.RawMessage, keys ...string) (string, bool, error) {
	for _, k := range keys {
		raw, ok := values[k]
		if !ok || len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", false, pluginapi.NewError(pluginapi.CodeInvalidArgument, "settings value must be string")
		}
		return s, true, nil
	}
	return "", false, nil
}

func buildStartPaneItem(locale, sessionID string, det BriefDetails) uischema.StartPaneItem {
	txt := textsForLocale(locale)
	subtitleSource := strings.TrimSpace(det.Background)
	if subtitleSource == "" {
		subtitleSource = strings.TrimSpace(det.Implementation)
	}
	if subtitleSource == "" {
		subtitleSource = IntentRelPath
	}
	badge := txt.briefReady
	if det.FileCount > 0 {
		badge = fileCountLabel(txt, det.FileCount)
	}
	return uischema.StartPaneItem{
		ID:         startPaneItemID(sessionID),
		Kind:       "review",
		Title:      txt.briefTitle,
		Subtitle:   sanitizeSingleLine(subtitleSource, startPaneSubMaxRunes),
		Badge:      badge,
		Icon:       "file-search",
		Tone:       uischema.ToneInfo,
		TargetPath: IntentRelPath,
		SessionID:  strings.TrimSpace(sessionID),
		ActionID:   openIntentActionID,
		Order:      pluginPriority,
	}
}

// startPaneItemID 将会话 ID 规范化为满足 uischema ID 约束（小写 [a-z0-9_-]、长度 <= 64）的 StartPaneItem ID。
// 对常规短小写会话 ID 直接生成 "review-intent-<sid>"，仅在包含非法字符或超长时规整并附加哈希后缀防碰撞。
func startPaneItemID(sessionID string) string {
	const prefix = "review-intent-"
	raw := strings.TrimSpace(sessionID)
	if raw == "" {
		return "review-intent"
	}
	candidate := prefix + raw
	if isValidUIID(candidate) {
		return candidate
	}
	var b strings.Builder
	b.WriteString(prefix)
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '_', c == '-':
			b.WriteByte(c)
		case c >= 'A' && c <= 'Z':
			b.WriteByte(c + ('a' - 'A'))
		default:
			b.WriteByte('-')
		}
	}
	sum := sha256.Sum256([]byte(raw))
	suffix := "-" + hex.EncodeToString(sum[:4])
	sanitized := b.String()
	maxBase := uischema.MaxIDLen - len(suffix)
	if len(sanitized) > maxBase {
		sanitized = sanitized[:maxBase]
	}
	return sanitized + suffix
}

func isValidUIID(s string) bool {
	if len(s) == 0 || len(s) > uischema.MaxIDLen || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func sanitizeSingleLine(s string, maxRunes int) string {
	var b strings.Builder
	prevSpace := true
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == ' ' || r == '\t' {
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
	if clean == "" {
		return IntentRelPath
	}
	return truncateRunes(clean, maxRunes)
}

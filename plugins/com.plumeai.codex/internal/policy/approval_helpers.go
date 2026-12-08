// approval_helpers.go 提供审批主题/原因构建、安全 HTTPS 链接校验与 MCP 表单选项解析辅助函数。
package policy

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const maxApprovalSubjectRunes = 160

type formOption struct {
	label  string
	rawStr string
	value  any
}

func requestApprovalDecision(ctx context.Context, actor TurnActor, req pluginsdk.ApproveRequest) string {
	if actor == nil || ctx.Err() != nil {
		return "cancel"
	}
	res, err := actor.Approve(ctx, req)
	if err != nil || ctx.Err() != nil {
		return "cancel"
	}
	if res.Approved && res.Always {
		return "acceptForSession"
	}
	if res.Approved {
		return "accept"
	}
	return "decline"
}

func buildApprovalSubject(prefix string, parts ...string) string {
	cleaned := make([]string, 0, len(parts)+1)
	if p := strings.TrimSpace(prefix); p != "" {
		cleaned = append(cleaned, p)
	}
	for _, part := range parts {
		if t := strings.TrimSpace(part); t != "" {
			cleaned = append(cleaned, t)
		}
	}
	subject := strings.Join(cleaned, ":")
	if subject == "" {
		subject = "codex_approval"
	}
	runes := []rune(subject)
	if len(runes) > maxApprovalSubjectRunes {
		return string(runes[:maxApprovalSubjectRunes])
	}
	return subject
}

func buildApprovalReason(sens SensitivityResult, explicitReason, fallback string) string {
	explicit := strings.TrimSpace(explicitReason)
	if sens.Sensitive {
		warn := fmt.Sprintf("涉及敏感目标（%s）", strings.Join(sens.Reasons, "、"))
		if explicit != "" {
			return warn + "：" + explicit
		}
		return warn
	}
	if explicit != "" {
		return explicit
	}
	return strings.TrimSpace(fallback)
}

func sortedMapKeys(m map[string]any) []string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		if tk := strings.TrimSpace(k); tk != "" {
			keys = append(keys, tk)
		}
	}
	sort.Strings(keys)
	return keys
}

func allowsScopeSession(params map[string]any) bool {
	if params == nil {
		return true
	}
	raw, exists := params["availableScopes"]
	if !exists {
		raw, exists = params["scopes"]
	}
	if !exists {
		return true
	}
	list, ok := raw.([]any)
	if !ok || len(list) == 0 {
		return true
	}
	for _, item := range list {
		if s, ok := item.(string); ok && strings.EqualFold(strings.TrimSpace(s), "session") {
			return true
		}
	}
	return false
}

func supportsMcpPersist(meta map[string]any) bool {
	return resolveMcpPersistMeta(meta, true) != nil
}

func isSafeHTTPSURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Scheme, "https") && u.Host != ""
}

func extractFormOptions(ps map[string]any, propType string) ([]string, []formOption) {
	if ps == nil {
		return nil, nil
	}
	if rawOneOf, ok := ps["oneOf"].([]any); ok && len(rawOneOf) > 0 {
		var labels []string
		var opts []formOption
		for _, entry := range rawOneOf {
			rec, ok := entry.(map[string]any)
			if !ok || rec == nil {
				continue
			}
			val, exists := rec["const"]
			if !exists || val == nil {
				continue
			}
			rawStr, ok := formatFormScalar(val, propType)
			if !ok {
				continue
			}
			label := nonEmptyStr(rec["title"])
			if label == "" {
				label = rawStr
			}
			labels = append(labels, label)
			opts = append(opts, formOption{
				label:  label,
				rawStr: rawStr,
				value:  normalizeFormScalarValue(val, propType),
			})
		}
		if len(opts) > 0 {
			return labels, opts
		}
	}
	if rawEnum, ok := ps["enum"].([]any); ok && len(rawEnum) > 0 {
		enumNames, _ := ps["enumNames"].([]any)
		var labels []string
		var opts []formOption
		for i, v := range rawEnum {
			rawStr, ok := formatFormScalar(v, propType)
			if !ok {
				continue
			}
			label := rawStr
			if i < len(enumNames) {
				if name := nonEmptyStr(enumNames[i]); name != "" {
					label = name
				}
			}
			labels = append(labels, label)
			opts = append(opts, formOption{
				label:  label,
				rawStr: rawStr,
				value:  normalizeFormScalarValue(v, propType),
			})
		}
		if len(opts) > 0 {
			return labels, opts
		}
	}
	return nil, nil
}

func matchFormOption(raw string, opts []formOption) (any, bool) {
	trimmed := strings.TrimSpace(raw)
	for _, opt := range opts {
		if raw == opt.label || raw == opt.rawStr || trimmed == opt.label || trimmed == opt.rawStr {
			return opt.value, true
		}
	}
	return nil, false
}

func formatFormScalar(v any, propType string) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case int:
		return strconv.Itoa(x), true
	case int64:
		return strconv.FormatInt(x, 10), true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return "", false
		}
		if propType == "integer" && math.Trunc(x) == x {
			return strconv.FormatInt(int64(x), 10), true
		}
		return strconv.FormatFloat(x, 'f', -1, 64), true
	case bool:
		return strconv.FormatBool(x), true
	default:
		return "", false
	}
}

func normalizeFormScalarValue(v any, propType string) any {
	if propType == "integer" {
		switch x := v.(type) {
		case int:
			return int64(x)
		case int64:
			return x
		case float64:
			if !math.IsNaN(x) && !math.IsInf(x, 0) && math.Trunc(x) == x {
				return int64(x)
			}
		}
	}
	return v
}

func extractFileChangeApprovalCandidates(params map[string]any, grantRoot string, cached []FileChangeSummary) ([]string, []string, string) {
	var candidates []string
	if grantRoot != "" {
		candidates = append(candidates, grantRoot)
	}
	if rawPaths, ok := params["paths"].([]any); ok {
		for _, item := range rawPaths {
			if p := nonEmptyStr(item); p != "" {
				candidates = append(candidates, p)
			}
		}
	}
	if rawChanges, ok := params["changes"].([]any); ok {
		for _, item := range rawChanges {
			if rec, ok := item.(map[string]any); ok {
				if p := nonEmptyStr(rec["path"]); p != "" {
					candidates = append(candidates, p)
				}
				_, movePath := extractPatchChangeKind(rec["kind"])
				if movePath == "" {
					movePath = firstNonEmpty(nonEmptyStr(rec["move_path"]), nonEmptyStr(rec["movePath"]))
				}
				if movePath != "" {
					candidates = append(candidates, movePath)
				}
			}
		}
	}
	var previewLines []string
	for _, entry := range cached {
		if entry.Path != "" {
			candidates = append(candidates, entry.Path)
		}
		if entry.MovePath != "" {
			candidates = append(candidates, entry.MovePath)
		}
		if entry.Diff != "" && len(previewLines) < maxApprovalDiffPreviewLines {
			for _, ln := range strings.Split(entry.Diff, "\n") {
				if len(previewLines) >= maxApprovalDiffPreviewLines {
					break
				}
				previewLines = append(previewLines, ln)
			}
		}
	}
	candidates = dedupeNonEmptyStrings(candidates)
	var extraPaths []string
	for _, p := range candidates {
		if p != "" && p != grantRoot {
			extraPaths = append(extraPaths, p)
		}
	}
	return candidates, extraPaths, strings.Join(previewLines, "\n")
}

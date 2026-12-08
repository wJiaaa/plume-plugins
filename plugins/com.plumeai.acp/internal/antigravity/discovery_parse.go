// discovery_parse.go 实现模型探测阶段的纯数据解析辅助：
// configOptions 模型去重、思考档位提取、同家族上下文窗口回填与斜杠命令解析。
package antigravity

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
)

func extractInitialModels(sess acpkit.SessionNewResult, cfgOpts []acpkit.ConfigOption) ([]DiscoveredModel, string, string) {
	metaByID := map[string]acpkit.SessionModel{}
	if sess.Models != nil {
		for _, am := range sess.Models.AvailableModels {
			if id := strings.TrimSpace(am.ModelID); id != "" {
				metaByID[id] = am
			}
		}
	}
	for _, opt := range cfgOpts {
		idLower := strings.ToLower(strings.TrimSpace(opt.ID))
		catLower := strings.ToLower(strings.TrimSpace(opt.Category))
		if (idLower != "model" && catLower != "model") || len(opt.Options) == 0 {
			continue
		}
		seen := map[string]bool{}
		models := make([]DiscoveredModel, 0, len(opt.Options))
		for _, item := range opt.Options {
			id := strings.TrimSpace(item.Value)
			if id == "" || seen[id] || isPlaceholderModelID(id) {
				continue
			}
			seen[id] = true
			name := strings.TrimSpace(item.Name)
			desc := strings.TrimSpace(item.Description)
			if am, ok := metaByID[id]; ok {
				if name == "" {
					name = strings.TrimSpace(am.Name)
				}
				if desc == "" {
					desc = strings.TrimSpace(am.Description)
				}
			}
			if name == "" {
				name = id
			}
			models = append(models, DiscoveredModel{
				ID: id, Name: name, Description: desc, SupportsVision: true,
			})
		}
		defID := strings.TrimSpace(opt.CurrentValue)
		if defID == "" && sess.Models != nil {
			defID = strings.TrimSpace(sess.Models.CurrentModelID)
		}
		if defID == "" && len(models) > 0 {
			defID = models[0].ID
		}
		return models, opt.ID, defID
	}

	if sess.Models == nil || len(sess.Models.AvailableModels) == 0 {
		return nil, "", ""
	}
	seen := map[string]bool{}
	models := make([]DiscoveredModel, 0, len(sess.Models.AvailableModels))
	for _, am := range sess.Models.AvailableModels {
		id := strings.TrimSpace(am.ModelID)
		if id == "" || seen[id] || isPlaceholderModelID(id) {
			continue
		}
		seen[id] = true
		name := strings.TrimSpace(am.Name)
		if name == "" {
			name = id
		}
		models = append(models, DiscoveredModel{
			ID: id, Name: name, Description: strings.TrimSpace(am.Description), SupportsVision: true,
		})
	}
	defID := strings.TrimSpace(sess.Models.CurrentModelID)
	if defID == "" && len(models) > 0 {
		defID = models[0].ID
	}
	return models, "", defID
}

func extractThinkingOption(cfgOpts []acpkit.ConfigOption) ([]string, string) {
	for _, opt := range cfgOpts {
		idLower := strings.ToLower(strings.TrimSpace(opt.ID))
		catLower := strings.ToLower(strings.TrimSpace(opt.Category))
		if idLower != "thought_level" && catLower != "thought_level" && idLower != "thinking" && catLower != "thinking" {
			continue
		}
		seen := map[string]bool{}
		vals := make([]string, 0, len(opt.Options))
		for _, item := range opt.Options {
			v := strings.TrimSpace(item.Value)
			if v != "" && !seen[v] {
				seen[v] = true
				vals = append(vals, v)
			}
		}
		return vals, strings.TrimSpace(opt.CurrentValue)
	}
	return nil, ""
}

func fillFamilyContextWindows(models []DiscoveredModel, defaultModelID string) {
	byFamily := map[string]int{}
	defaultWin := 0
	for _, m := range models {
		if m.ContextWindow <= 0 {
			continue
		}
		if m.ID == defaultModelID {
			defaultWin = m.ContextWindow
		}
		fam := modelFamilyKey(m.ID)
		if fam != "" && byFamily[fam] == 0 {
			byFamily[fam] = m.ContextWindow
		}
	}
	for i := range models {
		if models[i].ContextWindow > 0 {
			continue
		}
		if w := byFamily[modelFamilyKey(models[i].ID)]; w > 0 {
			models[i].ContextWindow = w
		} else if defaultWin > 0 {
			models[i].ContextWindow = defaultWin
		}
	}
}

func isPlaceholderModelID(id string) bool {
	return strings.HasPrefix(strings.ToUpper(strings.TrimSpace(id)), "MODEL_PLACEHOLDER_")
}

func modelFamilyKey(modelID string) string {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	if idx := strings.IndexByte(lower, ':'); idx > 0 {
		lower = lower[:idx]
	}
	for _, suffix := range []string{"-minimal", "-low", "-medium", "-high", "-xhigh", "-max", "-none"} {
		if strings.HasSuffix(lower, suffix) && len(lower) > len(suffix) {
			return strings.TrimSuffix(lower, suffix)
		}
	}
	return lower
}

// ParseSlashCommands 解析 ACP available_commands_update 上报的斜杠命令列表。
func ParseSlashCommands(raw any) []acpkit.SlashCommand {
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	out := make([]acpkit.SlashCommand, 0, len(arr))
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name := strings.TrimLeft(strings.TrimSpace(stringVal(m["name"])), "/")
		if name == "" {
			continue
		}
		cmd := acpkit.SlashCommand{
			Name:        name,
			Description: strings.TrimSpace(stringVal(m["description"])),
		}
		if inp, ok := m["input"].(map[string]any); ok {
			if hint := strings.TrimSpace(stringVal(inp["hint"])); hint != "" {
				cmd.Input = &acpkit.SlashCommandInput{Hint: hint}
			}
		}
		out = append(out, cmd)
	}
	return out
}

func extractLocations(raw any) []acpkit.ToolLocation {
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	var out []acpkit.ToolLocation
	for _, item := range arr {
		switch x := item.(type) {
		case string:
			if t := strings.TrimSpace(x); t != "" {
				out = append(out, acpkit.ToolLocation{Path: t})
			}
		case map[string]any:
			if p := strings.TrimSpace(stringVal(x["path"])); p != "" {
				loc := acpkit.ToolLocation{Path: p}
				if line, ok := finitePosInt(x["line"]); ok {
					loc.Line = line
				}
				out = append(out, loc)
			}
		}
	}
	return out
}

func formatRawOutput(raw any) (string, bool) {
	if raw == nil {
		return "", false
	}
	if s, ok := raw.(string); ok {
		return s, true
	}
	if arr, ok := raw.([]any); ok {
		var texts []string
		hasDiff := false
		for _, item := range arr {
			switch x := item.(type) {
			case string:
				texts = append(texts, x)
			case map[string]any:
				sub, _ := x["content"].(map[string]any)
				if x["type"] == "diff" || (sub != nil && sub["type"] == "diff") {
					hasDiff = true
					continue
				}
				if t := firstString(x, "text"); t != "" {
					texts = append(texts, t)
				} else if sub != nil {
					if t := firstString(sub, "text"); t != "" {
						texts = append(texts, t)
					}
				}
			}
		}
		if len(texts) > 0 {
			return strings.Join(texts, "\n"), true
		}
		if hasDiff {
			return "", false
		}
	}
	if m, ok := raw.(map[string]any); ok {
		if s := firstString(m, "combinedOutput", "combined_output", "aggregatedOutput", "output", "text"); s != "" {
			return s, true
		}
		stdout := stringVal(m["stdout"])
		stderr := stringVal(m["stderr"])
		if stdout != "" || stderr != "" {
			if stdout != "" && stderr != "" {
				return stdout + "\n" + stderr, true
			}
			if stdout != "" {
				return stdout, true
			}
			return stderr, true
		}
		if code, hasCode := extractExitCode(m); hasCode {
			if code != 0 {
				return fmt.Sprintf("Command exited with code %d.", code), true
			}
			return "", true
		}
		for _, k := range []string{"combinedOutput", "combined_output", "aggregatedOutput", "stdout", "text"} {
			if _, exists := m[k]; exists {
				return "", true
			}
		}
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return "", false
	}
	return string(b), true
}

func extractExitCode(m map[string]any) (int, bool) {
	if m == nil {
		return 0, false
	}
	for _, k := range []string{"exitCode", "exit_code"} {
		if f, ok := finiteFloat(m[k]); ok && f == math.Trunc(f) {
			return int(f), true
		}
	}
	return 0, false
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func pickFirstString(m map[string]any, keys ...string) (string, bool) {
	for _, k := range keys {
		if s, ok := m[k].(string); ok {
			return s, true
		}
	}
	return "", false
}

func stringVal(v any) string {
	s, _ := v.(string)
	return s
}

func finiteFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	default:
		return 0, false
	}
}

func finitePosInt(v any) (int, bool) {
	if f, ok := finiteFloat(v); ok && f > 0 && f == math.Trunc(f) {
		return int(f), true
	}
	return 0, false
}

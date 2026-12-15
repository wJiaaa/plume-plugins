// session_config.go 实现会话级配置项有序下发（mode -> model -> thinking -> other）、
// 异步 config_option_update / current_mode_update 状态合并以及切模型后失效思考档位安全重算。
package acpkit

import (
	"context"
	"strings"
	"time"
)

// ApplyConfigOptionsOrdered 按 mode -> model -> thinking -> other 顺序下发配置项：
// - 合并连接上异步到达的 config_option_update / current_mode_update，防止旧 RPC 响应覆盖新推送；
// - 切换模型后自动对后续思考档位执行 ReconcileThinkingUpdateAfterModelChange，失效档位安全重算或跳过。
func (c *Connection) ApplyConfigOptionsOrdered(
	ctx context.Context,
	sessionID string,
	updates []ConfigOptionSetValue,
	current []ConfigOption,
	timeout time.Duration,
) ([]ConfigOption, error) {
	latest := c.MergeSessionConfigSnapshot(sessionID, current)
	if len(updates) == 0 {
		return latest, nil
	}
	planned := PlanOrderedConfigUpdates(latest, updates)
	modelChanged := false
	for _, upd := range planned {
		if modelChanged && isThinkingConfigUpdate(latest, upd) {
			reconciled, ok := ReconcileThinkingUpdateAfterModelChange(latest, upd)
			if !ok {
				continue
			}
			upd = reconciled
		}
		if len(PlanOrderedConfigUpdates(latest, []ConfigOptionSetValue{upd})) == 0 {
			continue
		}
		beforeSeq := c.sessionConfigSeq(sessionID)
		next, err := c.SessionSetConfigOption(ctx, sessionID, upd, timeout)
		if err != nil {
			return latest, err
		}
		if len(next) > 0 {
			latest = next
		}
		// 若 RPC 在途期间收到了更新的异步 config_option_update / current_mode_update，以异步快照覆盖防倒退。
		if c.sessionConfigSeq(sessionID) > beforeSeq {
			latest = c.MergeSessionConfigSnapshot(sessionID, latest)
		}
		if isModelConfigUpdate(latest, upd) {
			modelChanged = true
		}
	}
	return latest, nil
}

// MergeConfigOptions 将 incoming 配置快照按 ConfigID 合并入 base，保留未出现的历史项并覆盖同 ID 项。
func MergeConfigOptions(base, incoming []ConfigOption) []ConfigOption {
	if len(incoming) == 0 {
		return append([]ConfigOption(nil), base...)
	}
	out := append([]ConfigOption(nil), base...)
	idxByID := make(map[string]int, len(out))
	for i, opt := range out {
		if opt.ConfigID != "" {
			idxByID[opt.ConfigID] = i
		}
	}
	for _, inc := range incoming {
		if inc.ConfigID == "" {
			continue
		}
		if idx, exists := idxByID[inc.ConfigID]; exists {
			out[idx] = inc
			continue
		}
		idxByID[inc.ConfigID] = len(out)
		out = append(out, inc)
	}
	return out
}

// ApplyModeUpdateToConfigOptions 将异步 current_mode_update 同步到配置列表中的 mode 配置项。
func ApplyModeUpdateToConfigOptions(opts []ConfigOption, modeID string) []ConfigOption {
	mid := strings.TrimSpace(modeID)
	if mid == "" || len(opts) == 0 {
		return append([]ConfigOption(nil), opts...)
	}
	out := append([]ConfigOption(nil), opts...)
	for i := range out {
		cat := strings.ToLower(strings.TrimSpace(out[i].Category))
		id := strings.ToLower(strings.TrimSpace(out[i].ConfigID))
		if cat == "mode" || id == "mode" {
			out[i].CurrentValue = mid
			break
		}
	}
	return out
}

// ReconcileThinkingUpdateAfterModelChange 在切换模型后重新核对目标思考档位是否仍在新模型候选列表中；
// 若已失效则按同阶/向下安全降级重算（严禁把 off/none/disabled 误升格为 low），新模型无思考项时返回 false 跳过下发。
func ReconcileThinkingUpdateAfterModelChange(current []ConfigOption, upd ConfigOptionSetValue) (ConfigOptionSetValue, bool) {
	targetOpt, found := findThinkingConfigOption(current, upd.ConfigID)
	if !found {
		return ConfigOptionSetValue{}, false
	}
	upd.ConfigID = targetOpt.ConfigID
	if targetOpt.IsBoolean() {
		wantBool := false
		if upd.BoolValue != nil {
			wantBool = *upd.BoolValue
		} else {
			low := strings.ToLower(strings.TrimSpace(upd.Value))
			wantBool = low != "" && low != "off" && low != "none" && low != "disabled" && low != "false" && low != "0"
		}
		return NewBoolConfigValue(targetOpt.ConfigID, wantBool), true
	}
	if len(targetOpt.Options) == 0 {
		return upd, true
	}
	want := strings.ToLower(strings.TrimSpace(upd.Value))
	for _, opt := range targetOpt.Options {
		if strings.EqualFold(strings.TrimSpace(opt.Value), want) {
			upd.Value = opt.Value
			return upd, true
		}
	}
	if isOffThinkingLevel(want) {
		for _, alias := range []string{"off", "none", "disabled"} {
			if matched, ok := matchThinkingOptionValue(targetOpt.Options, alias); ok {
				upd.Value = matched
				return upd, true
			}
		}
		return ConfigOptionSetValue{}, false
	}
	for _, cand := range thinkingFallbackOrder(want) {
		if matched, ok := matchThinkingOptionValue(targetOpt.Options, cand); ok {
			upd.Value = matched
			return upd, true
		}
	}
	return ConfigOptionSetValue{}, false
}

func isModelConfigUpdate(opts []ConfigOption, upd ConfigOptionSetValue) bool {
	if strings.EqualFold(strings.TrimSpace(upd.ConfigID), "model") {
		return true
	}
	for _, opt := range opts {
		if opt.ConfigID == upd.ConfigID && strings.EqualFold(strings.TrimSpace(opt.Category), "model") {
			return true
		}
	}
	return false
}

func isThinkingConfigUpdate(opts []ConfigOption, upd ConfigOptionSetValue) bool {
	if isThinkingConfigKey(upd.ConfigID) {
		return true
	}
	for _, opt := range opts {
		if opt.ConfigID == upd.ConfigID && isThinkingConfigKey(opt.Category) {
			return true
		}
	}
	return false
}

func findThinkingConfigOption(opts []ConfigOption, preferredID string) (ConfigOption, bool) {
	for _, opt := range opts {
		if opt.ConfigID == preferredID {
			return opt, true
		}
	}
	for _, opt := range opts {
		if isThinkingConfigKey(opt.Category) || isThinkingConfigKey(opt.ConfigID) {
			return opt, true
		}
	}
	return ConfigOption{}, false
}

func matchThinkingOptionValue(opts []ConfigOptionValue, want string) (string, bool) {
	for _, o := range opts {
		if strings.EqualFold(strings.TrimSpace(o.Value), want) {
			return o.Value, true
		}
	}
	return "", false
}

func isOffThinkingLevel(v string) bool {
	return v == "off" || v == "none" || v == "disabled"
}

func thinkingFallbackOrder(want string) []string {
	switch want {
	case "xhigh", "max":
		return []string{"xhigh", "max", "high", "medium", "low"}
	case "high":
		return []string{"high", "medium", "low"}
	case "medium", "med":
		return []string{"medium", "med", "low"}
	case "low", "minimal", "min":
		return []string{"low", "minimal", "min"}
	default:
		return nil
	}
}

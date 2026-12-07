// Package policy 实现 Plume ↔ Codex 权限沙箱策略映射、敏感路径/凭证检测与 ServerRequest 审批/提问安全闸。
//
// mode.go 负责将 Plume 回合权限档位精确映射为 Codex thread/turn 策略与 collaborationMode。
package policy

import "strings"

// TurnPolicyInput 描述单回合权限映射所需的全部上下文参数。
type TurnPolicyInput struct {
	PermissionMode           string
	ReadOnly                 bool
	Model                    string
	Effort                   string
	DeveloperInstructions    string
	ExtraWritableRoots       []string
	SupportsGranularApproval *bool
}

// TurnPolicy 表示下发给 Codex thread/start、thread/resume 与 turn/start 的完整安全策略。
type TurnPolicy struct {
	ThreadApprovalPolicy any
	ThreadSandbox        string
	TurnApprovalPolicy   any
	TurnSandboxPolicy    map[string]any
	CollaborationMode    map[string]any
	EffectiveMode        string // "read_only" | "ask" | "auto" | "full"
}

// ResolveTurnPolicy 将 Plume 权限档位映射为 Codex 原生沙箱与审批策略。
// 仅当 model 非空时下发 collaborationMode（非只读显式传 "default" 以清除上轮 plan 残留）。
func ResolveTurnPolicy(in TurnPolicyInput) TurnPolicy {
	trimmedModel := strings.TrimSpace(in.Model)
	var effortVal any
	if strings.TrimSpace(in.Effort) != "" {
		effortVal = strings.TrimSpace(in.Effort)
	}
	var devInstrVal any
	if strings.TrimSpace(in.DeveloperInstructions) != "" {
		devInstrVal = strings.TrimSpace(in.DeveloperInstructions)
	}
	buildCollab := func(mode string) map[string]any {
		if trimmedModel == "" {
			return nil
		}
		return map[string]any{
			"mode": mode,
			"settings": map[string]any{
				"model":                  trimmedModel,
				"reasoning_effort":       effortVal,
				"developer_instructions": devInstrVal,
			},
		}
	}

	if in.ReadOnly {
		return TurnPolicy{
			ThreadApprovalPolicy: "on-request",
			ThreadSandbox:        "read-only",
			TurnApprovalPolicy:   "on-request",
			TurnSandboxPolicy:    map[string]any{"type": "readOnly"},
			CollaborationMode:    buildCollab("plan"),
			EffectiveMode:        "read_only",
		}
	}

	mode := strings.ToLower(strings.TrimSpace(in.PermissionMode))
	defaultCollab := buildCollab("default")

	if mode == "ask" {
		return TurnPolicy{
			ThreadApprovalPolicy: "untrusted",
			ThreadSandbox:        "read-only",
			TurnApprovalPolicy:   "untrusted",
			TurnSandboxPolicy:    map[string]any{"type": "readOnly"},
			CollaborationMode:    defaultCollab,
			EffectiveMode:        "ask",
		}
	}

	if mode == "full" {
		supportsGranular := true
		if in.SupportsGranularApproval != nil {
			supportsGranular = *in.SupportsGranularApproval
		}
		var turnApproval any = "never"
		if supportsGranular {
			turnApproval = map[string]any{
				"granular": map[string]any{
					"mcp_elicitations":    true,
					"request_permissions": false,
					"rules":               false,
					"sandbox_approval":    false,
					"skill_approval":      false,
				},
			}
		}
		return TurnPolicy{
			ThreadApprovalPolicy: "on-request",
			ThreadSandbox:        "danger-full-access",
			TurnApprovalPolicy:   turnApproval,
			TurnSandboxPolicy:    map[string]any{"type": "dangerFullAccess"},
			CollaborationMode:    defaultCollab,
			EffectiveMode:        "full",
		}
	}

	roots := dedupeNonEmptyStrings(in.ExtraWritableRoots)
	sandboxPolicy := map[string]any{"type": "workspaceWrite"}
	if len(roots) > 0 {
		sandboxPolicy["writableRoots"] = roots
	}
	return TurnPolicy{
		ThreadApprovalPolicy: "on-request",
		ThreadSandbox:        "workspace-write",
		TurnApprovalPolicy:   "on-request",
		TurnSandboxPolicy:    sandboxPolicy,
		CollaborationMode:    defaultCollab,
		EffectiveMode:        "auto",
	}
}

func dedupeNonEmptyStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, s := range items {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

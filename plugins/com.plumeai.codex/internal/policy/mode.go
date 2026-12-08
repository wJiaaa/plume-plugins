// Package policy 实现 Plume ↔ Codex 权限沙箱策略映射、敏感路径/凭证检测与 ServerRequest 审批/提问安全闸。
//
// mode.go 负责将 Plume 回合权限档位精确映射为 Codex thread/turn 策略与 collaborationMode。
package policy

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// MaxAdditionalContextChunkBytes 是单条 turn/start additionalContext 文本分片的 UTF-8 字节上限。
const MaxAdditionalContextChunkBytes = 4000

// DefaultApprovalsReviewer 显式将审批路由锁定给用户，防止本地 config.toml 的 auto_review 静默绕过宿主审批。
const DefaultApprovalsReviewer = "user"

// AdditionalContextEntry 描述 Codex turn/start.additionalContext 映射中的单条应用级上下文分片。
type AdditionalContextEntry struct {
	Key   string `json:"-"`
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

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
	ApprovalsReviewer    string
	EffectiveMode        string // "read_only" | "ask" | "auto" | "full"
}

// ResolveTurnPolicy 将 Plume 权限档位映射为 Codex 原生沙箱与审批策略。
// collaborationMode.settings.developer_instructions 始终为 nil，确保保留 Codex 内置 plan/default 模式指令；
// Plume 追加指令通过 turn/start.additionalContext 单独下发。
func ResolveTurnPolicy(in TurnPolicyInput) TurnPolicy {
	trimmedModel := strings.TrimSpace(in.Model)
	var effortVal any
	if strings.TrimSpace(in.Effort) != "" {
		effortVal = strings.TrimSpace(in.Effort)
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
				"developer_instructions": nil,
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
			ApprovalsReviewer:    DefaultApprovalsReviewer,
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
			ApprovalsReviewer:    DefaultApprovalsReviewer,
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
			ApprovalsReviewer:    DefaultApprovalsReviewer,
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
		ApprovalsReviewer:    DefaultApprovalsReviewer,
		EffectiveMode:        "auto",
	}
}

// BuildAdditionalContext 将宿主追加指令按 UTF-8 边界切分为 <= MaxAdditionalContextChunkBytes 的有序应用级分片。
func BuildAdditionalContext(text string) []AdditionalContextEntry {
	trimmed := strings.ToValidUTF8(strings.TrimSpace(text), "\uFFFD")
	if trimmed == "" {
		return nil
	}
	chunks := splitUTF8ByMaxBytes(trimmed, MaxAdditionalContextChunkBytes)
	out := make([]AdditionalContextEntry, 0, len(chunks))
	for i, chunk := range chunks {
		out = append(out, AdditionalContextEntry{
			Key:   fmt.Sprintf("plume_instructions_%02d", i+1),
			Kind:  "application",
			Value: chunk,
		})
	}
	return out
}

// AdditionalContextAsMap 将 AdditionalContextEntry 切片转换为 turn/start.additionalContext 要求的 JSON 对象映射。
func AdditionalContextAsMap(entries []AdditionalContextEntry) map[string]any {
	if len(entries) == 0 {
		return nil
	}
	out := make(map[string]any, len(entries))
	for _, e := range entries {
		out[e.Key] = map[string]any{
			"kind":  e.Kind,
			"value": e.Value,
		}
	}
	return out
}

func splitUTF8ByMaxBytes(s string, maxBytes int) []string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return []string{s}
	}
	var chunks []string
	start := 0
	for start < len(s) {
		end := start + maxBytes
		if end >= len(s) {
			chunks = append(chunks, s[start:])
			break
		}
		for end > start && !utf8.RuneStart(s[end]) {
			end--
		}
		if end == start {
			_, size := utf8.DecodeRuneInString(s[start:])
			if size <= 0 {
				size = 1
			}
			end = start + size
		}
		chunks = append(chunks, s[start:end])
		start = end
	}
	return chunks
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

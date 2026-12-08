// subagent_meta.go 提供 Antigravity 原生子智能体入参载荷构造与元数据合并辅助，对齐 Plume 统一 subagent 协议。
package antigravity

import "strings"

type childActivityInput struct {
	childID     string
	label       string
	agent       string
	description string
	prompt      string
	model       string
	line        string
	status      string
	toolCallKey string
	isToolCall  bool
	tokens      int
	isErr       bool
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func normalizeAntigravitySubagentStatus(status string, isErr bool) string {
	if isErr {
		return "failed"
	}
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "done", "finished":
		return "completed"
	case "failed", "error":
		return "failed"
	case "stopped", "cancelled", "canceled", "aborted":
		return "stopped"
	case "queued", "pending":
		return "queued"
	default:
		return "running"
	}
}

func (st *childTrackState) mergeMeta(in childActivityInput) (labelUpgraded, metaChanged bool) {
	if in.label != "" && in.label != st.label && (st.label == "Subagent" || strings.HasPrefix(st.label, "Subagent ")) {
		st.label = in.label
		labelUpgraded = true
	}
	if in.agent != "" && st.agent == "" {
		st.agent = in.agent
		metaChanged = true
	}
	if in.description != "" && st.description == "" {
		st.description = in.description
		metaChanged = true
	}
	if in.prompt != "" && st.prompt == "" {
		st.prompt = in.prompt
		metaChanged = true
	}
	if in.model != "" && st.model == "" {
		st.model = in.model
		metaChanged = true
	}
	if in.isToolCall {
		if in.toolCallKey == "" || !st.seenTools[in.toolCallKey] {
			if in.toolCallKey != "" {
				if st.seenTools == nil {
					st.seenTools = make(map[string]bool)
				}
				st.seenTools[in.toolCallKey] = true
			}
			st.toolCalls++
			metaChanged = true
		}
	}
	if in.line != "" {
		st.activity = in.line
	}
	return labelUpgraded, metaChanged
}

func (st *childTrackState) buildToolInput() map[string]any {
	out := map[string]any{
		"provider":       "antigravity",
		"label":          st.label,
		"childSessionId": st.childID,
		"status":         normalizeAntigravitySubagentStatus(st.status, st.isError),
	}
	if st.agent != "" {
		out["agent"] = st.agent
	}
	if st.description != "" {
		out["description"] = st.description
	}
	if st.prompt != "" {
		out["prompt"] = st.prompt
	}
	if st.model != "" {
		out["model"] = st.model
	}
	if st.activity != "" && !st.finished {
		out["activity"] = st.activity
	}
	if st.toolCalls > 0 {
		out["toolCalls"] = st.toolCalls
	}
	return out
}

func (st *childTrackState) appendLine(line string) {
	if len(line) > 8192 {
		line = sliceUTF8ByBytes(line, 8192) + "…"
	}
	st.lines = append(st.lines, line)
	st.linesBytes += len(line) + 1
	for st.linesBytes > maxSubagentOutputBytes && len(st.lines) > 1 {
		st.linesBytes -= len(st.lines[0]) + 1
		st.lines = st.lines[1:]
		st.truncated = true
	}
}

func (st *childTrackState) joinedOutput() string {
	body := strings.Join(st.lines, "\n")
	if st.truncated {
		return "[...早期子代理日志已截断]\n" + body
	}
	return body
}

func formatChildTerminalStatus(status string, isErr bool) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "failed", "error":
		return "状态：执行失败"
	case "cancelled", "canceled", "aborted":
		return "状态：已取消"
	default:
		if isErr {
			return "状态：执行失败"
		}
		return "状态：已完成"
	}
}

func isTerminalChildStatus(status string) bool {
	switch status {
	case "completed", "done", "finished", "failed", "error", "stopped", "cancelled", "canceled":
		return true
	default:
		return false
	}
}

func shortChildID(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8]
}

// child_observer_fs.go 提供本地子会话观察器的安全只读文件读取、状态映射与子代理文本/工具行格式化辅助。
package antigravity

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type fileStatSig struct {
	modTime int64
	size    int64
	valid   bool
}

type subagentMetaDoc struct {
	SubagentDescriptor struct {
		Role        string `json:"role"`
		TypeName    string `json:"typeName"`
		Description string `json:"description"`
		Prompt      string `json:"prompt"`
		Model       string `json:"model"`
	} `json:"subagentDescriptor"`
	Role        string `json:"role"`
	Label       string `json:"label"`
	Description string `json:"description"`
	Prompt      string `json:"prompt"`
	Model       string `json:"model"`
	State       string `json:"state"`
	Error       string `json:"error"`
}

type swarmMembersFile struct {
	Members map[string]struct {
		ConversationID string `json:"conversation_id"`
		Role           string `json:"role"`
		DesiredState   string `json:"desired_state"`
		Phase          string `json:"phase"`
		WakeMode       string `json:"wake_mode"`
		Killed         bool   `json:"killed"`
		Model          string `json:"model"`
		AppliedModel   string `json:"applied_model"`
		DesiredModel   string `json:"desired_model"`
	} `json:"members"`
}

func isSafeConversationID(id string) bool {
	return safeConversationIDPattern.MatchString(id)
}

func safeLstatDir(path string) (os.FileInfo, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, false
	}
	return info, true
}

func isSafeNonSymlinkDir(path string) bool {
	_, ok := safeLstatDir(path)
	return ok
}

func readBoundedRegularFile(path string, maxBytes int64, prev fileStatSig) ([]byte, fileStatSig, bool) {
	linfo, err := os.Lstat(path)
	if err != nil || !linfo.Mode().IsRegular() || linfo.Size() > maxBytes {
		return nil, prev, false
	}
	sig := fileStatSig{modTime: linfo.ModTime().UnixNano(), size: linfo.Size(), valid: true}
	if prev.valid && prev == sig {
		return nil, prev, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, prev, false
	}
	defer func() { _ = f.Close() }()
	finfo, err := f.Stat()
	if err != nil || !os.SameFile(linfo, finfo) || !finfo.Mode().IsRegular() {
		return nil, prev, false
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil || int64(len(raw)) > maxBytes {
		return nil, prev, false
	}
	return raw, sig, true
}

func readRegularFileRange(path string, linfo os.FileInfo, offset, length int64) ([]byte, int, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, false
	}
	defer func() { _ = f.Close() }()
	finfo, err := f.Stat()
	if err != nil || !os.SameFile(linfo, finfo) || !finfo.Mode().IsRegular() {
		return nil, 0, false
	}
	buf := make([]byte, length)
	n, err := f.ReadAt(buf, offset)
	if err != nil && err != io.EOF {
		return nil, 0, false
	}
	return buf[:n], n, true
}

func mapSubagentMetaState(raw string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "SUBAGENT_STATE_ALIVE", "RUNNING", "WORKING", "ACTIVE":
		return "working"
	case "SUBAGENT_STATE_KILLED", "KILLED", "STOPPED":
		return "stopped"
	case "SUBAGENT_STATE_DONE", "SUBAGENT_STATE_COMPLETED", "DONE", "COMPLETED":
		return "completed"
	case "SUBAGENT_STATE_FAILED", "FAILED", "ERROR":
		return "failed"
	default:
		return ""
	}
}

func mapSwarmMemberState(killed bool, phase, desired, wakeMode string) string {
	p := strings.ToUpper(strings.TrimSpace(phase))
	d := strings.ToUpper(strings.TrimSpace(desired))
	if killed || p == "KILLED" || d == "KILLED" || p == "STOPPED" || d == "STOPPED" {
		return "stopped"
	}
	switch strings.ToLower(strings.TrimSpace(wakeMode)) {
	case "mentions", "anything", "all", "any":
		return "idle"
	default:
		return "working"
	}
}

func unquoteTranscriptArgs(args map[string]any) map[string]any {
	if len(args) == 0 {
		return nil
	}
	out := make(map[string]any, len(args))
	for k, v := range args {
		if s, ok := v.(string); ok {
			trimmed := strings.TrimSpace(s)
			if len(trimmed) >= 2 && strings.HasPrefix(trimmed, "\"") && strings.HasSuffix(trimmed, "\"") {
				var unquoted string
				if json.Unmarshal([]byte(trimmed), &unquoted) == nil {
					out[k] = unquoted
					continue
				}
				out[k] = trimmed[1 : len(trimmed)-1]
				continue
			}
			out[k] = trimmed
		} else {
			out[k] = v
		}
	}
	return out
}

func formatObservedToolTitle(name string, args map[string]any) string {
	if name == "run_command" {
		if cmd := strings.TrimSpace(stringVal(args["CommandLine"])); cmd != "" {
			return truncateRunes(cmd, 80)
		}
	}
	if p := strings.TrimSpace(stringVal(args["Path"])); p != "" {
		return name + " " + filepath.Base(p)
	}
	if p := strings.TrimSpace(stringVal(args["path"])); p != "" {
		return name + " " + filepath.Base(p)
	}
	return name
}

func formatSubagentToolLine(rawUpdate map[string]any) string {
	norm := NormalizeToolUpdate(rawUpdate)
	var parts []string
	if norm.ToolName != "" {
		parts = append(parts, norm.ToolName)
	}
	if p := strings.TrimSpace(stringVal(norm.RawInput["path"])); p != "" {
		parts = append(parts, p)
	} else if cmd := strings.TrimSpace(stringVal(norm.RawInput["command"])); cmd != "" {
		parts = append(parts, truncateRunes(cmd, 80))
	} else if norm.Title != "" && norm.Title != norm.ToolName {
		parts = append(parts, norm.Title)
	}
	if len(parts) == 0 {
		return ""
	}
	if norm.Status != "" {
		return fmt.Sprintf("[%s] %s", norm.Status, strings.Join(parts, " "))
	}
	return strings.Join(parts, " ")
}

func extractChildUpdateText(upd map[string]any) string {
	if c, ok := upd["content"].(map[string]any); ok {
		if txt := strings.TrimSpace(firstString(c, "text", "value")); txt != "" {
			return txt
		}
	}
	if s, ok := upd["content"].(string); ok {
		if txt := strings.TrimSpace(s); txt != "" {
			return txt
		}
	}
	if arr, ok := upd["content"].([]any); ok {
		var parts []string
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok {
				if txt := strings.TrimSpace(firstString(m, "text", "value")); txt != "" {
					parts = append(parts, txt)
				}
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "\n")
		}
	}
	return strings.TrimSpace(firstString(upd, "text", "delta", "message", "summary", "output"))
}

func parsePositiveInt(v any) int {
	switch n := v.(type) {
	case int:
		if n > 0 {
			return n
		}
	case int64:
		if n > 0 {
			return int(n)
		}
	case float64:
		if n > 0 {
			return int(n)
		}
	}
	return 0
}

type transcriptEntry struct {
	StepIndex       *int   `json:"step_index"`
	Type            string `json:"type"`
	Status          string `json:"status"`
	InputTokens     int    `json:"input_tokens"`
	CacheReadTokens int    `json:"cache_read_tokens"`
	OutputTokens    int    `json:"output_tokens"`
	Content         string `json:"content"`
	Thinking        string `json:"thinking"`
	ToolCalls       []struct {
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	} `json:"tool_calls"`
}

func appendTranscriptChunkEvents(rootSessionID string, child *observedChild, chunk []byte, events *[]map[string]any) {
	combined := chunk
	if len(child.tailRemainder) > 0 {
		combined = append(append([]byte(nil), child.tailRemainder...), chunk...)
	}
	lastNL := bytes.LastIndexByte(combined, '\n')
	if lastNL < 0 {
		if len(combined) > maxTranscriptReadPerTick {
			child.tailRemainder = nil
		} else {
			child.tailRemainder = append([]byte(nil), combined...)
		}
		return
	}
	trailing := combined[lastNL+1:]
	if len(trailing) > maxTranscriptReadPerTick {
		child.tailRemainder = nil
	} else {
		child.tailRemainder = append([]byte(nil), trailing...)
	}
	buildUpd := func(upd map[string]any) map[string]any {
		ev := map[string]any{
			"type":           "update",
			"rootSessionId":  rootSessionID,
			"childSessionId": child.id,
			"update":         upd,
		}
		if child.label != "" {
			ev["label"] = child.label
		}
		if child.agent != "" {
			ev["agent"] = child.agent
		}
		if child.model != "" {
			ev["model"] = child.model
		}
		if child.description != "" {
			ev["description"] = child.description
		}
		if child.prompt != "" {
			ev["prompt"] = child.prompt
		}
		return ev
	}
	for _, rawLine := range bytes.Split(combined[:lastNL], []byte{'\n'}) {
		rawLine = bytes.TrimSpace(rawLine)
		if len(rawLine) == 0 {
			continue
		}
		var entry transcriptEntry
		if json.Unmarshal(rawLine, &entry) != nil {
			continue
		}
		child.tokens += entry.InputTokens + entry.CacheReadTokens + entry.OutputTokens
		if entry.Type != "PLANNER_RESPONSE" {
			continue
		}
		stepIdx := child.stepCursor
		if entry.StepIndex != nil && *entry.StepIndex >= 0 {
			stepIdx = *entry.StepIndex
		}
		if stepIdx+1 > child.stepCursor {
			child.stepCursor = stepIdx + 1
		}
		if txt := strings.TrimSpace(entry.Thinking); txt != "" {
			*events = append(*events, buildUpd(map[string]any{
				"sessionUpdate": "agent_thought_chunk",
				"content":       map[string]any{"type": "text", "text": txt},
			}))
		}
		for idx, tc := range entry.ToolCalls {
			name := strings.TrimSpace(tc.Name)
			if name == "" {
				name = "tool"
			}
			args := unquoteTranscriptArgs(tc.Args)
			*events = append(*events, buildUpd(map[string]any{
				"sessionUpdate": "tool_call",
				"toolCallId":    fmt.Sprintf("%s:s%d:%d", child.id, stepIdx, idx),
				"name":          name,
				"title":         formatObservedToolTitle(name, args),
				"status":        "completed",
				"rawInput":      args,
			}))
		}
		if txt := strings.TrimSpace(entry.Content); txt != "" {
			*events = append(*events, buildUpd(map[string]any{
				"sessionUpdate": "agent_message_chunk",
				"content":       map[string]any{"type": "text", "text": txt},
			}))
		}
	}
}

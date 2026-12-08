// child_observer_parent.go 实现父会话 transcript.jsonl 增量读取与子代理 kill/idle 指令同步。
package antigravity

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
)

var (
	subagentIdleRe = regexp.MustCompile(`(?i)Subagent\s+([A-Za-z0-9-]+)\s+has gone idle\.`)
	uuidTokenRe    = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
)

func readTranscriptAppend(txPath string, seedOnly bool, offset *int64, statSig *fileStatSig, remainder *[]byte) ([]byte, bool) {
	info, err := os.Lstat(txPath)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	sig := fileStatSig{modTime: info.ModTime().UnixNano(), size: info.Size(), valid: true}
	if seedOnly {
		*offset = info.Size()
		*statSig = sig
		*remainder = nil
		return nil, true
	}
	if statSig.valid && *statSig == sig && *offset >= info.Size() {
		return nil, false
	}
	if info.Size() < *offset {
		*offset = 0
		*remainder = nil
	}
	remaining := info.Size() - *offset
	if remaining <= 0 {
		*statSig = sig
		return nil, false
	}
	if remaining > maxTranscriptReadPerTick {
		remaining = maxTranscriptReadPerTick
	}
	chunk, n, ok := readRegularFileRange(txPath, info, *offset, remaining)
	if !ok || n <= 0 {
		*statSig = sig
		return nil, false
	}
	*offset += int64(n)
	*statSig = sig
	return chunk, true
}

func applyParentTranscriptDirectives(chunk []byte, remainder *[]byte, children map[string]*observedChild) {
	combined := chunk
	if len(*remainder) > 0 {
		combined = append(append([]byte(nil), (*remainder)...), chunk...)
	}
	lastNL := bytes.LastIndexByte(combined, '\n')
	if lastNL < 0 {
		if len(combined) > maxTranscriptReadPerTick {
			*remainder = nil
		} else {
			*remainder = append([]byte(nil), combined...)
		}
		return
	}
	if trailing := combined[lastNL+1:]; len(trailing) > maxTranscriptReadPerTick {
		*remainder = nil
	} else {
		*remainder = append([]byte(nil), trailing...)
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
		switch entry.Type {
		case "PLANNER_RESPONSE":
			for _, tc := range entry.ToolCalls {
				if tc.Name != "manage_subagents" || len(tc.Args) == 0 {
					continue
				}
				args := unquoteTranscriptArgs(tc.Args)
				action := strings.ToLower(strings.TrimSpace(stringVal(args["Action"])))
				if action == "kill_all" {
					for _, ch := range children {
						if !ch.seededTerminal {
							ch.state = "stopped"
						}
					}
				} else if action == "kill" {
					rawIDs := fmt.Sprint(args["ConversationIds"])
					for _, id := range uuidTokenRe.FindAllString(rawIDs, -1) {
						if ch := children[id]; ch != nil && !ch.seededTerminal {
							ch.state = "stopped"
						}
					}
				}
			}
		case "SYSTEM_MESSAGE":
			content := entry.Content
			if m := subagentIdleRe.FindStringSubmatch(content); len(m) >= 2 {
				if ch := children[m[1]]; ch != nil && !ch.seededTerminal && !isTerminalChildStatus(ch.state) {
					ch.state = "idle"
				}
			} else if strings.Contains(content, "All your subagents and background tasks have been stopped") ||
				strings.Contains(content, "stopped due to user force cancellation") ||
				strings.Contains(content, "stopped due to server restart") {
				for _, ch := range children {
					if !ch.seededTerminal {
						ch.state = "stopped"
					}
				}
			}
		}
	}
}

// peek.go 实现超长 JSON-RPC 单行的 O(1) 行首/行尾 4 KiB 窗口词法窥探，绝不调用整行 json.Unmarshal。
package protocol

import (
	"encoding/json"
	"regexp"
	"strings"
)

const peekWindowBytes = 4 * 1024

// OversizedEnvelopePeek 保存从超长 JSON-RPC 帧首尾窗口中提取出的信封标量字段。
type OversizedEnvelopePeek struct {
	HasID      bool
	ID         RPCID
	Method     string
	ThreadID   string
	TurnID     string
	ItemID     string
	ItemType   string
	ItemStatus string
	Turn       map[string]any
}

var (
	reTrailingTopID     = regexp.MustCompile(`(?:\}|\]|"|-?\d+|true|false|null)\s*,\s*"id"\s*:\s*(-?\d+|"(?:[^"\\]|\\.)*")\s*(?:,\s*"(?:jsonrpc|method)"\s*:\s*"(?:[^"\\]|\\.)*")*\s*\}\s*$`)
	reTrailingTopMethod = regexp.MustCompile(`(?:\}|\]|"|-?\d+|true|false|null)\s*,\s*"method"\s*:\s*("(?:[^"\\]|\\.)*")\s*(?:,\s*"(?:jsonrpc|id)"\s*:\s*(?:-?\d+|"(?:[^"\\]|\\.)*"))*\s*\}\s*$`)
	reTurnMarker        = regexp.MustCompile(`"turn"\s*:\s*\{`)
	reErrorMarker       = regexp.MustCompile(`"error"\s*:\s*`)
)

// PeekOversizedEnvelope 从超长单行的首尾 4 KiB 窗口窥探关键信封字段。
func PeekOversizedEnvelope(line string) OversizedEnvelopePeek {
	head := line
	tail := ""
	if len(line) > peekWindowBytes {
		head = line[:peekWindowBytes]
		tail = line[len(line)-peekWindowBytes:]
	}
	return PeekOversizedWindows(head, tail)
}

// PeekOversizedWindows 综合行首词法深度扫描与行尾窗口正则补全，还原超限帧路由所需标量字段。
func PeekOversizedWindows(head, tail string) OversizedEnvelopePeek {
	st := scanHeadFragment(head)
	peek := st.peek
	if tail == "" {
		return peek
	}

	if !peek.HasID && peek.Method == "" {
		if id, ok := matchTrailingTopLevelID(tail); ok {
			peek.HasID = true
			peek.ID = id
		}
	}

	// 顶层已出现 result/error 键时必为响应帧；否则也只匹配位于顶层信封末尾的 "method"，避免命中消息体内的嵌套字段（如 HTTP "method":"POST"）。
	if peek.Method == "" && !st.sawResponseKey {
		if m, ok := matchTrailingTopLevelMethod(tail); ok {
			peek.Method = m
		}
	}
	if peek.ThreadID == "" {
		if v, ok := matchJSONStringField(tail, "threadId"); ok {
			peek.ThreadID = v
		}
	}
	if peek.TurnID == "" {
		if v, ok := matchJSONStringField(tail, "turnId"); ok {
			peek.TurnID = v
		}
	}
	if peek.ItemID == "" {
		if v, ok := matchJSONStringField(tail, "itemId"); ok {
			peek.ItemID = v
		}
	}

	mergeTailTurnObject(&peek, tail)
	mergeTailContextFields(&peek, st, tail)
	return peek
}

func mergeTailTurnObject(peek *OversizedEnvelopePeek, tail string) {
	loc := reTurnMarker.FindStringIndex(tail)
	if loc == nil {
		return
	}
	turnSub := tail[loc[0]:]
	turnStatus, hasStatus := matchJSONStringField(turnSub, "status")
	turnID, hasID := matchDirectObjectStringField(turnSub, "id")
	turnErr, hasErr := extractTailErrorValue(turnSub)
	if !hasID && !hasStatus && !hasErr {
		return
	}
	if peek.Turn == nil {
		peek.Turn = map[string]any{}
	}
	if hasID {
		if _, exists := peek.Turn["id"]; !exists {
			peek.Turn["id"] = turnID
		}
		if peek.TurnID == "" {
			peek.TurnID = turnID
		}
	}
	if hasStatus {
		if _, exists := peek.Turn["status"]; !exists {
			peek.Turn["status"] = turnStatus
		}
	}
	if hasErr {
		if _, exists := peek.Turn["error"]; !exists {
			peek.Turn["error"] = turnErr
		}
	}
}

func mergeTailContextFields(peek *OversizedEnvelopePeek, st headScanState, tail string) {
	isTurnEvent := st.sawTurnContext || strings.HasPrefix(peek.Method, "turn/")
	isItemEvent := st.sawItemContext || strings.HasPrefix(peek.Method, "item/")

	if isItemEvent && peek.ItemType == "" {
		if v, ok := matchJSONStringField(tail, "type"); ok {
			peek.ItemType = v
		}
	}
	if isTurnEvent {
		if turnErr, ok := extractTailErrorValue(tail); ok {
			if peek.Turn == nil {
				peek.Turn = map[string]any{}
			}
			if _, exists := peek.Turn["error"]; !exists {
				peek.Turn["error"] = turnErr
			}
		}
	}
	if isTurnEvent && peek.TurnID == "" {
		if v, ok := matchTrailingScopedStringField(tail, "id"); ok {
			peek.TurnID = v
			if peek.Turn == nil {
				peek.Turn = map[string]any{}
			}
			if _, exists := peek.Turn["id"]; !exists {
				peek.Turn["id"] = v
			}
		}
	} else if isItemEvent && peek.ItemID == "" {
		if v, ok := matchTrailingScopedStringField(tail, "id"); ok {
			peek.ItemID = v
		}
	}

	if status, ok := matchJSONStringField(tail, "status"); ok {
		if isTurnEvent {
			if peek.Turn == nil {
				peek.Turn = map[string]any{}
			}
			if _, exists := peek.Turn["status"]; !exists {
				peek.Turn["status"] = status
			}
		} else if isItemEvent && peek.ItemStatus == "" {
			peek.ItemStatus = status
		}
	}
}

func matchTrailingTopLevelMethod(tail string) (string, bool) {
	m := reTrailingTopMethod.FindStringSubmatch(tail)
	if len(m) < 2 {
		return "", false
	}
	var out string
	if err := json.Unmarshal([]byte(m[1]), &out); err != nil {
		return "", false
	}
	return out, true
}

func matchDirectObjectStringField(objFragment, key string) (string, bool) {
	braceIdx := strings.IndexByte(objFragment, '{')
	if braceIdx < 0 {
		return "", false
	}
	s := objFragment[braceIdx:]
	depth := 0
	inStr := false
	esc := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inStr {
			if esc {
				esc = false
				continue
			}
			if ch == '\\' {
				esc = true
			} else if ch == '"' {
				inStr = false
			}
			continue
		}
		switch ch {
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth <= 0 {
				return "", false
			}
		case '"':
			if depth == 1 {
				k, _, nextIdx, ok := readJSONStringToken(s, i)
				if !ok {
					return "", false
				}
				j := skipWS(s, nextIdx)
				if j < len(s) && s[j] == ':' {
					if k == key {
						val, _, _, vok := readJSONScalarToken(s, j+1)
						if vok {
							if str, ok := val.(string); ok {
								return str, true
							}
						}
					}
				}
				i = nextIdx - 1
				continue
			}
			inStr = true
		}
	}
	return "", false
}

func matchTrailingScopedStringField(tail, key string) (string, bool) {
	re, err := regexp.Compile(`"` + regexp.QuoteMeta(key) + `"\s*:\s*("(?:[^"\\]|\\.)*")\s*(?:,\s*"(?:status|type|error|items|threadId|turnId)"|\}\s*\}|\}\s*,\s*"(?:threadId|turnId|method|id)")`)
	if err != nil {
		return "", false
	}
	m := re.FindStringSubmatch(tail)
	if len(m) < 2 {
		return "", false
	}
	var out string
	if err := json.Unmarshal([]byte(m[1]), &out); err != nil {
		return "", false
	}
	return out, true
}

func extractTailErrorValue(fragment string) (any, bool) {
	locs := reErrorMarker.FindAllStringIndex(fragment, -1)
	if len(locs) == 0 {
		return nil, false
	}
	sub := fragment[locs[len(locs)-1][1]:]
	i := skipWS(sub, 0)
	if i >= len(sub) {
		return nil, false
	}
	switch sub[i] {
	case 'n':
		return nil, false
	case '"':
		s, _, _, ok := readJSONStringToken(sub, i)
		if !ok || strings.TrimSpace(s) == "" {
			return nil, false
		}
		return s, true
	case '{':
		if rawObj, ok := sliceBalancedJSONObject(sub[i:]); ok {
			var parsed map[string]any
			if json.Unmarshal([]byte(rawObj), &parsed) == nil && len(parsed) > 0 {
				return parsed, true
			}
		}
		fallback := map[string]any{}
		if msg, ok := matchJSONStringField(sub[i:], "message"); ok && msg != "" {
			fallback["message"] = msg
		}
		if details, ok := matchJSONStringField(sub[i:], "additionalDetails"); ok && details != "" {
			fallback["additionalDetails"] = details
		}
		if info, ok := matchJSONStringField(sub[i:], "codexErrorInfo"); ok && info != "" {
			fallback["codexErrorInfo"] = info
		}
		if len(fallback) > 0 {
			return fallback, true
		}
	}
	return nil, false
}

func sliceBalancedJSONObject(s string) (string, bool) {
	if len(s) == 0 || s[0] != '{' {
		return "", false
	}
	depth := 0
	inStr := false
	esc := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inStr {
			if esc {
				esc = false
				continue
			}
			if ch == '\\' {
				esc = true
			} else if ch == '"' {
				inStr = false
			}
			continue
		}
		if ch == '"' {
			inStr = true
		} else if ch == '{' {
			depth++
		} else if ch == '}' {
			depth--
			if depth == 0 {
				return s[:i+1], true
			}
		}
	}
	return "", false
}

func matchJSONStringField(fragment, key string) (string, bool) {
	re, err := regexp.Compile(`"` + regexp.QuoteMeta(key) + `"\s*:\s*("(?:[^"\\]|\\.)*")`)
	if err != nil {
		return "", false
	}
	m := re.FindStringSubmatch(fragment)
	if len(m) < 2 {
		return "", false
	}
	var out string
	if err := json.Unmarshal([]byte(m[1]), &out); err != nil {
		return "", false
	}
	return out, true
}

func matchTrailingTopLevelID(tail string) (RPCID, bool) {
	m := reTrailingTopID.FindStringSubmatch(tail)
	if len(m) < 2 {
		return RPCID{}, false
	}
	return ParseRPCID(json.RawMessage(m[1]))
}

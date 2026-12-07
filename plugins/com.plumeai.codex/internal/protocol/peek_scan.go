// peek_scan.go 实现超长 JSON-RPC 帧行首窗口的词法深度扫描与标量记号解析。
package protocol

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

type headScanState struct {
	peek           OversizedEnvelopePeek
	sawItemContext bool
	sawTurnContext bool
	sawResponseKey bool
}

type scanFrame struct {
	kind string // "object" | "array"
	key  string
}

func scanHeadFragment(head string) headScanState {
	var st headScanState
	stack := make([]scanFrame, 0, 8)
	pendingKey := ""
	hasPendingKey := false
	expectingKey := false

	i := skipWS(head, 0)
	for i < len(head) {
		switch head[i] {
		case '{':
			ck := ""
			if hasPendingKey {
				ck = pendingKey
			}
			pendingKey, hasPendingKey = "", false
			if ck == "item" {
				st.sawItemContext = true
			}
			if ck == "turn" {
				st.sawTurnContext = true
			}
			stack = append(stack, scanFrame{kind: "object", key: ck})
			expectingKey = true
			i = skipWS(head, i+1)
		case '[':
			pendingKey, hasPendingKey = "", false
			stack = append(stack, scanFrame{kind: "array"})
			expectingKey = false
			i = skipWS(head, i+1)
		case '}', ']':
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			pendingKey, hasPendingKey = "", false
			expectingKey = false
			i = skipWS(head, i+1)
		case ',':
			pendingKey, hasPendingKey = "", false
			expectingKey = len(stack) > 0 && stack[len(stack)-1].kind == "object"
			i = skipWS(head, i+1)
		case ':':
			expectingKey = false
			var top *scanFrame
			if len(stack) > 0 {
				top = &stack[len(stack)-1]
			}
			if len(stack) == 1 && top != nil && top.kind == "object" && hasPendingKey &&
				(pendingKey == "result" || pendingKey == "error") {
				st.sawResponseKey = true
			}
			i = skipWS(head, i+1)
			if i < len(head) && (head[i] == '{' || head[i] == '[') {
				continue
			}
			if hasPendingKey && top != nil && top.kind == "object" {
				val, raw, nextIdx, ok := readJSONScalarToken(head, i)
				if ok {
					grandparentKey := ""
					if len(stack) >= 2 {
						grandparentKey = stack[len(stack)-2].key
					}
					applyHeadScalar(&st, len(stack), grandparentKey, top.key, pendingKey, val, raw)
					pendingKey, hasPendingKey = "", false
					i = skipWS(head, nextIdx)
					continue
				}
				return st
			}
		case '"':
			s, _, nextIdx, ok := readJSONStringToken(head, i)
			if !ok {
				return st
			}
			if len(stack) > 0 && stack[len(stack)-1].kind == "object" && expectingKey {
				pendingKey, hasPendingKey = s, true
				expectingKey = false
			}
			i = skipWS(head, nextIdx)
		default:
			_, _, nextIdx, ok := readJSONScalarToken(head, i)
			if ok {
				i = skipWS(head, nextIdx)
				continue
			}
			i++
		}
	}
	return st
}

func applyHeadScalar(st *headScanState, depth int, grandparentKey, parentKey, key string, val any, raw json.RawMessage) {
	if depth == 1 {
		if key == "id" && !st.peek.HasID {
			if id, ok := ParseRPCID(raw); ok {
				st.peek.HasID = true
				st.peek.ID = id
			}
		} else if key == "method" && st.peek.Method == "" {
			if s, ok := val.(string); ok {
				st.peek.Method = s
			}
		}
		return
	}
	if depth == 2 && parentKey == "params" {
		if s, ok := val.(string); ok {
			switch key {
			case "threadId":
				if st.peek.ThreadID == "" {
					st.peek.ThreadID = s
				}
			case "turnId":
				if st.peek.TurnID == "" {
					st.peek.TurnID = s
				}
			case "itemId":
				if st.peek.ItemID == "" {
					st.peek.ItemID = s
				}
			}
		}
		return
	}
	switch parentKey {
	case "item":
		if s, ok := val.(string); ok {
			switch key {
			case "id":
				if st.peek.ItemID == "" {
					st.peek.ItemID = s
				}
			case "type":
				if st.peek.ItemType == "" {
					st.peek.ItemType = s
				}
			case "status":
				if st.peek.ItemStatus == "" {
					st.peek.ItemStatus = s
				}
			}
		}
	case "turn":
		if st.peek.Turn == nil {
			st.peek.Turn = map[string]any{}
		}
		if _, exists := st.peek.Turn[key]; !exists {
			st.peek.Turn[key] = val
		}
		if key == "id" && st.peek.TurnID == "" {
			if s, ok := val.(string); ok {
				st.peek.TurnID = s
			}
		}
	case "error":
		if grandparentKey == "turn" && val != nil {
			if st.peek.Turn == nil {
				st.peek.Turn = map[string]any{}
			}
			errMap, _ := st.peek.Turn["error"].(map[string]any)
			if errMap == nil {
				errMap = map[string]any{}
				st.peek.Turn["error"] = errMap
			}
			if _, exists := errMap[key]; !exists {
				errMap[key] = val
			}
		}
	case "thread":
		if key == "id" && st.peek.ThreadID == "" {
			if s, ok := val.(string); ok {
				st.peek.ThreadID = s
			}
		}
	}
}

func skipWS(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\r' || s[i] == '\n') {
		i++
	}
	return i
}

func readJSONStringToken(s string, start int) (string, json.RawMessage, int, bool) {
	i := start + 1
	for i < len(s) {
		if s[i] == '\\' {
			i += 2
			continue
		}
		if s[i] == '"' {
			raw := s[start : i+1]
			var out string
			if err := json.Unmarshal([]byte(raw), &out); err != nil {
				return "", nil, i + 1, false
			}
			return out, json.RawMessage(raw), i + 1, true
		}
		i++
	}
	return "", nil, len(s), false
}

func readJSONScalarToken(s string, start int) (any, json.RawMessage, int, bool) {
	i := skipWS(s, start)
	if i >= len(s) {
		return nil, nil, i, false
	}
	ch := s[i]
	if ch == '"' {
		return readJSONStringToken(s, i)
	}
	if ch == '-' || (ch >= '0' && ch <= '9') {
		end := i + 1
		for end < len(s) && isNumChar(s[end]) {
			end++
		}
		raw := s[i:end]
		if iv, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return float64(iv), json.RawMessage(raw), end, true
		}
		if fv, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(fv) && !math.IsInf(fv, 0) {
			return fv, json.RawMessage(raw), end, true
		}
		return nil, nil, i, false
	}
	if strings.HasPrefix(s[i:], "true") {
		return true, json.RawMessage("true"), i + 4, true
	}
	if strings.HasPrefix(s[i:], "false") {
		return false, json.RawMessage("false"), i + 5, true
	}
	if strings.HasPrefix(s[i:], "null") {
		return nil, json.RawMessage("null"), i + 4, true
	}
	return nil, nil, i, false
}

func isNumChar(c byte) bool {
	return (c >= '0' && c <= '9') || c == 'e' || c == 'E' || c == '.' || c == '+' || c == '-'
}

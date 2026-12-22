// ansi_highlight.go 为 SSH PTY 字节流提供安全、可开关的 VT 状态感知输出着色器：
// 仅对默认前景色且已换行的普通输出文本高亮 IP/CIDR、MAC、URL 与 ERROR/WARN 关键词，
// 自动避开备用屏（vim/htop/tmux）、已有 ANSI 颜色与未换行输入回显，不破坏光标列宽与 TUI 状态。
package sshplugin

import (
	"bytes"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

type vtEscState uint8

const (
	vtPlain vtEscState = iota
	vtESC
	vtCSI
	vtOSC
	vtOSCEsc
	vtStr
	vtStrEsc
)

// ptyHighlighter 在单条 PTY 流内维护轻量化 VT 转义与前景色状态，跨分片保持一致。
type ptyHighlighter struct {
	state     vtEscState
	altScreen bool
	fgCustom  bool
	csiBuf    []byte
}

// single-pass 非重叠词元正则：优先匹配 URL、MAC、IPv4/CIDR，再匹配日志级 ERROR/WARN 关键词。
var highlightTokenRe = regexp.MustCompile(
	`https?://[^\s"'<>()\[\]{}]+` +
		`|\b(?:[0-9a-fA-F]{2}:){5}[0-9a-fA-F]{2}\b` +
		`|\b(?:\d{1,3}\.){3}\d{1,3}(?:/\d{1,2})?\b` +
		`|\b(?:ERROR|FATAL|PANIC|CRITICAL|FAILED|DENIED)\b` +
		`|\b(?:WARN|WARNING)\b`,
)

// Process 在保持 VT 状态准确同步的前提下按开关决定是否对已换行默认色文本注入前景色 SGR。
func (h *ptyHighlighter) Process(chunk []byte, enabled bool) []byte {
	if len(chunk) == 0 {
		return chunk
	}
	if !enabled {
		h.advanceOnly(chunk)
		return chunk
	}
	lastNL := bytes.LastIndexByte(chunk, '\n')
	if lastNL < 0 {
		// 未换行分片多为交互输入回显或提示符，绝不插入 ANSI 序列以免干扰 readline 编辑。
		h.advanceOnly(chunk)
		return chunk
	}

	complete := chunk[:lastNL+1]
	tail := chunk[lastNL+1:]

	var out bytes.Buffer
	out.Grow(len(chunk) + 32)
	plainStart := -1

	flushPlain := func(end int) {
		if plainStart < 0 || plainStart >= end {
			plainStart = -1
			return
		}
		seg := complete[plainStart:end]
		if !h.altScreen && !h.fgCustom {
			writeHighlightedSegment(&out, seg)
		} else {
			out.Write(seg)
		}
		plainStart = -1
	}

	for i, b := range complete {
		if h.state == vtPlain {
			if b == 0x1b {
				flushPlain(i)
				out.WriteByte(b)
				h.state = vtESC
				continue
			}
			if plainStart < 0 {
				plainStart = i
			}
			continue
		}
		out.WriteByte(b)
		h.stepEscape(b)
	}
	flushPlain(len(complete))

	if len(tail) > 0 {
		h.advanceOnly(tail)
		out.Write(tail)
	}
	return out.Bytes()
}

func (h *ptyHighlighter) advanceOnly(data []byte) {
	for _, b := range data {
		if h.state == vtPlain {
			if b == 0x1b {
				h.state = vtESC
			}
			continue
		}
		h.stepEscape(b)
	}
}

func (h *ptyHighlighter) stepEscape(b byte) {
	switch h.state {
	case vtESC:
		switch b {
		case '[':
			h.state = vtCSI
			h.csiBuf = h.csiBuf[:0]
		case ']':
			h.state = vtOSC
		case 'P', '^', '_':
			h.state = vtStr
		case 'c':
			// RIS 终端硬重置：恢复默认前景色并退出备用屏。
			h.altScreen = false
			h.fgCustom = false
			h.state = vtPlain
		default:
			if b >= 0x20 && b <= 0x2f {
				return
			}
			h.state = vtPlain
		}
	case vtCSI:
		if b >= 0x40 && b <= 0x7e {
			h.applyCSI(h.csiBuf, b)
			h.csiBuf = h.csiBuf[:0]
			h.state = vtPlain
			return
		}
		if len(h.csiBuf) < 64 {
			h.csiBuf = append(h.csiBuf, b)
		}
	case vtOSC:
		if b == 0x07 {
			h.state = vtPlain
		} else if b == 0x1b {
			h.state = vtOSCEsc
		}
	case vtOSCEsc:
		if b == '\\' {
			h.state = vtPlain
		} else if b != 0x1b {
			h.state = vtOSC
		}
	case vtStr:
		if b == 0x1b {
			h.state = vtStrEsc
		}
	case vtStrEsc:
		if b == '\\' {
			h.state = vtPlain
		} else if b != 0x1b {
			h.state = vtStr
		}
	}
}

func (h *ptyHighlighter) applyCSI(params []byte, final byte) {
	switch final {
	case 'h', 'l':
		if len(params) == 0 || params[0] != '?' {
			return
		}
		for _, part := range strings.Split(string(params[1:]), ";") {
			if part == "1049" || part == "1047" || part == "47" {
				h.altScreen = final == 'h'
			}
		}
	case 'm':
		if len(params) == 0 {
			h.fgCustom = false
			return
		}
		parts := strings.Split(string(params), ";")
		for i := 0; i < len(parts); i++ {
			code, err := strconv.Atoi(parts[i])
			if err != nil {
				continue
			}
			switch {
			case code == 0 || code == 39:
				h.fgCustom = false
			case (code >= 30 && code <= 37) || (code >= 90 && code <= 97):
				h.fgCustom = true
			case code == 38:
				h.fgCustom = true
				if i+1 < len(parts) {
					switch parts[i+1] {
					case "5":
						i += 2
					case "2":
						i += 4
					}
				}
			case code == 48:
				if i+1 < len(parts) {
					switch parts[i+1] {
					case "5":
						i += 2
					case "2":
						i += 4
					}
				}
			}
		}
	}
}

func writeHighlightedSegment(out *bytes.Buffer, seg []byte) {
	locs := highlightTokenRe.FindAllIndex(seg, -1)
	if len(locs) == 0 {
		out.Write(seg)
		return
	}
	pos := 0
	for _, loc := range locs {
		start, end := loc[0], loc[1]
		if start < pos {
			continue
		}
		tok := string(seg[start:end])
		code := classifyHighlightCode(seg, start, end, tok)
		if code == "" {
			continue
		}
		out.Write(seg[pos:start])
		out.WriteString(code)
		out.Write(seg[start:end])
		out.WriteString("\x1b[39m")
		pos = end
	}
	out.Write(seg[pos:])
}

func classifyHighlightCode(seg []byte, start, end int, tok string) string {
	switch {
	case strings.HasPrefix(tok, "http://") || strings.HasPrefix(tok, "https://"):
		return "\x1b[96m"
	case strings.Contains(tok, ":"):
		return "\x1b[95m"
	case strings.Contains(tok, "."):
		if !isValidIPv4Token(seg, start, end, tok) {
			return ""
		}
		return "\x1b[95m"
	case tok == "WARN" || tok == "WARNING":
		return "\x1b[93m"
	default:
		return "\x1b[91m"
	}
}

func isValidIPv4Token(seg []byte, start, end int, tok string) bool {
	if start > 0 {
		prev := seg[start-1]
		if prev == '.' || (prev >= '0' && prev <= '9') || (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') {
			return false
		}
	}
	if end < len(seg) {
		next := seg[end]
		if next == '.' || (next >= '0' && next <= '9') {
			return false
		}
	}
	if strings.Contains(tok, "/") {
		p, err := netip.ParsePrefix(tok)
		return err == nil && p.Addr().Is4()
	}
	a, err := netip.ParseAddr(tok)
	return err == nil && a.Is4()
}

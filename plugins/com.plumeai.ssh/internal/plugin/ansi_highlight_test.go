// ansi_highlight_test.go 验证 VT 状态感知输出着色器对 IP/URL/日志级高亮、备用屏豁免、已有颜色保护与未换行回显安全。
package sshplugin

import (
	"strings"
	"testing"
)

func TestPTYHighlighterMOTDAndPrompt(t *testing.T) {
	var h ptyHighlighter
	in := []byte(
		"Linux localhost 6.12.117+deb13-cloud-amd64 #1 SMP\r\n" +
			"Last login: Tue Dec 22 00:29:14 2026 from 183.250.1.221\r\n" +
			"root@localhost:~# ",
	)
	got := string(h.Process(in, true))
	if !strings.Contains(got, "from \x1b[95m183.250.1.221\x1b[39m\r\n") {
		t.Fatalf("expected IPv4 highlighted in bright magenta, got %q", got)
	}
	if strings.Contains(got, "\x1b[95m6.12.117") {
		t.Fatalf("kernel version must not be highlighted as IPv4: %q", got)
	}
	if !strings.HasSuffix(got, "root@localhost:~# ") {
		t.Fatalf("trailing prompt without newline must stay untouched, got %q", got)
	}
}

func TestPTYHighlighterSkipsAltScreenCustomFGAndPartialEcho(t *testing.T) {
	var h ptyHighlighter

	// 1. 未换行交互输入回显绝不注入 ANSI。
	echo := []byte("ping 10.0.0.1 ERROR")
	if got := string(h.Process(echo, true)); got != string(echo) {
		t.Fatalf("partial non-newline chunk must stay raw, got %q", got)
	}

	// 2. 进入备用屏（跨分片切分的 CSI）后全量透传，退出备用屏后恢复着色。
	p1 := h.Process([]byte("\x1b[?1049"), true)
	p2 := h.Process([]byte("hERROR 10.0.0.1\r\n"), true)
	if strings.Contains(string(p1)+string(p2), "\x1b[91m") || strings.Contains(string(p2), "\x1b[95m") {
		t.Fatalf("alternate screen output must not be highlighted: %q", string(p2))
	}
	afterAlt := string(h.Process([]byte("\x1b[?1049lWARN https://example.com\r\n"), true))
	if !strings.Contains(afterAlt, "\x1b[93mWARN\x1b[39m") || !strings.Contains(afterAlt, "\x1b[96mhttps://example.com\x1b[39m") {
		t.Fatalf("highlighting should resume after leaving alt screen: %q", afterAlt)
	}

	// 3. 远端已有自定义前景色时保持原色，重置后恢复。
	colored := string(h.Process([]byte("\x1b[32mERROR 192.168.1.1\x1b[0m FAILED 10.2.3.4/24\r\n"), true))
	if !strings.Contains(colored, "\x1b[32mERROR 192.168.1.1\x1b[0m") {
		t.Fatalf("remote colored segment must remain untouched: %q", colored)
	}
	if !strings.Contains(colored, "\x1b[91mFAILED\x1b[39m \x1b[95m10.2.3.4/24\x1b[39m") {
		t.Fatalf("default-fg tail after reset should be highlighted: %q", colored)
	}

	// 4. 拒绝非法八位段与版本号样式。
	badIP := string(h.Process([]byte("v1.2.3.4 999.1.1.1 1.2.3.4.5\r\n"), true))
	if strings.Contains(badIP, "\x1b[95m") {
		t.Fatalf("invalid IPv4/version tokens must not be highlighted: %q", badIP)
	}

	// 5. 关闭开关时原样返回。
	off := []byte("ERROR 1.2.3.4\r\n")
	if got := string(h.Process(off, false)); got != string(off) {
		t.Fatalf("disabled highlighter must return raw bytes, got %q", got)
	}
}

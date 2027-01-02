package voice

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func TestManifestValidatesAndReplyTransformsHideSpeakTags(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	m, err := pluginapi.ParseManifest(raw)
	if err != nil {
		t.Fatalf("manifest.json must pass strict ParseManifest: %v", err)
	}
	if m.ID != "com.plumeai.voice" {
		t.Fatalf("unexpected manifest id: %q", m.ID)
	}

	// 验证 manifest 中的两条零 IPC reply_transform 正则对完整闭合与流式半截标签均 100% 隐藏。
	var rules []*regexp.Regexp
	for _, slot := range m.UISlots {
		if slot.Kind != pluginapi.UISlotReplyTransform {
			continue
		}
		var r struct {
			Match   string `json:"match"`
			Replace string `json:"replace"`
		}
		if err := json.Unmarshal(slot.ReplyTransform, &r); err != nil {
			t.Fatalf("decode replyTransform %s: %v", slot.ID, err)
		}
		re, err := regexp.Compile(r.Match)
		if err != nil {
			t.Fatalf("compile replyTransform %s regex: %v", slot.ID, err)
		}
		rules = append(rules, re)
	}
	if len(rules) != 2 {
		t.Fatalf("期望 2 条 reply_transform 规则，got=%d", len(rules))
	}
	applyAll := func(s string) string {
		for _, re := range rules {
			s = re.ReplaceAllString(s, "")
		}
		return s
	}

	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "闭合标签完整隐藏",
			in:   "这是正文。\n\n```go\nfmt.Println()\n```\n<plume-speak>这里有一段打印示例。</plume-speak>\n\n继续说明。",
			want: "这是正文。\n\n```go\nfmt.Println()\n```\n\n继续说明。",
		},
		{
			name: "流式末尾刚吐出半截标签名",
			in:   "代码写完了：\n<plume-spe",
			want: "代码写完了：",
		},
		{
			name: "流式末尾未闭合口播内容",
			in:   "这是表格说明：\n<plume-speak>这张表格对比了三款显卡的显存和带宽",
			want: "这是表格说明：",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := applyAll(tc.in); got != tc.want {
				t.Fatalf("hide transform mismatch:\n got: %q\nwant: %q", got, tc.want)
			}
		})
	}
}

func TestBuildSpeakScriptWithHiddenSummariesAndLegacyFallback(t *testing.T) {
	// 1. 带有 <plume-speak> 隐藏概括的新回复：跳过代码与表格原文，自然念出概括并清洗 Markdown 符号。
	withTags := strings.Join([]string{
		"### 性能对比",
		"",
		"下面展示 **RTX Pro 6000** 的测试结果，详见 [报告](https://example.com/r)：",
		"",
		"| 模型 | 延迟 |",
		"| --- | --- |",
		"| VoxCPM2 | 180ms |",
		"",
		"<plume-speak>这张对比表显示 VoxCPM2 的首包延迟只有一百八十毫秒。</plume-speak>",
		"",
		"```go",
		"func main() { println(\"hi\") }",
		"```",
		"<plume-speak>这段 Go 代码演示了最简入口函数。</plume-speak>",
		"",
		":followup[要不要我带你过一遍核心操作]",
	}, "\n")

	script := BuildSpeakScript(withTags)
	if strings.Contains(script, "```") || strings.Contains(script, "func main") || strings.Contains(script, "| 模型 |") {
		t.Fatalf("口播稿不应读出原始代码或表格符号:\n%s", script)
	}
	if strings.Contains(script, ":followup") || strings.Contains(script, "要不要我带你过一遍核心操作") {
		t.Fatalf("口播稿不应读出隐藏追问建议指令:\n%s", script)
	}
	if strings.Contains(script, "**") || strings.Contains(script, "https://") || strings.Contains(script, "<plume-speak>") {
		t.Fatalf("口播稿不应包含 Markdown 符号、URL 或标签:\n%s", script)
	}
	if !strings.Contains(script, "这张对比表显示 VoxCPM2 的首包延迟只有一百八十毫秒") || !strings.Contains(script, "这段 Go 代码演示了最简入口函数") {
		t.Fatalf("口播稿缺少模型生成的隐藏口播概括:\n%s", script)
	}

	// 2. 无 <plume-speak> 的旧消息：自动为代码块、Mermaid 流程图、表格和图片生成自然兜底概括。
	legacy := strings.Join([]string{
		"请看架构：",
		"```mermaid",
		"graph TD; A-->B",
		"```",
		"![架构图](https://example.com/a.png)",
		"| 指标 | 数值 |",
		"| --- | --- |",
		"| QPS | 120 |",
		"| P99 | 180ms |",
	}, "\n")
	legacyScript := BuildSpeakScript(legacy)
	if !strings.Contains(legacyScript, "流程图") || !strings.Contains(legacyScript, "架构图") || !strings.Contains(legacyScript, "共 2 行数据") {
		t.Fatalf("旧消息兜底概括不完整:\n%s", legacyScript)
	}

	// 3. 自然分句：首句紧凑低延迟，小数点和版本号不被错误切碎。
	chunks := SplitSpeakChunks("这款流式语音合成服务在跨内网环境下的首包延迟仅 180.5ms，听感非常顺滑自然。接下来我们看 v1.7b 模型在多语言方言上的实际表现！支持粤语、四川话与中英混读。")
	if len(chunks) < 2 {
		t.Fatalf("长句应按自然句界分段，got=%v", chunks)
	}
	if !strings.Contains(chunks[0], "180.5ms") || !strings.Contains(chunks[1], "v1.7b") {
		t.Fatalf("小数点或版本号被错误拆断: %v", chunks)
	}
}

func TestBuildSpeakContextPatchToggle(t *testing.T) {
	respOn, err := BuildSpeakContextPatch(json.RawMessage(`{"ownSections":[]}`), true)
	if err != nil || len(respOn.Patch) == 0 {
		t.Fatalf("开启口播概括时应产出 model.context 补丁: resp=%+v err=%v", respOn, err)
	}
	var patchOn pluginapi.ModelContextPatch
	if err := json.Unmarshal(respOn.Patch, &patchOn); err != nil {
		t.Fatalf("unmarshal patchOn: %v", err)
	}
	if len(patchOn.Upsert) != 1 || patchOn.Upsert[0].Key != speakContextKey {
		t.Fatalf("upsert 段异常: %+v", patchOn)
	}

	// 关闭时移除既有段
	respOff, err := BuildSpeakContextPatch(json.RawMessage(`{"ownSections":[{"key":"voice_speak_summary","bytes":100}]}`), false)
	if err != nil {
		t.Fatalf("关闭口播概括补丁失败: %v", err)
	}
	var patchOff pluginapi.ModelContextPatch
	if err := json.Unmarshal(respOff.Patch, &patchOff); err != nil {
		t.Fatalf("unmarshal patchOff: %v", err)
	}
	if len(patchOff.Remove) != 1 || patchOff.Remove[0] != speakContextKey {
		t.Fatalf("关闭时应移除既有段: %+v", patchOff)
	}
}

func TestUIDocumentsStrictValidation(t *testing.T) {
	cfg := DefaultConfig()
	for _, phase := range []ttsPhase{ttsIdle, ttsPlaying, ttsPaused} {
		doc := BuildReplyActionDocument("zh-Hans", "seq:3", phase, nil)
		if err := doc.Validate(); err != nil {
			t.Fatalf("reply_action phase=%d doc invalid: %v", phase, err)
		}
	}
	pausedDoc := BuildReplyActionDocument("zh-Hans", "seq:3", ttsPaused, &uischema.ReplyHighlightSpec{
		SessionID: "sess-1",
		Sentence:  "暂停态保留柔和定位高亮。",
		Focus:     "柔和定位",
		Dimmed:    true,
		Seekable:  true,
		DragTip:   "拖动可跳转到任意位置朗读",
	})
	if pausedDoc.ReplyAction.Highlight == nil || !pausedDoc.ReplyAction.Highlight.Dimmed || !pausedDoc.ReplyAction.Highlight.Seekable {
		t.Fatalf("暂停态应保留柔和定位高亮与可拖拽标记: %+v", pausedDoc.ReplyAction.Highlight)
	}
	if pausedDoc.ReplyAction.ActiveIcon != "volume-2" || pausedDoc.ReplyAction.ActiveTooltip != "继续朗读" || pausedDoc.ReplyAction.KeepVisibleWhenActive {
		t.Fatalf("暂停态 reply_action 应恢复喇叭图标、显示「继续朗读」且不强制常显: %+v", pausedDoc.ReplyAction)
	}
	for _, phase := range []sttPhase{sttIdle, sttStarting, sttRecording, sttFinalizing} {
		doc := BuildComposerItemDocument("zh-Hans", cfg, phase, 0.65)
		if err := doc.Validate(); err != nil {
			t.Fatalf("composer_item phase=%d doc invalid: %v", phase, err)
		}
	}
	for _, loc := range []string{"zh-Hans", "en"} {
		doc := BuildSettingsDocument(loc, cfg, settingsBanner{text: "ok", tone: uischema.ToneSuccess})
		if err := doc.Validate(); err != nil {
			t.Fatalf("native_settings locale=%s doc invalid: %v", loc, err)
		}
	}
}

func TestCollectAssistantTurnTextSkipsToolsAndRejectsUserMessage(t *testing.T) {
	msgs := []storedSessionMessage{
		{Seq: 1, Role: "user", Content: []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}{{Type: "text", Text: "nano 或者 vim 介绍下"}}},
		{Seq: 2, Role: "assistant", Content: []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}{{Type: "text", Text: "先查一下本机配置。"}, {Type: "tool_use"}}},
		{Seq: 3, Role: "user", Content: []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}{{Type: "tool_result"}}},
		{Seq: 4, Role: "assistant", Content: []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}{{Type: "text", Text: "nano 简单直接，vim 是模式化编辑器。"}}},
		{Seq: 5, Role: "user", Content: []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}{{Type: "text", Text: "今天天气怎么样"}}},
	}

	// 1. 严禁朗读用户自己的发言气泡（seq:1 / seq:5）。
	if _, err := collectAssistantTurnText(msgs, 0); err == nil {
		t.Fatal("指向人类用户消息 seq:1 时必须拒绝，绝不能播报用户发言")
	}
	if _, err := collectAssistantTurnText(msgs, 4); err == nil {
		t.Fatal("指向人类用户消息 seq:5 时必须拒绝")
	}

	// 2. 指向多工具回合末条助手消息 seq:4 时，自动跳过工具行并完整拼接同回合正文（seq:2 + seq:4）。
	got, err := collectAssistantTurnText(msgs, 3)
	if err != nil {
		t.Fatalf("collectAssistantTurnText(seq:4) failed: %v", err)
	}
	if !strings.Contains(got, "先查一下本机配置。") || !strings.Contains(got, "nano 简单直接，vim 是模式化编辑器。") {
		t.Fatalf("多工具智能体回合正文拼接不完整: %q", got)
	}
	if strings.Contains(got, "nano 或者 vim 介绍下") || strings.Contains(got, "今天天气怎么样") {
		t.Fatalf("多工具回合聚合绝不可串入前后用户发言: %q", got)
	}
}

func TestLightweightLocalRefineStripsCountingAndLaughter(t *testing.T) {
	if got := lightweightLocalRefine("1 2 3 4 5 6 今天的天气非常好。"); got != "今天的天气非常好。" {
		t.Fatalf("本地兜底应剥离开头试音数数: got=%q", got)
	}
	if got := lightweightLocalRefine("今天天气怎么样？哈哈哈哈哈。"); got != "今天天气怎么样？" {
		t.Fatalf("本地兜底应剥离末尾无意义笑声: got=%q", got)
	}
}

func TestWebSocketClientLivePartialAndFinalCommit(t *testing.T) {
	// 启动纯标准库 RFC6455 Mock STT WebSocket 服务验证流式二进制上行 + partial/commit/final 闭环。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		key := r.Header.Get("Sec-WebSocket-Key")
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		conn, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()

		accept := computeWSAccept(key)
		_, _ = io.WriteString(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: "+accept+"\r\n\r\n")
		_ = rw.Flush()

		serverConn := &wsConn{conn: conn, br: bufio.NewReader(rw)}
		writeServerText := func(txt string) {
			b := []byte(txt)
			hdr := []byte{0x81, byte(len(b))}
			_, _ = conn.Write(append(hdr, b...))
		}

		var gotAudioBytes int
		for {
			op, payload, err := serverConn.ReadMessage()
			if err != nil {
				return
			}
			if op == wsOpBinary {
				gotAudioBytes += len(payload)
				if gotAudioBytes >= 640 {
					writeServerText(`{"type":"partial","text":"今天天气真不错"}`)
				}
			}
			if op == wsOpText && strings.Contains(string(payload), "commit") {
				writeServerText(`{"type":"final","text":"今天天气真不错！"}`)
				return
			}
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/audio/stream"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client, err := dialWebSocket(ctx, wsURL, "test-secret")
	if err != nil {
		t.Fatalf("dialWebSocket failed: %v", err)
	}
	defer client.Close()

	if err := client.WriteBinary(make([]byte, 1280)); err != nil {
		t.Fatalf("WriteBinary failed: %v", err)
	}
	op, p1, err := client.ReadMessage()
	if err != nil || op != wsOpText || !strings.Contains(string(p1), "partial") {
		t.Fatalf("期望收到 partial 文本帧: op=%d payload=%q err=%v", op, string(p1), err)
	}
	if err := client.WriteText(`{"type":"commit"}`); err != nil {
		t.Fatalf("WriteText commit failed: %v", err)
	}
	op2, p2, err := client.ReadMessage()
	if err != nil || op2 != wsOpText || !strings.Contains(string(p2), "今天天气真不错！") {
		t.Fatalf("期望收到 final 文本帧: op=%d payload=%q err=%v", op2, string(p2), err)
	}
}

func TestWAVSnifferAndEncoder(t *testing.T) {
	pcm := make([]byte, 640)
	binary.LittleEndian.PutUint16(pcm[0:2], 1234)
	wav := encodePCM16ToWAV(pcm, 16000, 1)
	sr, ch, stripped := sniffWAVOrRawPCM(wav, 0, 1, "whisper-1")
	if sr != 16000 || ch != 1 || len(stripped) != len(pcm) || binary.LittleEndian.Uint16(stripped[0:2]) != 1234 {
		t.Fatalf("WAV 解包不一致: sr=%d ch=%d len=%d", sr, ch, len(stripped))
	}

	// 验证 HTTP OpenAI 兼容 STT 路径
	var mu sync.Mutex
	var gotAuth string
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"text": "HTTP 识别结果。", "refined": true})
	}))
	defer httpSrv.Close()

	ctrl := newSTTController(nil)
	txt, _, didRefine, err := ctrl.transcribeHTTPWAV(context.Background(), httpSrv.URL+"/v1/audio/transcriptions", "k-http", DefaultConfig(), pcm, sttVoiceHints{})
	if err != nil || txt != "HTTP 识别结果。" || !didRefine {
		t.Fatalf("HTTP STT 识别失败: txt=%q refined=%v err=%v", txt, didRefine, err)
	}
	if gotAuth != "Bearer k-http" {
		t.Fatalf("HTTP STT 未携带 Bearer key: got=%q", gotAuth)
	}

	// 仅占位确保 base64 编码引用一致
	_ = base64.StdEncoding.EncodeToString(pcm[:4])
}

func TestBuildSpeakPlanAnchorsFocusUnitsAndSummaryBlocks(t *testing.T) {
	raw := "## nano：简单直接\n\n" +
		"nano 上手就能用，底部一直显示快捷键提示。\n\n" +
		"| 想做的事 | 命令 |\n| --- | --- |\n| 保存退出 | `:wq` |\n\n" +
		"<plume-speak>这张对比表总结了保存退出最常用的命令。</plume-speak>\n\n" +
		"```go\nfmt.Println(\"hi\")\n```\n" +
		"<plume-speak>这段 Go 代码示例演示了打印输出。</plume-speak>\n\n" +
		":followup[继续介绍 vim]"

	plan := BuildSpeakPlan([]turnMessageSource{{Seq: 2, Raw: raw}})
	if len(plan) != 4 {
		t.Fatalf("期望拆出 4 个结构化朗读段（标题+正文+表概括+代码概括），got=%d: %+v", len(plan), plan)
	}
	if plan[0].ID != "seg:0" || plan[0].MessageSeq != 2 || plan[0].Sentence != "nano：简单直接" || plan[0].Summary {
		t.Fatalf("首段标题结构异常: %+v", plan[0])
	}
	if plan[1].Sentence != "nano 上手就能用，底部一直显示快捷键提示。" || len(plan[1].Units) < 4 {
		t.Fatalf("正文句与自然语块切分异常: %+v", plan[1])
	}
	if plan[1].Units[0].Text != "nano" {
		t.Fatalf("英文词应整词保留不拆碎，got=%q", plan[1].Units[0].Text)
	}
	if !plan[2].Summary || plan[2].BlockKind != "table" || plan[2].BlockIndex != 0 || !strings.Contains(plan[2].SpeakText, "这张对比表") {
		t.Fatalf("表格概括段未绑定 table[0] 特殊总结标注: %+v", plan[2])
	}
	if !plan[3].Summary || plan[3].BlockKind != "code" || plan[3].BlockIndex != 0 || !strings.Contains(plan[3].SpeakText, "这段 Go 代码") {
		t.Fatalf("代码概括段未绑定 code[0] 特殊总结标注: %+v", plan[3])
	}

	// 验证图表（Mermaid / UI 数据图）、交互卡片（UI 卡 / <details>）与普通代码块完全独立归类且智能兜底。
	richRaw := "先看趋势图表：\n\n" +
		"```mermaid\nsequenceDiagram\nAlice->>Bob: Hello\n```\n" +
		"<plume-speak>这张时序图说明了客户端与服务端的握手顺序。</plume-speak>\n\n" +
		"```ui\ntitle: 季度营收对比\ntype: bar\nseries: [120, 180, 240]\n```\n\n" +
		"```ui\ntitle: 参数设置卡\ninputs: []\n```\n\n" +
		"<details><summary>完整调试日志</summary>\nline1\nline2\n</details>\n\n" +
		"```go\nprintln(1)\n```\n"
	richPlan := BuildSpeakPlan([]turnMessageSource{{Seq: 4, Raw: richRaw}})
	if len(richPlan) != 6 {
		t.Fatalf("期望拆出 6 段（正文+Mermaid图+UI图+UI卡+折叠卡+Go代码），got=%d: %+v", len(richPlan), richPlan)
	}
	if richPlan[1].BlockKind != "chart" || richPlan[1].BlockIndex != 0 || !strings.Contains(richPlan[1].SpeakText, "握手顺序") {
		t.Fatalf("Mermaid 应归类为 chart[0] 并采用隐藏概括: %+v", richPlan[1])
	}
	if richPlan[2].BlockKind != "chart" || richPlan[2].BlockIndex != 1 || !strings.Contains(richPlan[2].SpeakText, "季度营收对比") {
		t.Fatalf("含图表的 ui 块应归类为 chart[1] 并提取标题兜底: %+v", richPlan[2])
	}
	if richPlan[3].BlockKind != "card" || richPlan[3].BlockIndex != 0 || !strings.Contains(richPlan[3].SpeakText, "参数设置卡") {
		t.Fatalf("非图表 ui 块应归类为 card[0] 并提取标题兜底: %+v", richPlan[3])
	}
	if richPlan[4].BlockKind != "card" || richPlan[4].BlockIndex != 1 || !strings.Contains(richPlan[4].SpeakText, "完整调试日志") || strings.Contains(richPlan[4].SpeakText, "line1") {
		t.Fatalf("<details> 应归类为 card[1] 仅读 summary 标题不硬读折叠日志: %+v", richPlan[4])
	}
	if richPlan[5].BlockKind != "code" || richPlan[5].BlockIndex != 0 {
		t.Fatalf("普通 Go 代码块索引必须独立于图表与卡片，应为 code[0]: %+v", richPlan[5])
	}

	// 验证真实复杂技术列表项：屏幕保留短文件签与完整 URL 供零偏移高亮，口播自动转为自然顺耳口语且绝不念冗长目录与乱码。
	complexRaw := "- **代码位置**：`frontend/src/otherComponents/sbydsy/components/MatchList.vue`（级联组件）、`style/dialog.scss`（样式）；数据来自 `ydsy_change_field_category`。\n" +
		"- **待修**：①默认展开（`bottom-end` + `teleported=false`）；②在 1568×832 下复查。\n" +
		"- **验证入口**：本机 `http://127.0.0.1:19151/app/v2/index.html#/`，异动监测 → 点「查看明细列表」。\n"
	cPlan := BuildSpeakPlan([]turnMessageSource{{Seq: 6, Raw: complexRaw}})
	if len(cPlan) != 5 {
		t.Fatalf("复杂列表项按分号/句号期望拆为 5 句，got=%d: %+v", len(cPlan), cPlan)
	}
	if !strings.Contains(cPlan[0].Sentence, "MatchList.vue") || strings.Contains(cPlan[0].Sentence, "otherComponents") {
		t.Fatalf("屏幕锚定句应自动折叠嵌套路径为短文件名：got=%q", cPlan[0].Sentence)
	}
	if strings.Contains(cPlan[0].SpeakText, "otherComponents") || strings.Contains(cPlan[0].SpeakText, "sbydsy") || strings.Contains(cPlan[1].SpeakText, "ydsy_") {
		t.Fatalf("口播文本绝不应包含冗长目录或无元音前缀缩写：seg0=%q seg1=%q", cPlan[0].SpeakText, cPlan[1].SpeakText)
	}
	if !strings.Contains(cPlan[2].SpeakText, "第一") || !strings.Contains(cPlan[2].SpeakText, "等于") || !strings.Contains(cPlan[3].SpeakText, "1568 乘 832") {
		t.Fatalf("中文文档中含英文参数句仍应保持自然中文口播序号、等号与乘号：seg2=%q seg3=%q", cPlan[2].SpeakText, cPlan[3].SpeakText)
	}
	if !strings.Contains(cPlan[4].Sentence, "http://127.0.0.1:19151/app/v2/index.html#/") {
		t.Fatalf("屏幕锚定句必须完整保留 URL 以便高亮精准匹配：got=%q", cPlan[4].Sentence)
	}
	if strings.Contains(cPlan[4].SpeakText, "127.0.0.1") || !strings.Contains(cPlan[4].SpeakText, "页面链接") {
		t.Fatalf("口播文本应将本地 URL 自然口语化为页面链接而非逐字念 IP：got=%q", cPlan[4].SpeakText)
	}
	if !droppedAllEnglishCodeSwitch("帮我把 submit 改成 loading 状态", "帮我把提交改成加载状态") {
		t.Fatal("防擅自翻译护栏应识别并拦截将中英混说全翻成中文的异常输出")
	}
	if droppedAllEnglishCodeSwitch("帮我把 button 不对把 submit 改成 loading", "帮我把 submit 改成 loading") {
		t.Fatal("正确保留英文词的自纠结果不应被误拦")
	}
}

func TestSTTSilenceAutoFinalize(t *testing.T) {
	// 验证录音已检测到有效开口后，用户停说静音达到阈值会自动触发停录进入 finalizing 态。
	p, err := New(Options{})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	c := p.stt
	c.silenceAutoStop = 120 * time.Millisecond
	now := time.Now()
	c.mu.Lock()
	c.phase = sttRecording
	c.seqGen = 1
	c.useWS = false
	c.recStartedAt = now.Add(-1 * time.Second)
	c.lastVoiceAt = now.Add(-300 * time.Millisecond)
	c.lastChunkAt = now.Add(-60 * time.Millisecond)
	c.hasSpoken = true
	c.spokenDur = 400 * time.Millisecond
	c.mu.Unlock()

	pcmB64 := base64.StdEncoding.EncodeToString(make([]byte, 320))
	c.handleCaptureEvent(nil, 1, pluginapi.AudioIOEvent{
		Kind:        pluginapi.AudioIOEventCaptureChunk,
		PCM16Base64: pcmB64,
		Level:       0.005,
		Peak:        0.01,
	})
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		phase, _ := c.viewSnapshot()
		if phase != sttRecording {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("静音超过阈值后未自动触发停录定稿")
}

func TestTTSHighlightProgressAndPCM16Bounds(t *testing.T) {
	// 构造 48kHz 单声道 1s PCM：前 200ms 静音、中间 600ms 人声、尾 200ms 静音，验证精确起止边界检测。
	const sr = 48000
	pcm := make([]byte, sr*2)
	for i := sr / 5; i < sr*4/5; i++ {
		v := int16(9000)
		if i%2 == 1 {
			v = -9000
		}
		pcm[i*2] = byte(v)
		pcm[i*2+1] = byte(v >> 8)
	}
	sStart, sEnd, total := analyzePCM16SpeechBounds(pcm, sr, 1)
	if total < 995 || total > 1005 {
		t.Fatalf("总时长应约 1000ms，got=%.1f", total)
	}
	if sStart < 180 || sStart > 220 || sEnd < 780 || sEnd > 820 {
		t.Fatalf("人声起止边界应贴合 [200ms..800ms]，got=[%.1f..%.1f]", sStart, sEnd)
	}
}

// TestLiveEndpointCompatibility 按需读取环境变量 VOICE_LIVE_TEST_TTS / VOICE_LIVE_TEST_STT 验证真实服务协议互通（默认跳过）。
func TestLiveEndpointCompatibility(t *testing.T) {
	ttsBase := strings.TrimSpace(os.Getenv("VOICE_LIVE_TEST_TTS"))
	sttBase := strings.TrimSpace(os.Getenv("VOICE_LIVE_TEST_STT"))
	if ttsBase == "" && sttBase == "" {
		t.Skip("未设置 VOICE_LIVE_TEST_TTS / VOICE_LIVE_TEST_STT，跳过实机联调")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var pcm48 []byte
	if ttsBase != "" {
		endpoint, err := resolveTTSEndpoint(ttsBase)
		if err != nil {
			t.Fatalf("resolveTTSEndpoint: %v", err)
		}
		body, _ := json.Marshal(map[string]any{
			"model": "voxcpm2", "voice": "plume-male",
			"input": "你好，这是纯 Go 外置插件的实机流式联调测试。", "response_format": "pcm", "stream": true,
		})
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("live TTS HTTP failed: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("live TTS status=%d", resp.StatusCode)
		}
		raw, err := io.ReadAll(resp.Body)
		if err != nil || len(raw) < 9600 {
			t.Fatalf("live TTS PCM read failed: len=%d err=%v", len(raw), err)
		}
		sr, ch, stripped := sniffWAVOrRawPCM(raw, parseHeaderInt(resp.Header.Get("X-Audio-Sample-Rate")), 1, "voxcpm2")
		if sr != 48000 || ch != 1 || len(stripped) < 9600 {
			t.Fatalf("live TTS unexpected format: sr=%d ch=%d len=%d", sr, ch, len(stripped))
		}
		pcm48 = stripped
		t.Logf("live Go TTS OK: sr=%d ch=%d pcmBytes=%d", sr, ch, len(pcm48))
	}

	if sttBase != "" {
		endpoint, useWS, err := resolveSTTEndpoint(sttBase, STTModeWebSocket)
		if err != nil || !useWS {
			t.Fatalf("resolveSTTEndpoint: ep=%q ws=%v err=%v", endpoint, useWS, err)
		}
		ws, err := dialWebSocket(ctx, endpoint, "")
		if err != nil {
			t.Fatalf("live Go dialWebSocket failed: %v", err)
		}
		defer ws.Close()

		// 将 48kHz PCM 3:1 降采样为 16kHz（或发送静音兜底）
		var pcm16 []byte
		if len(pcm48) >= 6 {
			n16 := (len(pcm48) / 2) / 3
			pcm16 = make([]byte, n16*2)
			for i := 0; i < n16; i++ {
				s0 := int32(int16(binary.LittleEndian.Uint16(pcm48[(i*3)*2 : (i*3)*2+2])))
				s1 := int32(int16(binary.LittleEndian.Uint16(pcm48[(i*3+1)*2 : (i*3+1)*2+2])))
				s2 := int32(int16(binary.LittleEndian.Uint16(pcm48[(i*3+2)*2 : (i*3+2)*2+2])))
				binary.LittleEndian.PutUint16(pcm16[i*2:i*2+2], uint16(int16((s0+s1+s2)/3)))
			}
		} else {
			pcm16 = make([]byte, 16000*2)
		}
		step := 16000 * 2 * 60 / 1000
		for off := 0; off < len(pcm16); off += step {
			end := min(off+step, len(pcm16))
			if err := ws.WriteBinary(pcm16[off:end]); err != nil {
				t.Fatalf("live Go WS WriteBinary failed: %v", err)
			}
		}
		if err := ws.WriteText(`{"type":"commit"}`); err != nil {
			t.Fatalf("live Go WS commit failed: %v", err)
		}
		var finalText string
		for {
			op, payload, err := ws.ReadMessage()
			if err != nil {
				t.Fatalf("live Go WS ReadMessage failed before final: %v", err)
			}
			if op != wsOpText {
				continue
			}
			var msg struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if json.Unmarshal(payload, &msg) == nil && msg.Type == "final" {
				finalText = msg.Text
				break
			}
		}
		if strings.TrimSpace(finalText) == "" {
			t.Fatal("live Go WS STT returned empty final text")
		}
		t.Logf("live Go WS STT OK: final=%q", finalText)
	}
}

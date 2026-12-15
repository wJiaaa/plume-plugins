package app

import (
	"context"
	"strings"
	"testing"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestStreamSplitChunkNoticeRedactionAndZeroLatencyNormalText(t *testing.T) {
	var emitted []pluginapi.EngineTurnEvent
	srv := newParityTestServer(t, func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
		st := newTurnStreamState(ctx, run, presets.Default(), acpkit.ApprovalBridgeContext{})
		defer st.dispose()

		// 1. 普通正文必须零缓冲立即发射（handleMessageChunk 返回前即写入 textBuf）。
		st.handleMessageChunk("普通回复开场。")
		if st.text() != "普通回复开场。" {
			t.Errorf("normal text must bypass notice buffer immediately, got %q", st.text())
		}

		// 2. 跨两个 chunk 拆分的 #3501 验证链接必须完整检测并脱敏 plt=。
		st.handleMessageChunk(`⚠ Verification required (#3501): {"validation_url":"https://accounts.google.com/signin/continue?plt=SECRET_`)
		st.handleMessageChunk(`PART2&continue=https%3A%2F%2Fdevelopers.google.com%2Fgemini-code-assist%2Fauth%2Fauth_success_gemini"}` + "\n")

		verURL, needsVer := st.verificationChallenge(nil)
		if !needsVer || !strings.Contains(verURL, "plt=SECRET_PART2") {
			t.Errorf("expected split-chunk verification URL detected, needsVer=%v url=%q", needsVer, verURL)
		}
		if strings.Contains(st.text(), "SECRET_PART2") {
			t.Errorf("plt token leaked into textBuf: %q", st.text())
		}

		// 3. clearFatalError 应清掉 verificationURL 与验证报错正文片段，保留正常正文。
		st.clearFatalError()
		if u, need := st.verificationChallenge(nil); need || u != "" {
			t.Errorf("expected cleared verification state, got need=%v u=%q", need, u)
		}
		if st.text() != "普通回复开场。" {
			t.Errorf("expected error notice trimmed from textBuf after clearFatalError, got %q", st.text())
		}

		// 4. 无 ⚠ 前缀的跨 chunk 致命失败通知。
		st.handleMessageChunk("API key not valid.")
		st.handleMessageChunk(" Please pass a valid API key.")
		st.finishAll()
		if st.fatalError() == "" {
			t.Errorf("expected non-warning split-chunk fatal notice detected")
		}
		return pluginapi.EngineTurnResult{StopReason: "done"}, nil
	})
	h := plugintest.New(t, srv, plugintest.WithAllCapabilities())
	_, evs, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Text: "go"})
	if err != nil {
		t.Fatalf("RunEngineTurn failed: %v", err)
	}
	emitted = evs
	for _, ev := range emitted {
		if strings.Contains(ev.Text, "SECRET_PART2") {
			t.Fatalf("plt token leaked in emitted event: %+v", ev)
		}
	}
}

func TestCanReuseMCPServersAllowsAdditionsResetsOnRemovalOrURLChange(t *testing.T) {
	srvA := pluginapi.EngineMCPServer{Name: "plume", URL: "http://127.0.0.1:9001/mcp"}
	srvB := pluginapi.EngineMCPServer{Name: "github", URL: "http://127.0.0.1:9002/mcp"}
	srvAChanged := pluginapi.EngineMCPServer{Name: "plume", URL: "http://127.0.0.1:9999/mcp"}

	keysA := acpkit.CollectMCPServerKeys([]pluginapi.EngineMCPServer{srvA})
	fpA := acpkit.ComputeMCPFingerprint([]pluginapi.EngineMCPServer{srvA})
	persisted := &acpkit.PersistedSessionState{
		NativeSessionID: "nat-1",
		MCPFingerprint:  fpA,
		MCPServerKeys:   keysA,
	}

	// 新增 srvB 允许复用。
	keysAB := acpkit.CollectMCPServerKeys([]pluginapi.EngineMCPServer{srvA, srvB})
	fpAB := acpkit.ComputeMCPFingerprint([]pluginapi.EngineMCPServer{srvA, srvB})
	if !acpkit.CanReuseMCPServers(persisted.MCPServerKeys, persisted.MCPFingerprint, keysAB, fpAB) {
		t.Fatal("adding a new MCP server should reuse existing session")
	}

	// 移除 srvA 必须换新会话。
	keysB := acpkit.CollectMCPServerKeys([]pluginapi.EngineMCPServer{srvB})
	fpB := acpkit.ComputeMCPFingerprint([]pluginapi.EngineMCPServer{srvB})
	if acpkit.CanReuseMCPServers(persisted.MCPServerKeys, persisted.MCPFingerprint, keysB, fpB) {
		t.Fatal("removing a persisted MCP server must reset session")
	}

	// 修改 srvA 的 URL 必须换新会话。
	keysAC := acpkit.CollectMCPServerKeys([]pluginapi.EngineMCPServer{srvAChanged})
	fpAC := acpkit.ComputeMCPFingerprint([]pluginapi.EngineMCPServer{srvAChanged})
	if acpkit.CanReuseMCPServers(persisted.MCPServerKeys, persisted.MCPFingerprint, keysAC, fpAC) {
		t.Fatal("changing a persisted MCP server URL must reset session")
	}
}

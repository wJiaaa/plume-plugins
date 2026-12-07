package antigravity

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWaitForGlobalMCPReadySkipsEmptyConfigAndPollsMarker(t *testing.T) {
	gdir := t.TempDir()
	// 1. 无 mcp_config.json 或 0 字节文件必须立即返回（零阻塞）。
	start := time.Now()
	if !WaitForGlobalMCPReady(context.Background(), gdir, start, 3*time.Second) {
		t.Fatal("expected immediate ready when mcp_config.json absent")
	}
	if time.Since(start) > 100*time.Millisecond {
		t.Fatalf("expected zero wait without mcp_config.json, took %v", time.Since(start))
	}

	cfgDir := filepath.Join(gdir, "config")
	_ = os.MkdirAll(cfgDir, 0o700)
	_ = os.WriteFile(filepath.Join(cfgDir, "mcp_config.json"), nil, 0o600)
	startEmpty := time.Now()
	if !WaitForGlobalMCPReady(context.Background(), gdir, startEmpty, 3*time.Second) || time.Since(startEmpty) > 100*time.Millisecond {
		t.Fatal("expected immediate ready for 0-byte mcp_config.json")
	}

	// 2. 配置 1 个服务器，异步创建标记文件后 100ms 轮询应立即就绪。
	_ = os.WriteFile(filepath.Join(cfgDir, "mcp_config.json"), []byte(`{"mcpServers":{"demo":{"command":"echo"}}}`), 0o600)
	spawnedAt := time.Now()
	go func() {
		time.Sleep(80 * time.Millisecond)
		markerDir := filepath.Join(gdir, "antigravity-cli", "mcp")
		_ = os.MkdirAll(markerDir, 0o700)
		_ = os.WriteFile(filepath.Join(markerDir, "demo"), []byte("ready"), 0o600)
	}()
	t0 := time.Now()
	if !WaitForGlobalMCPReady(context.Background(), gdir, spawnedAt, 3*time.Second) {
		t.Fatal("expected WaitForGlobalMCPReady to succeed once marker created")
	}
	if time.Since(t0) > time.Second {
		t.Fatalf("expected fast readiness detection, took %v", time.Since(t0))
	}

	// 3. ctx 取消必须立刻打断轮询。
	_ = os.WriteFile(filepath.Join(cfgDir, "mcp_config.json"), []byte(`{"mcpServers":{"never_ready":{"command":"echo"}}}`), 0o600)
	cctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	tCancel := time.Now()
	if WaitForGlobalMCPReady(cctx, gdir, time.Now(), 5*time.Second) {
		t.Fatal("expected false on cancelled ctx")
	}
	if time.Since(tCancel) > time.Second {
		t.Fatalf("expected immediate cancellation, took %v", time.Since(tCancel))
	}
}

func TestNonWarningNoticesAndTightenedPoisonDetection(t *testing.T) {
	// 1. 无 ⚠ 前缀的精确失败通知必须被识别。
	for _, sample := range []string{
		"API key not valid. Please pass a valid API key.",
		"Agent execution error: failed to create Gemini client: bad key",
		"Agent connection was lost and could not be re-established: Failed to rebuild agent: broken",
	} {
		n := ParseErrorOrQuotaNotice(sample)
		if n == nil || !n.FatalTurnError {
			t.Fatalf("expected fatal non-warning notice for %q, got %+v", sample, n)
		}
	}

	// 2. 普通正文提及 corrupted thought signature（无 INVALID_ARGUMENT / 400）不得误判中毒。
	if IsSessionPoisoned("We fixed a corrupted thought signature bug in the parser.") {
		t.Fatal("prose mentioning corrupted thought signature without INVALID_ARGUMENT/400 must NOT poison session")
	}
	if !IsSessionPoisoned("INVALID_ARGUMENT (code 400): corrupted thought signature in history") {
		t.Fatal("INVALID_ARGUMENT + corrupted thought signature must poison session")
	}
	if !IsSessionLostError("Session not found: abc-123") {
		t.Fatal("Session not found must be detected as session lost")
	}
}

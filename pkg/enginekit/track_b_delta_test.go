// track_b_delta_test.go 覆盖 Track B 在 pkg/enginekit 中补齐的进程环境消毒、Retire 同步等待、
// SessionBindingStore 驱逐旧记录回调、Turn 2+ 动态 SystemPromptAppend 增量注入及包管理器路径解析。
package enginekit

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestBuildDirectEnvStripsSessionMarkersAndAllowsExplicit(t *testing.T) {
	inherited := []string{
		"PATH=/usr/bin",
		"CLAUDECODE=1",
		"CODEX_THREAD_ID=thr-123",
		"CODEX_SANDBOX=read-only",
		"KEEP_ME=ok",
	}
	extra := map[string]string{
		"CODEX_INTERNAL_ORIGINATOR_OVERRIDE": "Plume Codex",
	}
	envSlice, err := buildDirectEnv(inherited, nil, extra, "", "", false)
	if err != nil {
		t.Fatalf("buildDirectEnv failed: %v", err)
	}
	got := make(map[string]string, len(envSlice))
	for _, entry := range envSlice {
		k, v, ok := strings.Cut(entry, "=")
		if ok {
			got[k] = v
		}
	}
	if _, leaked := got["CLAUDECODE"]; leaked {
		t.Fatalf("inherited CLAUDECODE must be stripped: %+v", got)
	}
	if _, leaked := got["CODEX_THREAD_ID"]; leaked {
		t.Fatalf("inherited CODEX_THREAD_ID must be stripped: %+v", got)
	}
	if _, leaked := got["CODEX_SANDBOX"]; leaked {
		t.Fatalf("inherited CODEX_SANDBOX must be stripped: %+v", got)
	}
	if got["KEEP_ME"] != "ok" {
		t.Fatalf("unrelated env KEEP_ME lost: %+v", got)
	}
	if got["CODEX_INTERNAL_ORIGINATOR_OVERRIDE"] != "Plume Codex" {
		t.Fatalf("explicit spec.Env CODEX_* override must be preserved: %+v", got)
	}

	// StripDangerousCLIArgs 须同时剥离带连字符的 auto-edit。
	args := StripDangerousCLIArgs([]string{"--approval-mode", "auto-edit", "--approval-mode=auto-edit", "--safe"})
	if !slices.Equal(args, []string{"--safe"}) {
		t.Fatalf("StripDangerousCLIArgs did not strip auto-edit: %v", args)
	}
}

type slowExitProcess struct {
	*fakeDirectProcess
	terminateStarted chan struct{}
	allowExit        chan struct{}
	exited           atomic.Bool
}

func (p *slowExitProcess) Terminate(_ time.Duration) error {
	close(p.terminateStarted)
	<-p.allowExit
	p.exited.Store(true)
	return p.fakeDirectProcess.Terminate(0)
}

func TestProcessPoolGracefulWaitAndRetireBlocksAcquireUntilOldExits(t *testing.T) {
	if defaultGracefulStopWait != 500*time.Millisecond {
		t.Fatalf("defaultGracefulStopWait = %v, want 500ms", defaultGracefulStopWait)
	}

	firstProc := &slowExitProcess{
		fakeDirectProcess: newFakeDirectProcess(3001),
		terminateStarted:  make(chan struct{}),
		allowExit:         make(chan struct{}),
	}
	var spawnCount atomic.Int32
	var secondSpawnSawFirstExited atomic.Bool

	pool, err := NewProcessPool(ProcessPoolOptions{
		DisableIdleTimeout: true,
		Spawn: func(_ context.Context, _ ProcessSpec) (Process, error) {
			n := spawnCount.Add(1)
			if n == 1 {
				return firstProc, nil
			}
			secondSpawnSawFirstExited.Store(firstProc.exited.Load())
			return newFakeDirectProcess(3002), nil
		},
	})
	if err != nil {
		t.Fatalf("NewProcessPool: %v", err)
	}
	defer pool.DisposeAll()

	h1, err := pool.Acquire(context.Background(), "same-key", ProcessSpec{Binary: "cli"}, nil)
	if err != nil || h1.PID != 3001 {
		t.Fatalf("first Acquire failed: h=%+v err=%v", h1, err)
	}

	retireDone := make(chan struct{})
	go func() {
		pool.Retire("same-key", "settings_changed")
		close(retireDone)
	}()
	<-firstProc.terminateStarted

	acqDone := make(chan *ProcessHandle, 1)
	go func() {
		h2, aerr := pool.Acquire(context.Background(), "same-key", ProcessSpec{Binary: "cli"}, nil)
		if aerr == nil {
			acqDone <- h2
		}
	}()

	// 旧进程尚未退出前，新 Acquire 绝不可提前启动第二个进程。
	select {
	case h2 := <-acqDone:
		t.Fatalf("Acquire returned %+v before old retiring process exited", h2)
	case <-time.After(60 * time.Millisecond):
	}
	if spawnCount.Load() != 1 {
		t.Fatalf("second spawn started before old instance exited: count=%d", spawnCount.Load())
	}

	close(firstProc.allowExit)
	<-retireDone
	select {
	case h2 := <-acqDone:
		if h2.PID != 3002 || !secondSpawnSawFirstExited.Load() {
			t.Fatalf("second Acquire mismatch: pid=%d sawExited=%v", h2.PID, secondSpawnSawFirstExited.Load())
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for second Acquire after Retire finished")
	}
}

func TestSessionBindingStoreEvictPassesPreviousRecordBeforeCallback(t *testing.T) {
	type evictedRecord struct {
		sid      string
		nativeID string
		hadPrev  bool
		cached   bool
	}
	var mu sync.Mutex
	var evicted []evictedRecord

	var store *SessionBindingStore[sampleBinding]
	store = NewSessionBindingStore[sampleBinding]("binding", nil).WithOnEvicted(func(sid string, prev sampleBinding, hadPrev bool) {
		_, stillCached := store.Cached(sid)
		mu.Lock()
		evicted = append(evicted, evictedRecord{sid: sid, nativeID: prev.NativeID, hadPrev: hadPrev, cached: stillCached})
		mu.Unlock()
	})
	kv := newMemKV()
	_ = store.Save(context.Background(), "s1", kv, sampleBinding{NativeID: "nat-1"})
	_ = store.Save(context.Background(), "s2", kv, sampleBinding{NativeID: "nat-2"})

	store.HandleStateSync(pluginapi.StateSyncBody{
		Scope:     "sessionStore",
		SessionID: "s1",
		Data:      json.RawMessage(`{"key":"","sessionId":"s1"}`),
	})
	// 全量清空时应把剩余缓存条目逐一传给回调。
	store.Evict("")

	mu.Lock()
	defer mu.Unlock()
	if len(evicted) != 2 {
		t.Fatalf("expected 2 evicted records, got %+v", evicted)
	}
	if evicted[0].sid != "s1" || evicted[0].nativeID != "nat-1" || !evicted[0].hadPrev || evicted[0].cached {
		t.Fatalf("unexpected first eviction: %+v", evicted[0])
	}
	if evicted[1].sid != "s2" || evicted[1].nativeID != "nat-2" || !evicted[1].hadPrev || evicted[1].cached {
		t.Fatalf("unexpected second eviction: %+v", evicted[1])
	}
}

func TestAssembleTurnPromptTurn2DynamicSystemPromptDelta(t *testing.T) {
	baseSys := "Base workspace rules."
	// Turn 1: 首轮完整注入并返回 NextSystemPromptAppend 与 NextSystemPromptHash。
	t1 := AssembleTurnPrompt(PromptAssemblyInput{
		UserText:           "hello",
		SystemPromptAppend: baseSys,
		IsNewSession:       true,
	})
	if !t1.DeliveredSystemPrompt || t1.SystemPromptDelta != baseSys || t1.NextSystemPromptHash == "" {
		t.Fatalf("turn 1 unexpected: %+v", t1)
	}

	// Turn 2 无变化：不重复注入系统提示词。
	t2Same := AssembleTurnPrompt(PromptAssemblyInput{
		UserText:                   "follow up",
		SystemPromptAppend:         baseSys,
		PreviousSystemPromptAppend: t1.NextSystemPromptAppend,
		PreviousSystemPromptHash:   t1.NextSystemPromptHash,
		BriefingAlreadyDelivered:   true,
	})
	if t2Same.DeliveredSystemPrompt || t2Same.CombinedText != "follow up" {
		t.Fatalf("turn 2 unchanged must not re-inject: %+v", t2Same)
	}

	// Turn 2 动态新增 /plan 与 <workspace_reverted_notice>：只把新增段落注入当前轮前缀，不重复灌静态基线。
	dynamicBlock := "<workspace_reverted_notice>files restored</workspace_reverted_notice>\n\nPlan mode enabled: read-only."
	t2Changed := AssembleTurnPrompt(PromptAssemblyInput{
		UserText:                   "continue",
		SystemPromptAppend:         baseSys + "\n\n" + dynamicBlock,
		PreviousSystemPromptAppend: t1.NextSystemPromptAppend,
		PreviousSystemPromptHash:   t1.NextSystemPromptHash,
		BriefingAlreadyDelivered:   true,
	})
	if !t2Changed.DeliveredSystemPrompt || strings.Contains(t2Changed.PrefixText, baseSys) ||
		!strings.Contains(t2Changed.PrefixText, "<workspace_reverted_notice>") ||
		!strings.Contains(t2Changed.PrefixText, "Plan mode enabled: read-only.") {
		t.Fatalf("turn 2 dynamic delta mismatch: %+v", t2Changed)
	}

	// 跨重启仅持有 PreviousSystemPromptHash 且内容变更时，触发完整重注。
	t3Restart := AssembleTurnPrompt(PromptAssemblyInput{
		UserText:                 "after restart",
		SystemPromptAppend:       baseSys + "\n\nPanelContext: active tab",
		PreviousSystemPromptHash: t1.NextSystemPromptHash,
		BriefingAlreadyDelivered: true,
	})
	if !t3Restart.DeliveredSystemPrompt || !strings.Contains(t3Restart.PrefixText, "PanelContext: active tab") {
		t.Fatalf("hash-only change detection failed: %+v", t3Restart)
	}

	// 首轮 SystemPromptAppend 为空、Turn 2 首次出现动态段且启用 TrackSystemPromptChanges 时正常注入。
	t2FromEmpty := AssembleTurnPrompt(PromptAssemblyInput{
		UserText:                 "plan now",
		SystemPromptAppend:       "Plan mode rules",
		TrackSystemPromptChanges: true,
		BriefingAlreadyDelivered: true,
	})
	if !t2FromEmpty.DeliveredSystemPrompt || !strings.Contains(t2FromEmpty.PrefixText, "Plan mode rules") {
		t.Fatalf("TrackSystemPromptChanges from empty failed: %+v", t2FromEmpty)
	}

	// 斜杠命令跳过包装且保留旧 Hash，待下轮常规消息再注入。
	tSlash := AssembleTurnPrompt(PromptAssemblyInput{
		UserText:                   "/status",
		SystemPromptAppend:         "new dynamic prompt",
		PreviousSystemPromptAppend: t1.NextSystemPromptAppend,
		PreviousSystemPromptHash:   t1.NextSystemPromptHash,
	})
	if !tSlash.SkippedForSlashCommand || tSlash.NextSystemPromptAppend != t1.NextSystemPromptAppend || tSlash.NextSystemPromptHash != t1.NextSystemPromptHash {
		t.Fatalf("slash command must keep previous prompt/hash: %+v", tSlash)
	}
}

func TestAssembleTurnPromptClearAndReenterDynamicSystemPrompt(t *testing.T) {
	// 1. 回退路径：Turn 1(PLAN) -> Turn 2("") 清空 Next* -> Turn 3(PLAN) 重新注入。
	t1 := AssembleTurnPrompt(PromptAssemblyInput{
		UserText:                 "enter plan",
		SystemPromptAppend:       "PLAN",
		IsNewSession:             true,
		TrackSystemPromptChanges: true,
	})
	if !t1.DeliveredSystemPrompt || t1.NextSystemPromptAppend != "PLAN" || t1.NextSystemPromptHash == "" {
		t.Fatalf("turn 1 unexpected: %+v", t1)
	}

	// 斜杠命令在 sysPrompt 为空时也必须保留上一轮状态，不提前清空。
	tSlashEmpty := AssembleTurnPrompt(PromptAssemblyInput{
		UserText:                   "/status",
		SystemPromptAppend:         "",
		PreviousSystemPromptAppend: t1.NextSystemPromptAppend,
		PreviousSystemPromptHash:   t1.NextSystemPromptHash,
		TrackSystemPromptChanges:   true,
	})
	if tSlashEmpty.NextSystemPromptAppend != "PLAN" || tSlashEmpty.NextSystemPromptHash != t1.NextSystemPromptHash {
		t.Fatalf("slash command with empty sysPrompt must preserve previous state: %+v", tSlashEmpty)
	}

	// Turn 2 非斜杠命令退出 Plan，下发空 SystemPromptAppend：必须清空 NextSystemPromptAppend 与 NextSystemPromptHash。
	t2 := AssembleTurnPrompt(PromptAssemblyInput{
		UserText:                   "exit plan and code",
		SystemPromptAppend:         "",
		PreviousSystemPromptAppend: t1.NextSystemPromptAppend,
		PreviousSystemPromptHash:   t1.NextSystemPromptHash,
		BriefingAlreadyDelivered:   true,
		TrackSystemPromptChanges:   true,
	})
	if t2.DeliveredSystemPrompt || t2.NextSystemPromptAppend != "" || t2.NextSystemPromptHash != "" {
		t.Fatalf("turn 2 empty prompt must clear NextSystemPromptAppend/Hash: %+v", t2)
	}

	// Turn 3 再次进入 Plan：必须重新注入 PLAN，不可因残留旧值被 Diff 吞掉。
	t3 := AssembleTurnPrompt(PromptAssemblyInput{
		UserText:                   "re-enter plan",
		SystemPromptAppend:         "PLAN",
		PreviousSystemPromptAppend: t2.NextSystemPromptAppend,
		PreviousSystemPromptHash:   t2.NextSystemPromptHash,
		BriefingAlreadyDelivered:   true,
		TrackSystemPromptChanges:   true,
	})
	if !t3.DeliveredSystemPrompt || t3.SystemPromptDelta != "PLAN" ||
		!strings.Contains(t3.PrefixText, "<plume_system_instructions>\nPLAN\n</plume_system_instructions>") ||
		t3.NextSystemPromptAppend != "PLAN" || t3.NextSystemPromptHash != ShortHash("PLAN") {
		t.Fatalf("turn 3 re-enter PLAN must re-inject: %+v", t3)
	}

	// 2. 原生通道同样在非斜杠命令收到空 SystemPromptAppend 时清空状态。
	n1 := AssembleTurnPrompt(PromptAssemblyInput{
		UserText:                      "native plan",
		SystemPromptAppend:            "PLAN",
		IsNewSession:                  true,
		SystemPromptSupportedNatively: true,
	})
	n2 := AssembleTurnPrompt(PromptAssemblyInput{
		UserText:                      "native normal",
		SystemPromptAppend:            "",
		PreviousSystemPromptAppend:    n1.NextSystemPromptAppend,
		PreviousSystemPromptHash:      n1.NextSystemPromptHash,
		SystemPromptSupportedNatively: true,
	})
	if n2.NativeSystemPrompt != "" || n2.NextSystemPromptAppend != "" || n2.NextSystemPromptHash != "" {
		t.Fatalf("native empty turn must clear NextSystemPromptAppend/Hash: %+v", n2)
	}
}

func TestResolveBinaryAppDataRootAndPackageManagerFallbacks(t *testing.T) {
	// 1. Windows SearchHintRootAppData 与默认兜底目录（%APPDATA%\npm、%LOCALAPPDATA%\pnpm、~/.bun/bin、~/.volta/bin）。
	winEnv := map[string]string{
		"USERPROFILE":  `C:\Users\tester`,
		"APPDATA":      `C:\Users\tester\AppData\Roaming`,
		"LOCALAPPDATA": `C:\Users\tester\AppData\Local`,
	}
	winHints := []BinarySearchHint{{Root: SearchHintRootAppData, OS: "windows", Subpath: "custom-cli"}}
	winDirs, err := collectResolveDirs("windows", false, winEnv, winHints)
	if err != nil {
		t.Fatalf("collectResolveDirs(windows): %v", err)
	}
	for _, want := range []string{
		`C:\Users\tester\AppData\Roaming\custom-cli`,
		`C:\Users\tester\AppData\Roaming\npm`,
		`C:\Users\tester\AppData\Local\pnpm`,
		`C:\Users\tester\.bun\bin`,
		`C:\Users\tester\.volta\bin`,
	} {
		if !slices.Contains(winDirs, want) {
			t.Fatalf("windows resolve dirs missing %q; got %v", want, winDirs)
		}
	}

	// 2. POSIX 默认兜底目录应包含 ~/.bun/bin 与 ~/.volta/bin。
	posixHome := "/tmp/plume-home-test"
	posixDirs, err := collectResolveDirs("darwin", false, map[string]string{"HOME": posixHome}, nil)
	if err != nil {
		t.Fatalf("collectResolveDirs(darwin): %v", err)
	}
	for _, want := range []string{
		filepath.Join(posixHome, ".bun", "bin"),
		filepath.Join(posixHome, ".volta", "bin"),
		filepath.Join(posixHome, ".local", "bin"),
	} {
		if !slices.Contains(posixDirs, want) {
			t.Fatalf("darwin resolve dirs missing %q; got %v", want, posixDirs)
		}
	}
}

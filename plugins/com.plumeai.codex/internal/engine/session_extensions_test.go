// session_extensions_test.go 验证 Codex 引擎的扩展宿主能力：
// SystemPromptAppend、Briefing、MCPServers 透传与降级、ResetSession、compact、title、skills/list 与 media.rw 读图。
package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/policy"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type stubMediaReader struct {
	data     []byte
	mime     string
	tooLarge bool
	err      error
	gotURI   string
}

func (s *stubMediaReader) ReadMedia(_ context.Context, uri string) ([]byte, string, bool, error) {
	s.gotURI = uri
	return s.data, s.mime, s.tooLarge, s.err
}

type stubMediaTurnRun struct {
	*fakeTurnRun
	reader MediaReader
}

func (r *stubMediaTurnRun) ReadMedia(ctx context.Context, uri string) ([]byte, string, bool, error) {
	if r.reader == nil {
		return nil, "", false, nil
	}
	return r.reader.ReadMedia(ctx, uri)
}

func TestCodexHostContextMCPBriefingResetAndMediaRW(t *testing.T) {
	sh := newStubSessionHost()
	var (
		mu            sync.Mutex
		threadStarts  []map[string]any
		turnStarts    []map[string]any
		rejectCfgOnce = true
		nextThreadSeq = 0
		nextTurnSeq   = 0
	)
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodThreadStart:
			mu.Lock()
			cp, _ := json.Marshal(params)
			var cloned map[string]any
			_ = json.Unmarshal(cp, &cloned)
			threadStarts = append(threadStarts, cloned)
			if rejectCfgOnce && params["config"] != nil {
				rejectCfgOnce = false
				mu.Unlock()
				return nil, &protocol.RPCError{Code: -32602, Message: "invalid params: config"}
			}
			nextThreadSeq++
			tid := "thr-" + string(rune('0'+nextThreadSeq))
			mu.Unlock()
			return json.RawMessage(`{"thread":{"id":"` + tid + `","model":"gpt-5-codex"}}`), nil
		case protocol.MethodTurnStart:
			mu.Lock()
			cp, _ := json.Marshal(params)
			var cloned map[string]any
			_ = json.Unmarshal(cp, &cloned)
			turnStarts = append(turnStarts, cloned)
			nextTurnSeq++
			ctid := fmt.Sprintf("ct-%d", nextTurnSeq)
			tid, _ := params["threadId"].(string)
			mu.Unlock()
			go func() {
				sh.emitNotif(tid, "turn/started", map[string]any{"threadId": tid, "turn": map[string]any{"id": ctid}})
				sh.emitNotif(tid, "item/agentMessage/delta", map[string]any{"threadId": tid, "turnId": ctid, "itemId": "m1", "delta": "ok"})
				sh.emitNotif(tid, "turn/completed", map[string]any{"threadId": tid, "turn": map[string]any{"id": ctid, "status": "completed"}})
			}()
			return json.RawMessage(`{"turn":{"id":"` + ctid + `"}}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	disc := NewDiscoveryService(DiscoveryOptions{
		ProcessStdio: &stubDiscoveryStdio{found: true, path: "/usr/bin/codex", fp: "fp-1", ver: "0.174.0"},
		Host:         sh,
	})
	coord := NewSessionCoordinator(SessionOptions{Host: sh, Discovery: disc})
	sessStore := newMemKV()
	reader := &stubMediaReader{data: []byte{0x89, 0x50, 0x4e, 0x47}, mime: "image/png"}

	// 1. 首轮：验证 SystemPromptAppend + MCPServers（及 -32602 降级重试）+ Briefing + media.rw。
	run1 := &stubMediaTurnRun{
		fakeTurnRun: &fakeTurnRun{
			req: pluginapi.EngineTurnRequest{
				TurnID:             "t-1",
				SessionID:          "s-ext",
				EngineID:           "codex",
				ModelID:            "gpt-5-codex",
				Text:               "inspect screenshot",
				CWD:                "/repo",
				PermissionMode:     "auto",
				SystemPromptAppend: "Always respond concisely.",
				Briefing:           "[User] earlier context",
				MCPServers: []pluginapi.EngineMCPServer{
					{Name: "plume", URL: "http://127.0.0.1:4321/mcp/s-ext", Headers: map[string]string{"Authorization": "Bearer tok-1"}},
				},
				Attachments: []pluginapi.MediaRef{
					{URI: "plume-media://_session/a.png", MediaURI: "media://_session/a.png", MimeType: "image/png", Alt: "a.png"},
				},
			},
			store: sessStore,
		},
		reader: reader,
	}
	res1 := coord.RunTurn(context.Background(), run1)
	if res1.StopReason != "done" || res1.Text != "ok" {
		t.Fatalf("unexpected res1: %+v", res1)
	}
	if reader.gotURI != "media://_session/a.png" {
		t.Fatalf("expected media.rw called with media://_session/a.png, got %q", reader.gotURI)
	}
	mu.Lock()
	if len(threadStarts) != 2 {
		t.Fatalf("expected 2 thread/start attempts (with config fallback), got %d", len(threadStarts))
	}
	if threadStarts[0]["developerInstructions"] != "Always respond concisely." {
		t.Fatalf("missing developerInstructions: %+v", threadStarts[0])
	}
	cfgMap, _ := threadStarts[0]["config"].(map[string]any)
	if _, hasNested := cfgMap["mcp_servers"]; hasNested {
		t.Fatalf("must use dotted key mcp_servers.<name> instead of nested mcp_servers map: %+v", cfgMap)
	}
	plumeSrv, _ := cfgMap["mcp_servers.plume"].(map[string]any)
	if plumeSrv["url"] != "http://127.0.0.1:4321/mcp/s-ext" {
		t.Fatalf("expected dotted mcp_servers.plume url, got %+v", threadStarts[0]["config"])
	}
	if threadStarts[1]["config"] != nil {
		t.Fatalf("expected fallback retry without config, got %+v", threadStarts[1])
	}
	inputs1, _ := turnStarts[0]["input"].([]any)
	if len(inputs1) != 2 {
		t.Fatalf("expected text + image inputs, got %+v", inputs1)
	}
	firstText, _ := inputs1[0].(map[string]any)["text"].(string)
	if !strings.Contains(firstText, "<plume_context_briefing>") || !strings.Contains(firstText, "earlier context") {
		t.Fatalf("expected briefing prepended on new thread, got %q", firstText)
	}
	imgURL, _ := inputs1[1].(map[string]any)["url"].(string)
	if !strings.HasPrefix(imgURL, "data:image/png;base64,") {
		t.Fatalf("expected data URL image from media.rw, got %q", imgURL)
	}
	collab, _ := turnStarts[0]["collaborationMode"].(map[string]any)
	settingsMap, _ := collab["settings"].(map[string]any)
	if settingsMap["developer_instructions"] != nil {
		t.Fatalf("expected collaborationMode.settings.developer_instructions nil to preserve built-in prompt, got %+v", collab)
	}
	addCtx, _ := turnStarts[0]["additionalContext"].(map[string]any)
	firstCtx, _ := addCtx["plume_instructions_01"].(map[string]any)
	if len(addCtx) != 1 || firstCtx["kind"] != "application" || firstCtx["value"] != "Always respond concisely." {
		t.Fatalf("expected SystemPromptAppend passed via additionalContext map, got %+v", turnStarts[0]["additionalContext"])
	}
	mu.Unlock()

	// 2. 次轮热复用：不重复注入 Briefing。
	run2 := &fakeTurnRun{
		req: pluginapi.EngineTurnRequest{
			TurnID:             "t-2",
			SessionID:          "s-ext",
			EngineID:           "codex",
			ModelID:            "gpt-5-codex",
			Text:               "follow up",
			CWD:                "/repo",
			PermissionMode:     "auto",
			SystemPromptAppend: "Always respond concisely.",
			Briefing:           "[User] earlier context",
			MCPServers: []pluginapi.EngineMCPServer{
				{Name: "plume", URL: "http://127.0.0.1:4321/mcp/s-ext", Headers: map[string]string{"Authorization": "Bearer tok-1"}},
			},
		},
		store: sessStore,
	}
	res2 := coord.RunTurn(context.Background(), run2)
	if res2.StopReason != "done" {
		t.Fatalf("unexpected res2: %+v", res2)
	}
	mu.Lock()
	inputs2, _ := turnStarts[1]["input"].([]any)
	secondText, _ := inputs2[0].(map[string]any)["text"].(string)
	if strings.Contains(secondText, "<plume_context_briefing>") {
		t.Fatalf("briefing should not be re-injected on reused thread: %q", secondText)
	}
	mu.Unlock()

	// 3. ResetSession=true：忽略旧 threadId 强制新建线程。
	run3 := &fakeTurnRun{
		req: pluginapi.EngineTurnRequest{
			TurnID:       "t-3",
			SessionID:    "s-ext",
			EngineID:     "codex",
			ModelID:      "gpt-5-codex",
			Text:         "fresh start",
			CWD:          "/repo",
			ResetSession: true,
		},
		store: sessStore,
	}
	res3 := coord.RunTurn(context.Background(), run3)
	if res3.StopReason != "done" {
		t.Fatalf("unexpected res3: %+v", res3)
	}
	mu.Lock()
	if turnStarts[2]["threadId"] == turnStarts[0]["threadId"] {
		t.Fatalf("ResetSession=true should allocate new threadId, both got %v", turnStarts[2]["threadId"])
	}
	mu.Unlock()
}

func TestCodexCompactTitleActionsAndSkillsList(t *testing.T) {
	sh := newStubSessionHost()
	var (
		mu             sync.Mutex
		compactCalled  bool
		ephemeralStart bool
		unsubscribed   string
	)
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodThreadCompactStart:
			mu.Lock()
			compactCalled = true
			mu.Unlock()
			tid, _ := params["threadId"].(string)
			go func() {
				sh.emitNotif(tid, "thread/tokenUsage/updated", map[string]any{
					"threadId":   tid,
					"tokenUsage": map[string]any{"modelContextWindow": 200000, "last": map[string]any{"totalTokens": 8192}},
				})
				sh.emitNotif(tid, "thread/compacted", map[string]any{"threadId": tid, "turnId": "cmp-1"})
			}()
			return json.RawMessage(`{}`), nil
		case protocol.MethodThreadStart:
			mu.Lock()
			ephemeralStart, _ = params["ephemeral"].(bool)
			mu.Unlock()
			return json.RawMessage(`{"thread":{"id":"thr-title"}}`), nil
		case protocol.MethodTurnStart:
			tid, _ := params["threadId"].(string)
			go func() {
				sh.emitNotif(tid, "item/agentMessage/delta", map[string]any{"threadId": tid, "turnId": "tt-1", "itemId": "m1", "delta": "标题：「修复插件竞态」"})
				sh.emitNotif(tid, "turn/completed", map[string]any{"threadId": tid, "turn": map[string]any{"id": "tt-1", "status": "completed"}})
			}()
			return json.RawMessage(`{"turn":{"id":"tt-1"}}`), nil
		case protocol.MethodThreadUnsubscribe:
			mu.Lock()
			unsubscribed, _ = params["threadId"].(string)
			mu.Unlock()
			return json.RawMessage(`{}`), nil
		case protocol.MethodSkillsList:
			return json.RawMessage(`{"data":[{"cwd":"/repo","skills":[{"name":"/review-code","description":"Review diffs","enabled":true},{"name":"off","description":"Off","enabled":false}]}]}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	disc := NewDiscoveryService(DiscoveryOptions{
		ProcessStdio: &stubDiscoveryStdio{found: true, path: "/usr/bin/codex", fp: "fp-1", ver: "0.174.0"},
		Host:         sh,
	})
	coord := NewSessionCoordinator(SessionOptions{Host: sh, Discovery: disc})

	// 1. skills/list 转斜杠命令。
	cmds := disc.ListCommands(context.Background())
	if len(cmds) != 1 || cmds[0].Name != "review-code" || cmds[0].Description != "Review diffs" {
		t.Fatalf("unexpected ListCommands result: %+v", cmds)
	}

	// 2. action="compact" 原生压缩。
	sessStore := newMemKV()
	_ = sessStore.Set(context.Background(), SessionThreadStateKey, StoredThreadState{ThreadID: "thr-main", CWD: "/repo"})
	sh.MarkThreadLoaded("thr-main")
	compactRun := &fakeTurnRun{
		req: pluginapi.EngineTurnRequest{
			TurnID: "t-cmp", SessionID: "s-1", EngineID: "codex", Action: "compact", Text: "/compact", CWD: "/repo",
		},
		store: sessStore,
	}
	cmpRes := coord.RunTurn(context.Background(), compactRun)
	if cmpRes.StopReason != "done" || !compactCalled {
		t.Fatalf("expected compact success, res=%+v compactCalled=%v", cmpRes, compactCalled)
	}
	sawCompactEv := false
	for _, ev := range compactRun.evs {
		if ev.Kind == "compaction" && ev.UsedTokens == 8192 && ev.WindowTokens == 200000 {
			sawCompactEv = true
		}
	}
	if !sawCompactEv {
		t.Fatalf("expected compaction event with token estimate, got %+v", compactRun.evs)
	}

	// 3. action="title" 隔离 ephemeral 线程生成标题并清洗。
	titleRun := &fakeTurnRun{
		req: pluginapi.EngineTurnRequest{
			TurnID: "t-title", SessionID: "s-1", EngineID: "codex", Action: "title", Text: "请帮我修复插件事件竞态", CWD: "/repo", ReadOnly: true,
		},
		store: sessStore,
	}
	titleRes := coord.RunTurn(context.Background(), titleRun)
	if titleRes.StopReason != "done" || titleRes.Text != "修复插件竞态" {
		t.Fatalf("unexpected title result: %+v", titleRes)
	}
	if !ephemeralStart || unsubscribed != "thr-title" {
		t.Fatalf("expected ephemeral thread + unsubscribe, got ephemeral=%v unsub=%q", ephemeralStart, unsubscribed)
	}
	sawTitleEv := false
	for _, ev := range titleRun.evs {
		if ev.Kind == "session_title" && ev.Text == "修复插件竞态" {
			sawTitleEv = true
		}
	}
	if !sawTitleEv {
		t.Fatalf("expected session_title event, got %+v", titleRun.evs)
	}
}

func TestPoisonedEncryptedThreadAutoRecoversOnNextTurn(t *testing.T) {
	sh := newStubSessionHost()
	var (
		mu          sync.Mutex
		startCount  int
		resumeCount int
	)
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		mu.Lock()
		defer mu.Unlock()
		switch method {
		case protocol.MethodThreadStart:
			startCount++
			tid := fmt.Sprintf("thr-%d", startCount)
			return json.RawMessage(fmt.Sprintf(`{"thread":{"id":%q,"model":"gpt-5.4"}}`, tid)), nil
		case protocol.MethodThreadResume:
			resumeCount++
			tid, _ := params["threadId"].(string)
			return json.RawMessage(fmt.Sprintf(`{"thread":{"id":%q,"model":"gpt-5.4"}}`, tid)), nil
		case protocol.MethodTurnStart:
			tid, _ := params["threadId"].(string)
			turnID := fmt.Sprintf("turn-%s", tid)
			if tid == "thr-1" {
				go func() {
					sh.emitNotif(tid, "turn/completed", map[string]any{
						"threadId": tid,
						"turn": map[string]any{
							"id":     turnID,
							"status": "failed",
							"error": map[string]any{
								"message": `{"error":{"code":"invalid_encrypted_content","message":"cannot verify history"}}`,
							},
						},
					})
				}()
			} else {
				go func() {
					sh.emitNotif(tid, "item/agentMessage/delta", map[string]any{"threadId": tid, "turnId": turnID, "itemId": "m1", "delta": "recovered on fresh thread"})
					sh.emitNotif(tid, "turn/completed", map[string]any{"threadId": tid, "turn": map[string]any{"id": turnID, "status": "completed"}})
				}()
			}
			return json.RawMessage(fmt.Sprintf(`{"turn":{"id":%q}}`, turnID)), nil
		}
		return json.RawMessage(`{}`), nil
	}

	disc := NewDiscoveryService(DiscoveryOptions{
		ProcessStdio: &stubDiscoveryStdio{found: true, path: "/usr/bin/codex", fp: "fp-1", ver: "0.174.0"},
		Host:         sh,
	})
	coord := NewSessionCoordinator(SessionOptions{Host: sh, Discovery: disc})
	sessStore := newMemKV()

	// 第 1 轮在 thr-1 上触发 invalid_encrypted_content，须标记持久化线程中毒。
	res1 := coord.RunTurn(context.Background(), &fakeTurnRun{
		req:   pluginapi.EngineTurnRequest{TurnID: "t1", SessionID: "s-poison", EngineID: "codex", Text: "first", CWD: "/repo"},
		store: sessStore,
	})
	if res1.StopReason != "error" || !strings.Contains(res1.ErrorMessage, "invalid_encrypted_content") {
		t.Fatalf("expected invalid_encrypted_content error on turn 1, got %+v", res1)
	}
	rawStored, found, _ := sessStore.Get(context.Background(), SessionThreadStateKey)
	var stored StoredThreadState
	if !found || json.Unmarshal(rawStored, &stored) != nil || !stored.Poisoned {
		t.Fatalf("expected stored thread marked poisoned=true, got found=%v raw=%s", found, string(rawStored))
	}

	// 第 2 轮须自动跳过损坏的 thr-1（不调 thread/resume），直接新建 thr-2 并成功返回。
	res2 := coord.RunTurn(context.Background(), &fakeTurnRun{
		req:   pluginapi.EngineTurnRequest{TurnID: "t2", SessionID: "s-poison", EngineID: "codex", Text: "second", CWD: "/repo"},
		store: sessStore,
	})
	if res2.StopReason != "done" || res2.Text != "recovered on fresh thread" {
		t.Fatalf("expected clean recovery on turn 2, got %+v", res2)
	}
	if startCount != 2 || resumeCount != 0 {
		t.Fatalf("expected 2 thread/start and 0 thread/resume after poison, got start=%d resume=%d", startCount, resumeCount)
	}
}

// 编译期守卫：确保 policy/pluginsdk 接口满足预期。
var (
	_ policy.TurnActor = (*fakeTurnRun)(nil)
	_                  = time.Second
	_                  = pluginsdk.ProcessResolveRequest{}
)

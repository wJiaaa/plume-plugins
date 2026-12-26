// session_resume_cache_test.go 验证 EstablishSession 仅在 session/new 写入冻结系统前缀，session/resume 与 session/load 不重复覆写 SystemPrompt 或 Meta。
package acpkit

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"sync"
	"testing"
	"time"
)

func TestEstablishSessionOmitsSystemPromptAndMetaOnResume(t *testing.T) {
	proc := newPipeTestProcess()
	defer proc.Kill()

	rpcClient, err := NewRPCClient(RPCClientOptions{Process: proc})
	if err != nil {
		t.Fatalf("NewRPCClient: %v", err)
	}
	defer rpcClient.Dispose("done", nil)

	conn, err := NewConnection(ConnectionOptions{
		RPC:     rpcClient,
		Dialect: BaseDialect{ProviderName: "acp"},
	})
	if err != nil {
		t.Fatalf("NewConnection: %v", err)
	}

	var (
		mu          sync.Mutex
		newParams   map[string]any
		resumeParam map[string]any
	)
	go func() {
		sc := bufio.NewScanner(proc.stdinR)
		for sc.Scan() {
			var frame map[string]any
			if json.Unmarshal(sc.Bytes(), &frame) != nil {
				continue
			}
			method, _ := frame["method"].(string)
			id := int64(frame["id"].(float64))
			params, _ := frame["params"].(map[string]any)
			switch method {
			case "initialize":
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(id)+`,"result":{"protocolVersion":2,"info":{"name":"fake","version":"1.0"},"capabilities":{"session":{"resume":true,"systemPrompt":true}}}}`+"\n")
			case "session/new":
				mu.Lock()
				newParams = params
				mu.Unlock()
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(id)+`,"result":{"sessionId":"nat-1"}}`+"\n")
			case "session/resume":
				mu.Lock()
				resumeParam = params
				mu.Unlock()
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(id)+`,"result":{"sessionId":"nat-1"}}`+"\n")
			}
		}
	}()

	ctx := context.Background()
	if _, err := conn.Initialize(ctx, 5*time.Second); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	sysParam := &SystemPromptParam{
		Mode:    "append",
		Content: []ContentBlock{{Type: ContentTypeText, Text: "FROZEN_PREFIX"}},
	}
	meta := map[string]any{"antigravity": map[string]any{"systemPrompt": map[string]any{"append": "FROZEN_PREFIX"}}}

	// 1. 新建会话：必须携带 SystemPrompt 与 Meta。
	created, err := EstablishSession(ctx, conn, EstablishSessionInput{
		EngineID:                "eng-acp",
		LaunchConfigFingerprint: "fp-1",
		CWD:                     "/repo",
		SystemPrompt:            sysParam,
		Meta:                    meta,
		Timeout:                 5 * time.Second,
	})
	if err != nil || created.Action != "created" {
		t.Fatalf("expected created session, got action=%q err=%v", created.Action, err)
	}

	// 2. 恢复会话：不得再传 SystemPrompt 或 Meta，避免覆写前缀击穿 Prompt Cache。
	resumed, err := EstablishSession(ctx, conn, EstablishSessionInput{
		EngineID:                "eng-acp",
		LaunchConfigFingerprint: "fp-1",
		CWD:                     "/repo",
		SystemPrompt:            sysParam,
		Meta:                    meta,
		PrevState: &PersistedSessionState{
			EngineID:                "eng-acp",
			LaunchConfigFingerprint: "fp-1",
			NativeSessionID:         "nat-1",
			CanonicalCWD:            "/repo",
		},
		Timeout: 5 * time.Second,
	})
	if err != nil || resumed.Action != "resumed" {
		t.Fatalf("expected resumed session, got action=%q err=%v", resumed.Action, err)
	}

	mu.Lock()
	defer mu.Unlock()
	if newParams["systemPrompt"] == nil || newParams["_meta"] == nil {
		t.Fatalf("session/new must carry systemPrompt and _meta: %+v", newParams)
	}
	if _, hasSP := resumeParam["systemPrompt"]; hasSP {
		t.Fatalf("session/resume must NOT resend systemPrompt: %+v", resumeParam)
	}
	if _, hasMeta := resumeParam["_meta"]; hasMeta {
		t.Fatalf("session/resume must NOT resend _meta: %+v", resumeParam)
	}
}

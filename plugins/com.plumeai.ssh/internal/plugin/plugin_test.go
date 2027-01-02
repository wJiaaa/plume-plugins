// plugin_test.go 使用 plugintest 端到端验证 com.plumeai.ssh 归属会话隔离、human.request 可编辑审批卡、
// secrets.seal 持久化、terminal.stream 12ms 输出合帧与 manifest/uiAssets 完整性。
package sshplugin

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"golang.org/x/crypto/ssh"
)

func startLoopbackSSH(t *testing.T, user, password string) (addr string, port int, fp string, cleanup func()) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if c.User() == user && string(pass) == password {
				return nil, nil
			}
			return nil, fmt.Errorf("bad credentials")
		},
	}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			raw, err := ln.Accept()
			if err != nil {
				return
			}
			go serveSSHConn(raw, cfg)
		}
	}()
	tcpAddr := ln.Addr().(*net.TCPAddr)
	return "127.0.0.1", tcpAddr.Port, ssh.FingerprintSHA256(signer.PublicKey()), func() { _ = ln.Close() }
}

func serveSSHConn(raw net.Conn, cfg *ssh.ServerConfig) {
	conn, chans, reqs, err := ssh.NewServerConn(raw, cfg)
	if err != nil {
		_ = raw.Close()
		return
	}
	defer func() { _ = conn.Close() }()
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			_ = nc.Reject(ssh.UnknownChannelType, "unsupported")
			continue
		}
		ch, sreqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer func() { _ = ch.Close() }()
			for req := range sreqs {
				switch req.Type {
				case "pty-req", "window-change", "env":
					if req.WantReply {
						_ = req.Reply(true, nil)
					}
				case "shell":
					if req.WantReply {
						_ = req.Reply(true, nil)
					}
					_, _ = ch.Write([]byte("hello-pty-output"))
				case "exec":
					var p struct{ Cmd string }
					_ = ssh.Unmarshal(req.Payload, &p)
					if req.WantReply {
						_ = req.Reply(true, nil)
					}
					_, _ = ch.Write([]byte("ran:" + p.Cmd))
					_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
					return
				default:
					if req.WantReply {
						_ = req.Reply(false, nil)
					}
				}
			}
		}()
	}
}

func TestPluginIsolationEditableApprovalAndTerminalStream(t *testing.T) {
	addr, port, fp, stopSSH := startLoopbackSSH(t, "ops", "secretpw")
	defer stopSSH()

	var mu sync.Mutex
	kv := map[string]json.RawMessage{}
	var termOutput []byte
	termOpened := make(chan string, 2)
	termGotData := make(chan struct{}, 4)
	var notifs []string
	var lastHumanMeta map[string]any

	svc, err := New(Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)

	h := plugintest.New(t, svc.Server(),
		plugintest.WithCapabilities(
			pluginapi.CapTerminalStream,
			pluginapi.CapHumanRequest,
			pluginapi.CapSecretsSeal,
			pluginapi.CapSecretsUnseal,
			pluginapi.CapStoreRead,
			pluginapi.CapStoreWrite,
			pluginapi.CapUIPublish,
			pluginapi.CapUIHostAction,
			pluginapi.CapUINotifications,
			pluginapi.CapSessionsRead,
		),
		plugintest.WithCapabilityHandler(pluginapi.CapSecretsSeal, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			var in struct{ Plaintext string }
			_ = json.Unmarshal(req.Payload, &in)
			b, _ := json.Marshal(map[string]string{"sealed": "S:" + base64.StdEncoding.EncodeToString([]byte(in.Plaintext))})
			return pluginapi.CapabilityResult{Data: b}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapSecretsUnseal, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			var in struct{ Sealed string }
			_ = json.Unmarshal(req.Payload, &in)
			raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(in.Sealed, "S:"))
			b, _ := json.Marshal(map[string]string{"plaintext": string(raw)})
			return pluginapi.CapabilityResult{Data: b}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapStoreRead, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			var in struct{ Key string }
			_ = json.Unmarshal(req.Payload, &in)
			mu.Lock()
			val, ok := kv[in.Key]
			mu.Unlock()
			b, _ := json.Marshal(map[string]any{"found": ok, "value": val})
			return pluginapi.CapabilityResult{Data: b}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapStoreWrite, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			var in struct {
				Key   string          `json:"key"`
				Value json.RawMessage `json:"value"`
			}
			_ = json.Unmarshal(req.Payload, &in)
			mu.Lock()
			kv[in.Key] = in.Value
			mu.Unlock()
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsRead, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			owner := ""
			if req.SessionID == "owned-sess" {
				owner = PluginID
			}
			b, _ := json.Marshal(map[string]any{"owner": owner})
			return pluginapi.CapabilityResult{Data: b}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapUINotifications, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			mu.Lock()
			notifs = append(notifs, req.Action)
			mu.Unlock()
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapTerminalStream, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			switch req.Action {
			case "open":
				var in pluginapi.TerminalStreamOpenRequest
				_ = json.Unmarshal(req.Payload, &in)
				termOpened <- in.StreamID
			case "write_output":
				var in pluginapi.TerminalStreamWriteRequest
				_ = json.Unmarshal(req.Payload, &in)
				raw, _ := base64.StdEncoding.DecodeString(in.DataBase64)
				mu.Lock()
				termOutput = append(termOutput, raw...)
				mu.Unlock()
				select {
				case termGotData <- struct{}{}:
				default:
				}
			}
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapHumanRequest, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			if req.Action != "ask" {
				t.Errorf("expected CapHumanRequest action=ask, got %q", req.Action)
			}
			decoded, err := pluginapi.DecodeAskHumanRequest(req.Payload)
			if err != nil {
				t.Errorf("ssh_run human.request payload failed strict decode: %v", err)
			}
			var m map[string]any
			if len(decoded.Meta) > 0 {
				_ = json.Unmarshal(decoded.Meta, &m)
			}
			mu.Lock()
			lastHumanMeta = m
			mu.Unlock()
			// 模拟用户在 ApprovalCard 编辑最终执行命令。
			b, _ := json.Marshal(pluginapi.AskHumanResult{
				Outcome: pluginapi.AskHumanOutcomeAnswered,
				Answers: []pluginapi.AskHumanAnswer{{QuestionID: "q1", CustomText: "uname -a"}},
			})
			return pluginapi.CapabilityResult{Data: b}, nil
		}),
	)

	// 1. 普通会话必须拒绝 ssh_sessions 与 model.context 注入（fail-closed）。
	badRes, err := h.CallToolContext(context.Background(), pluginapi.ToolCall{CallID: "c1", SessionID: "plain-sess", Tool: ToolNameSessions, Input: json.RawMessage(`{}`)})
	if err != nil || !badRes.Result.IsError {
		t.Fatalf("expected ssh_sessions rejected on non-owned session, got res=%+v err=%v", badRes, err)
	}
	patchResp, err := h.Intercept(pluginapi.HookInterceptRequest{
		Hook: pluginapi.InterceptModelContext, Phase: pluginapi.PhaseBefore, SessionID: "plain-sess",
	})
	if err != nil || len(patchResp.Patch) > 0 {
		t.Fatalf("model.context must stay empty on non-owned session, got patch=%s err=%v", patchResp.Patch, err)
	}

	// 2. 通过 UI RPC 保存主机并信任 TOFU 指纹，再经 ssh_connect 建连并验证 terminal.stream 输出合帧。
	saveResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "ssh", Method: "ssh.host.save",
		Args: json.RawMessage(fmt.Sprintf(`{"name":"lab","address":%q,"port":%d,"user":"ops","authType":"password","password":"secretpw"}`, addr, port)),
	})
	if err != nil {
		t.Fatalf("ssh.host.save: %v", err)
	}
	var saved struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(saveResp.Result, &saved)
	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "ssh", Method: "ssh.tofu.trust",
		Args: json.RawMessage(fmt.Sprintf(`{"addr":"%s:%d","keyType":"ssh-ed25519","fingerprint":%q}`, addr, port, fp)),
	}); err != nil {
		t.Fatalf("ssh.tofu.trust: %v", err)
	}

	connRes, err := h.CallToolContext(context.Background(), pluginapi.ToolCall{
		CallID: "c2", SessionID: "owned-sess", Tool: ToolNameConnect,
		Input: json.RawMessage(fmt.Sprintf(`{"host_id":%q}`, saved.ID)),
	})
	if err != nil || connRes.Result.IsError {
		t.Fatalf("ssh_connect failed: res=%+v err=%v", connRes, err)
	}
	var connOut struct {
		ConnectionID string `json:"connectionId"`
	}
	_ = json.Unmarshal([]byte(connRes.Result.Content), &connOut)
	select {
	case sid := <-termOpened:
		if sid != connOut.ConnectionID {
			t.Fatalf("expected streamId=%q, got %q", connOut.ConnectionID, sid)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for terminal.stream open")
	}
	select {
	case <-termGotData:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for terminal.stream write_output")
	}
	mu.Lock()
	gotPTY := string(termOutput)
	mu.Unlock()
	if !strings.Contains(gotPTY, "hello-pty-output") {
		t.Fatalf("expected PTY output over terminal.stream, got %q", gotPTY)
	}

	// 3. ssh_run 走 human.request + meta 并执行编辑后的命令，同时推送并清理 ui.notifications。
	runRes, err := h.CallToolContext(context.Background(), pluginapi.ToolCall{
		CallID: "c3", SessionID: "owned-sess", Tool: ToolNameRun,
		Input: json.RawMessage(fmt.Sprintf(`{"session_id":%q,"command":"whoami"}`, connOut.ConnectionID)),
	})
	if err != nil || runRes.Result.IsError {
		t.Fatalf("ssh_run failed: res=%+v err=%v", runRes, err)
	}
	if !strings.Contains(runRes.Result.Content, `"executedCommand": "uname -a"`) || !strings.Contains(runRes.Result.Content, `"edited": true`) {
		t.Fatalf("expected edited command executed, got: %s", runRes.Result.Content)
	}
	if !strings.Contains(runRes.Result.Content, "ran:uname -a") {
		t.Fatalf("expected remote output for edited command, got: %s", runRes.Result.Content)
	}
	mu.Lock()
	metaKind := lastHumanMeta["kind"]
	notifActions := append([]string(nil), notifs...)
	mu.Unlock()
	if metaKind != "ssh_command_approval" || len(notifActions) != 2 || notifActions[0] != "upsert" || notifActions[1] != "remove" {
		t.Fatalf("unexpected approval meta/notifs: meta=%v notifs=%v", metaKind, notifActions)
	}

	// 3b. ssh.ui_prefs 默认运维助手关闭，支持持久化助手开关态、宽度与 SFTP 抽屉高度并反映在 ssh.state 快照中。
	initStResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{SurfaceID: "ssh", Method: "ssh.state", Args: json.RawMessage(`{}`)})
	if err != nil || !strings.Contains(string(initStResp.Result), `"assistantOpen":false`) {
		t.Fatalf("expected default ssh.state assistantOpen=false, got=%s err=%v", initStResp.Result, err)
	}
	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "ssh", Method: "ssh.ui_prefs",
		Args: json.RawMessage(`{"op":"set_assistant_open"}`),
	}); err == nil {
		t.Fatal("expected set_assistant_open without assistantOpen to fail")
	}
	openResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "ssh", Method: "ssh.ui_prefs",
		Args: json.RawMessage(`{"op":"set_assistant_open","assistantOpen":true}`),
	})
	if err != nil || !strings.Contains(string(openResp.Result), `"assistantOpen":true`) {
		t.Fatalf("unexpected set_assistant_open(true) result: %s err=%v", openResp.Result, err)
	}
	wResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "ssh", Method: "ssh.ui_prefs",
		Args: json.RawMessage(`{"op":"set_assistant_width","assistantWidth":480}`),
	})
	if err != nil {
		t.Fatalf("set_assistant_width: %v", err)
	}
	if !strings.Contains(string(wResp.Result), `"assistantWidth":480`) {
		t.Fatalf("unexpected set_assistant_width result: %s", wResp.Result)
	}
	hResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "ssh", Method: "ssh.ui_prefs",
		Args: json.RawMessage(`{"op":"set_sftp_height","sftpHeight":9999}`),
	})
	if err != nil {
		t.Fatalf("set_sftp_height: %v", err)
	}
	if !strings.Contains(string(hResp.Result), fmt.Sprintf(`"sftpHeight":%d`, MaxSFTPHeight)) {
		t.Fatalf("expected sftpHeight clamped to %d, got: %s", MaxSFTPHeight, hResp.Result)
	}
	stResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{SurfaceID: "ssh", Method: "ssh.state", Args: json.RawMessage(`{}`)})
	if err != nil || !strings.Contains(string(stResp.Result), `"assistantWidth":480`) || !strings.Contains(string(stResp.Result), `"assistantOpen":true`) {
		t.Fatalf("expected ssh.state contains persisted assistantWidth=480 and assistantOpen=true, got=%s err=%v", stResp.Result, err)
	}
	closeResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "ssh", Method: "ssh.ui_prefs",
		Args: json.RawMessage(`{"op":"set_assistant_open","assistantOpen":false}`),
	})
	if err != nil || !strings.Contains(string(closeResp.Result), `"assistantOpen":false`) {
		t.Fatalf("unexpected set_assistant_open(false) result: %s err=%v", closeResp.Result, err)
	}
	stClosedResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{SurfaceID: "ssh", Method: "ssh.state", Args: json.RawMessage(`{}`)})
	if err != nil || !strings.Contains(string(stClosedResp.Result), `"assistantOpen":false`) {
		t.Fatalf("expected ssh.state contains persisted assistantOpen=false, got=%s err=%v", stClosedResp.Result, err)
	}

	// 4. 校验 manifest.json 中全部 uiAssets SHA-256 与磁盘一致。
	root := filepath.Join("..", "..")
	mRaw, err := os.ReadFile(filepath.Join(root, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := pluginapi.ParseManifest(mRaw)
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	for _, a := range m.UIAssets {
		raw, err := os.ReadFile(filepath.Join(root, a.Path))
		if err != nil {
			t.Fatalf("read asset %s: %v", a.Path, err)
		}
		sum := sha256.Sum256(raw)
		if hex.EncodeToString(sum[:]) != a.SHA256 || int64(len(raw)) != a.Size {
			t.Fatalf("asset %s digest/size mismatch", a.Path)
		}
	}
}

func TestPendingConnectBroadcastDedupAndCancel(t *testing.T) {
	// 启动一个仅接受 TCP 连接但故意不发送 SSH banner 的本地监听，确定性模拟慢握手场景。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	var acceptedMu sync.Mutex
	var accepted []net.Conn
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			acceptedMu.Lock()
			accepted = append(accepted, c)
			acceptedMu.Unlock()
		}
	}()
	defer func() {
		acceptedMu.Lock()
		for _, c := range accepted {
			_ = c.Close()
		}
		acceptedMu.Unlock()
	}()

	tcpAddr := ln.Addr().(*net.TCPAddr)
	svc, err := New(Options{DataDir: t.TempDir(), DialTimeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)

	h := plugintest.New(t, svc.Server(),
		plugintest.WithCapabilities(
			pluginapi.CapStoreRead,
			pluginapi.CapStoreWrite,
			pluginapi.CapUIPublish,
			pluginapi.CapUIHostAction,
			pluginapi.CapSecretsSeal,
			pluginapi.CapSecretsUnseal,
		),
		plugintest.WithCapabilityHandler(pluginapi.CapStoreRead, func(_ context.Context, _ pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{"found":false}`)}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapStoreWrite, func(_ context.Context, _ pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapSecretsSeal, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{"sealed":"S:ok"}`)}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapSecretsUnseal, func(_ context.Context, _ pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{"plaintext":"pw"}`)}, nil
		}),
	)

	saveResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "ssh", Method: "ssh.host.save",
		Args: json.RawMessage(fmt.Sprintf(`{"name":"slow-node","address":"127.0.0.1","port":%d,"user":"ops","authType":"password","password":"pw"}`, tcpAddr.Port)),
	})
	if err != nil {
		t.Fatalf("ssh.host.save: %v", err)
	}
	var saved struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(saveResp.Result, &saved)

	firstDone := make(chan pluginapi.UIRPCResponse, 1)
	firstErr := make(chan error, 1)
	go func() {
		resp, cerr := h.CallUIRPC(pluginapi.UIRPCRequest{
			SurfaceID: "ssh-hosts", Method: "ssh.connect",
			Args: json.RawMessage(fmt.Sprintf(`{"hostId":%q}`, saved.ID)),
		})
		if cerr != nil {
			firstErr <- cerr
			return
		}
		firstDone <- resp
	}()

	// 等待 ssh.state 暴露该在途建连记录。
	var attemptID string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		stResp, serr := h.CallUIRPC(pluginapi.UIRPCRequest{SurfaceID: "ssh", Method: "ssh.state", Args: json.RawMessage(`{}`)})
		if serr == nil {
			var st struct {
				PendingConnections []PendingConnectSnapshot `json:"pendingConnections"`
			}
			_ = json.Unmarshal(stResp.Result, &st)
			if len(st.PendingConnections) == 1 {
				attemptID = st.PendingConnections[0].AttemptID
				if st.PendingConnections[0].HostID != saved.ID || st.PendingConnections[0].HostName != "slow-node" {
					t.Fatalf("unexpected pending snapshot: %+v", st.PendingConnections[0])
				}
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if attemptID == "" {
		t.Fatal("timed out waiting for pending connection to appear in ssh.state")
	}

	// 同主机重复普通点击应直接返回 alreadyConnecting，不再发起第二条拨号。
	dupResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "ssh-hosts", Method: "ssh.connect",
		Args: json.RawMessage(fmt.Sprintf(`{"hostId":%q}`, saved.ID)),
	})
	if err != nil {
		t.Fatalf("duplicate ssh.connect failed: %v", err)
	}
	if !strings.Contains(string(dupResp.Result), `"alreadyConnecting":true`) {
		t.Fatalf("expected alreadyConnecting=true on duplicate click, got: %s", dupResp.Result)
	}

	// 取消在途连接后，首次 rpcConnect 应立即以 cancelled=true 返回，且 pendingConnections 清空。
	cancelResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "ssh", Method: "ssh.connect.cancel",
		Args: json.RawMessage(fmt.Sprintf(`{"attemptId":%q}`, attemptID)),
	})
	if err != nil || !strings.Contains(string(cancelResp.Result), `"cancelled":1`) {
		t.Fatalf("ssh.connect.cancel failed: resp=%s err=%v", cancelResp.Result, err)
	}

	select {
	case cerr := <-firstErr:
		t.Fatalf("cancelled ssh.connect should not return error, got: %v", cerr)
	case resp := <-firstDone:
		if !strings.Contains(string(resp.Result), `"cancelled":true`) {
			t.Fatalf("expected cancelled=true from first ssh.connect, got: %s", resp.Result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for cancelled ssh.connect to unwind")
	}

	if got := svc.listPendingConnects(); len(got) != 0 {
		t.Fatalf("expected pendingConnections empty after cancel, got: %+v", got)
	}
}

func TestSSHAssistantSessionLifecycle(t *testing.T) {
	t.Run("recovers existing owned session then reuses it", func(t *testing.T) {
		svc, err := New(Options{DataDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(svc.Close)

		var (
			mu          sync.Mutex
			kv          = map[string]json.RawMessage{}
			launchCalls int
		)
		h := plugintest.New(t, svc.Server(),
			plugintest.WithCapabilities(
				pluginapi.CapStoreRead,
				pluginapi.CapStoreWrite,
				pluginapi.CapUIPublish,
				pluginapi.CapUIHostAction,
				pluginapi.CapSessionsRead,
				pluginapi.CapSessionsSubsession,
			),
			plugintest.WithCapabilityHandler(pluginapi.CapStoreRead, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
				var in struct {
					Key string `json:"key"`
				}
				_ = json.Unmarshal(req.Payload, &in)
				mu.Lock()
				val, ok := kv[in.Key]
				mu.Unlock()
				if !ok {
					return pluginapi.CapabilityResult{Data: json.RawMessage(`{"found":false}`)}, nil
				}
				raw, _ := json.Marshal(map[string]any{"found": true, "value": json.RawMessage(val)})
				return pluginapi.CapabilityResult{Data: raw}, nil
			}),
			plugintest.WithCapabilityHandler(pluginapi.CapStoreWrite, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
				var in struct {
					Key   string          `json:"key"`
					Value json.RawMessage `json:"value"`
				}
				_ = json.Unmarshal(req.Payload, &in)
				mu.Lock()
				kv[in.Key] = append(json.RawMessage(nil), in.Value...)
				mu.Unlock()
				return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
			}),
			plugintest.WithCapabilityHandler(pluginapi.CapSessionsRead, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
				switch req.Action {
				case "list":
					return pluginapi.CapabilityResult{Data: json.RawMessage(`{"sessions":[{"id":"other-1","owner":"com.other","archived":false},{"id":"ssh-legacy-1","owner":"com.plumeai.ssh","archived":false}]}`)}, nil
				case "get":
					var in struct {
						SessionID string `json:"sessionId"`
					}
					_ = json.Unmarshal(req.Payload, &in)
					if in.SessionID == "ssh-legacy-1" {
						return pluginapi.CapabilityResult{Data: json.RawMessage(`{"session":{"id":"ssh-legacy-1","owner":"com.plumeai.ssh","archived":false}}`)}, nil
					}
					return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeNotFound, "not found")
				default:
					return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "unexpected action")
				}
			}),
			plugintest.WithCapabilityHandler(pluginapi.CapSessionsSubsession, func(_ context.Context, _ pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
				mu.Lock()
				launchCalls++
				mu.Unlock()
				return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true,"sessionId":"ssh-new-1"}`)}, nil
			}),
		)

		stResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{SurfaceID: "ssh", Method: "ssh.state", Args: json.RawMessage(`{}`)})
		if err != nil {
			t.Fatalf("ssh.state: %v", err)
		}
		if !strings.Contains(string(stResp.Result), `"assistantSessionId":"ssh-legacy-1"`) {
			t.Fatalf("expected recovered assistantSessionId ssh-legacy-1, got %s", stResp.Result)
		}
		if launchCalls != 0 {
			t.Fatalf("expected zero subsession launches when legacy owned session exists, got %d", launchCalls)
		}
	})

	t.Run("launches owned session once when missing or archived", func(t *testing.T) {
		svc, err := New(Options{DataDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(svc.Close)

		var (
			mu       sync.Mutex
			kv       = map[string]json.RawMessage{}
			sessions = map[string]struct {
				owner    string
				archived bool
			}{"ssh-old": {owner: PluginID, archived: true}}
			launchCalls int
		)
		kv[UIPrefsKVKey] = json.RawMessage(`{"assistantSessionId":"ssh-old"}`)

		h := plugintest.New(t, svc.Server(),
			plugintest.WithCapabilities(
				pluginapi.CapStoreRead,
				pluginapi.CapStoreWrite,
				pluginapi.CapUIPublish,
				pluginapi.CapUIHostAction,
				pluginapi.CapSessionsRead,
				pluginapi.CapSessionsSubsession,
			),
			plugintest.WithCapabilityHandler(pluginapi.CapStoreRead, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
				var in struct {
					Key string `json:"key"`
				}
				_ = json.Unmarshal(req.Payload, &in)
				mu.Lock()
				val, ok := kv[in.Key]
				mu.Unlock()
				if !ok {
					return pluginapi.CapabilityResult{Data: json.RawMessage(`{"found":false}`)}, nil
				}
				raw, _ := json.Marshal(map[string]any{"found": true, "value": json.RawMessage(val)})
				return pluginapi.CapabilityResult{Data: raw}, nil
			}),
			plugintest.WithCapabilityHandler(pluginapi.CapStoreWrite, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
				var in struct {
					Key   string          `json:"key"`
					Value json.RawMessage `json:"value"`
				}
				_ = json.Unmarshal(req.Payload, &in)
				mu.Lock()
				kv[in.Key] = append(json.RawMessage(nil), in.Value...)
				mu.Unlock()
				return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
			}),
			plugintest.WithCapabilityHandler(pluginapi.CapSessionsRead, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
				mu.Lock()
				defer mu.Unlock()
				switch req.Action {
				case "list":
					var items []map[string]any
					for id, st := range sessions {
						items = append(items, map[string]any{"id": id, "owner": st.owner, "archived": st.archived})
					}
					raw, _ := json.Marshal(map[string]any{"sessions": items})
					return pluginapi.CapabilityResult{Data: raw}, nil
				case "get":
					var in struct {
						SessionID string `json:"sessionId"`
					}
					_ = json.Unmarshal(req.Payload, &in)
					st, ok := sessions[in.SessionID]
					if !ok {
						return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeNotFound, "not found")
					}
					raw, _ := json.Marshal(map[string]any{"session": map[string]any{"id": in.SessionID, "owner": st.owner, "archived": st.archived}})
					return pluginapi.CapabilityResult{Data: raw}, nil
				default:
					return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "unexpected action")
				}
			}),
			plugintest.WithCapabilityHandler(pluginapi.CapSessionsSubsession, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
				var in pluginapi.SubsessionLaunchRequest
				_ = json.Unmarshal(req.Payload, &in)
				if in.Owner != PluginID || in.StartTurn {
					return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "unexpected launch params")
				}
				mu.Lock()
				launchCalls++
				sid := fmt.Sprintf("ssh-created-%d", launchCalls)
				sessions[sid] = struct {
					owner    string
					archived bool
				}{owner: PluginID, archived: false}
				mu.Unlock()
				raw, _ := json.Marshal(pluginapi.SubsessionLaunchResponse{OK: true, SessionID: sid})
				return pluginapi.CapabilityResult{Data: raw}, nil
			}),
		)

		var wg sync.WaitGroup
		results := make([]string, 4)
		for i := range results {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				resp, rerr := h.CallUIRPC(pluginapi.UIRPCRequest{SurfaceID: "ssh", Method: "ssh.assistant.ensure", Args: json.RawMessage(`{}`)})
				if rerr != nil {
					t.Errorf("ssh.assistant.ensure[%d]: %v", idx, rerr)
					return
				}
				var out struct {
					AssistantSessionID string `json:"assistantSessionId"`
				}
				_ = json.Unmarshal(resp.Result, &out)
				results[idx] = out.AssistantSessionID
			}(i)
		}
		wg.Wait()
		if launchCalls != 1 {
			t.Fatalf("expected single concurrent launch, got %d", launchCalls)
		}
		for i, got := range results {
			if got != "ssh-created-1" {
				t.Fatalf("result[%d] = %q, want ssh-created-1", i, got)
			}
		}
	})
}

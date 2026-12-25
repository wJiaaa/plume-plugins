package engine

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/bridge"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type memKV struct {
	mu   sync.Mutex
	data map[string]json.RawMessage
}

func newMemKV() *memKV { return &memKV{data: make(map[string]json.RawMessage)} }
func (m *memKV) Get(_ context.Context, key string) (json.RawMessage, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.data[key]
	return append(json.RawMessage(nil), v...), ok, nil
}
func (m *memKV) Set(_ context.Context, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.data[key] = raw
	m.mu.Unlock()
	return nil
}
func (m *memKV) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	delete(m.data, key)
	m.mu.Unlock()
	return nil
}

type fakePiProcess struct {
	id          string
	pid         int
	resolvedCWD string
	stdinR      *io.PipeReader
	stdinW      *io.PipeWriter
	stdoutR     *io.PipeReader
	stdoutW     *io.PipeWriter
	stderrR     *io.PipeReader
	stderrW     *io.PipeWriter

	outMu    sync.Mutex
	exitOnce sync.Once
	exitDone chan struct{}
	exitErr  error
}

var _ enginekit.Process = (*fakePiProcess)(nil)

func newFakePiProcess(id string, pid int, cwd string, onLine func(proc *fakePiProcess, line string)) *fakePiProcess {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	p := &fakePiProcess{
		id:          id,
		pid:         pid,
		resolvedCWD: cwd,
		stdinR:      inR,
		stdinW:      inW,
		stdoutR:     outR,
		stdoutW:     outW,
		stderrR:     errR,
		stderrW:     errW,
		exitDone:    make(chan struct{}),
	}
	go func() {
		sc := bufio.NewScanner(inR)
		sc.Buffer(make([]byte, 4096), 1024*1024)
		for sc.Scan() {
			if onLine != nil {
				onLine(p, sc.Text())
			}
		}
	}()
	return p
}

func (p *fakePiProcess) Stdin() io.WriteCloser { return p.stdinW }
func (p *fakePiProcess) Stdout() io.ReadCloser { return p.stdoutR }
func (p *fakePiProcess) Stderr() io.ReadCloser { return p.stderrR }
func (p *fakePiProcess) PID() int              { return p.pid }
func (p *fakePiProcess) ResolvedCWD() string   { return p.resolvedCWD }
func (p *fakePiProcess) TempDir() string       { return "" }
func (p *fakePiProcess) CloseStdin() error     { return p.stdinW.Close() }
func (p *fakePiProcess) Wait() error           { <-p.exitDone; return p.exitErr }
func (p *fakePiProcess) Terminate(time.Duration) error {
	p.finish(nil)
	return nil
}
func (p *fakePiProcess) Kill() error {
	p.finish(nil)
	return nil
}

func (p *fakePiProcess) writeStdout(s string) {
	p.outMu.Lock()
	defer p.outMu.Unlock()
	_, _ = p.stdoutW.Write([]byte(s))
}

func (p *fakePiProcess) sendJSON(v any) {
	raw, _ := json.Marshal(v)
	p.writeStdout(string(raw) + "\n")
}

func (p *fakePiProcess) finish(err error) {
	p.exitOnce.Do(func() {
		p.exitErr = err
		_ = p.stdoutW.Close()
		_ = p.stderrW.Close()
		_ = p.stdinW.Close()
		_ = p.stdinR.Close()
		close(p.exitDone)
	})
}

type syncBehavior int

const (
	syncAckOK syncBehavior = iota
	syncAckReject
	syncRPCFail
	syncNoAck
	syncExitBeforeAck
)

type fakePiRuntime struct {
	mu              sync.Mutex
	nextProc        int
	spawnCount      int
	spawnedArgs     map[string][]string
	sessionFiles    map[string]string
	forkMsgs        []protocol.PiForkMessage
	entries         []protocol.PiSessionEntry
	modelsFetch     int
	steeredMsgs     []string
	abortedCount    int
	revertedTo      string
	holdStreamCh    chan struct{}
	needApproval    bool
	syncMode        syncBehavior
	userPromptCount int
	onUIResp        func(protocol.ExtensionUIResponse)
}

func newFakePiRuntime() *fakePiRuntime {
	return &fakePiRuntime{
		spawnedArgs:  make(map[string][]string),
		sessionFiles: make(map[string]string),
		forkMsgs: []protocol.PiForkMessage{
			{EntryID: "u1", Text: "first"},
			{EntryID: "u2", Text: "second"},
		},
		entries: []protocol.PiSessionEntry{
			{Type: "message", ID: "u1", ParentID: ""},
			{Type: "message", ID: "a1", ParentID: "u1"},
			{Type: "message", ID: "u2", ParentID: "a1"},
			{Type: "message", ID: "a2", ParentID: "u2"},
		},
	}
}

func (f *fakePiRuntime) ResolveBinary(context.Context, enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error) {
	return enginekit.ResolveResult{
		Found:       true,
		Path:        "/usr/local/bin/pi",
		Fingerprint: "fp-pi-180",
	}, nil
}

func (f *fakePiRuntime) Spawn(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
	f.mu.Lock()
	f.nextProc++
	f.spawnCount++
	procID := fmt.Sprintf("pi-proc-%d", f.nextProc)
	pid := 2000 + f.nextProc
	f.spawnedArgs[procID] = append([]string(nil), spec.Args...)
	sessFile := "/tmp/pi-sess-" + procID + ".jsonl"
	for i := 0; i+1 < len(spec.Args); i++ {
		if spec.Args[i] == "--session" {
			sessFile = spec.Args[i+1]
		}
	}
	f.sessionFiles[procID] = sessFile
	f.mu.Unlock()

	proc := newFakePiProcess(procID, pid, spec.CWD, func(p *fakePiProcess, line string) {
		var msg map[string]any
		if json.Unmarshal([]byte(strings.TrimSpace(line)), &msg) != nil {
			return
		}
		go f.handleIncoming(p, msg)
	})

	if len(spec.Args) == 1 && spec.Args[0] == "--version" {
		go func() {
			proc.writeStdout("1.8.0\n")
			proc.finish(nil)
		}()
	}
	return proc, nil
}

func (f *fakePiRuntime) handleIncoming(proc *fakePiProcess, msg map[string]any) {
	typ, _ := msg["type"].(string)
	id, _ := msg["id"].(string)
	if typ == "extension_ui_response" {
		raw, _ := json.Marshal(msg)
		var resp protocol.ExtensionUIResponse
		if json.Unmarshal(raw, &resp) == nil {
			f.mu.Lock()
			cb := f.onUIResp
			f.mu.Unlock()
			if cb != nil {
				cb(resp)
			}
		}
		return
	}

	reply := func(data any) {
		proc.sendJSON(map[string]any{
			"id": id, "type": "response", "command": typ, "success": true, "data": data,
		})
	}

	switch typ {
	case protocol.CmdGetState:
		f.mu.Lock()
		sf := f.sessionFiles[proc.id]
		f.mu.Unlock()
		reply(map[string]any{
			"sessionId":     "pi-" + proc.id,
			"sessionFile":   sf,
			"thinkingLevel": "medium",
			"model": map[string]any{
				"id": "claude-sonnet-4-5", "name": "Claude Sonnet 4.5", "provider": "anthropic",
				"reasoning": true, "input": []string{"text", "image"}, "contextWindow": 200000, "maxTokens": 16384,
			},
		})
	case protocol.CmdGetAvailableModels:
		f.mu.Lock()
		f.modelsFetch++
		f.mu.Unlock()
		reply(map[string]any{
			"models": []map[string]any{
				{
					"id": "claude-sonnet-4-5", "name": "Claude Sonnet 4.5", "provider": "anthropic",
					"reasoning": true, "input": []string{"text", "image"}, "contextWindow": 200000, "maxTokens": 16384,
				},
				{
					"id": "gpt-5", "name": "GPT-5", "provider": "openai",
					"reasoning": true, "input": []string{"text"}, "contextWindow": 128000, "maxTokens": 16384,
				},
			},
		})
	case protocol.CmdGetCommands:
		reply(map[string]any{
			"commands": []map[string]any{
				{"name": "__plume_sync", "description": "internal", "source": "extension"},
				{"name": "fix-tests", "description": "Fix failing tests", "source": "prompt"},
			},
		})
	case protocol.CmdSetModel:
		reply(map[string]any{"id": msg["modelId"], "provider": msg["provider"], "contextWindow": 200000})
	case protocol.CmdSetThinkingLevel, protocol.CmdClearQueue, protocol.CmdSetSessionName:
		reply(map[string]any{})
	case protocol.CmdAbort:
		f.mu.Lock()
		f.abortedCount++
		ch := f.holdStreamCh
		f.mu.Unlock()
		reply(map[string]any{})
		if ch != nil {
			select {
			case <-ch:
			default:
				close(ch)
			}
		}
		proc.sendJSON(map[string]any{"type": "agent_settled", "aborted": true})
	case protocol.CmdSteer:
		text, _ := msg["message"].(string)
		f.mu.Lock()
		f.steeredMsgs = append(f.steeredMsgs, text)
		f.mu.Unlock()
		reply(map[string]any{"disposition": "queued"})
	case protocol.CmdCompact:
		reply(map[string]any{"summary": "Compacted conversation", "usage": map[string]any{"input": 100, "output": 20}})
	case protocol.CmdGetSessionStats:
		reply(map[string]any{
			"contextUsage": map[string]any{"tokens": 4200, "contextWindow": 200000, "percent": 2.1},
		})
	case protocol.CmdGetForkMessages:
		f.mu.Lock()
		msgs := append([]protocol.PiForkMessage(nil), f.forkMsgs...)
		f.mu.Unlock()
		reply(map[string]any{"messages": msgs})
	case protocol.CmdGetEntries:
		f.mu.Lock()
		ents := append([]protocol.PiSessionEntry(nil), f.entries...)
		f.mu.Unlock()
		reply(map[string]any{"entries": ents, "leafId": "a2"})
	case protocol.CmdClone:
		f.mu.Lock()
		f.sessionFiles[proc.id] = "/tmp/pi-cloned-session.jsonl"
		f.mu.Unlock()
		reply(map[string]any{"cancelled": false})
	case protocol.CmdFork:
		f.mu.Lock()
		f.sessionFiles[proc.id] = "/tmp/pi-forked-session.jsonl"
		f.mu.Unlock()
		reply(map[string]any{"cancelled": false, "text": "second"})
	case protocol.CmdPrompt:
		text, _ := msg["message"].(string)
		if strings.HasPrefix(text, "/__plume_sync ") {
			f.handleSyncPrompt(proc, id, typ, text)
			return
		}
		if strings.HasPrefix(text, "/__plume_revert ") {
			rawB64 := strings.TrimPrefix(text, "/__plume_revert ")
			rawJSON, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(rawB64))
			var rp bridge.RevertPayload
			_ = json.Unmarshal(rawJSON, &rp)
			f.mu.Lock()
			f.revertedTo = rp.TargetID
			f.mu.Unlock()
			ackBytes, _ := json.Marshal(bridge.Ack{Op: "revert", ReqID: rp.ReqID, OK: true, TargetID: rp.TargetID})
			proc.sendJSON(map[string]any{
				"type": "extension_ui_request", "id": "st-rev", "method": "setStatus",
				"statusKey": bridge.StatusAckKey, "statusText": string(ackBytes),
			})
			reply(map[string]any{"disposition": "handled"})
			return
		}
		f.mu.Lock()
		f.userPromptCount++
		hold := f.holdStreamCh
		askApproval := f.needApproval
		f.mu.Unlock()

		reply(map[string]any{"disposition": "started"})
		proc.sendJSON(map[string]any{"type": "turn_start"})
		proc.sendJSON(map[string]any{"type": "message_start", "message": map[string]any{"role": "assistant"}})
		if askApproval {
			meta, _ := json.Marshal(bridge.ApprovalRequest{
				ToolName:   "bash",
				ToolCallID: "tc-bash-1",
				Input:      map[string]any{"command": "rm -rf /tmp/demo"},
			})
			proc.sendJSON(map[string]any{
				"type":    "extension_ui_request",
				"id":      "approve-1",
				"method":  "confirm",
				"title":   bridge.ApprovalTitlePrefix + string(meta),
				"message": "bash: rm -rf /tmp/demo",
			})
		}
		if hold != nil {
			<-hold
			return
		}
		replyText := "Hello from Pi"
		if strings.Contains(text, "Generate a concise session title") {
			replyText = "Build Pi Engine"
		}
		proc.sendJSON(map[string]any{
			"type": "message_update",
			"assistantMessageEvent": map[string]any{
				"type": "text_delta", "contentIndex": 0, "delta": replyText,
			},
		})
		proc.sendJSON(map[string]any{
			"type": "message_end",
			"message": map[string]any{
				"role":  "assistant",
				"usage": map[string]any{"input": 300, "output": 45, "totalTokens": 345},
			},
		})
		proc.sendJSON(map[string]any{"type": "agent_settled", "aborted": false})
	}
}

func (f *fakePiRuntime) handleSyncPrompt(proc *fakePiProcess, id, typ, text string) {
	rawB64 := strings.TrimPrefix(text, "/__plume_sync ")
	rawJSON, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(rawB64))
	var sp bridge.SyncPayload
	_ = json.Unmarshal(rawJSON, &sp)

	f.mu.Lock()
	mode := f.syncMode
	f.mu.Unlock()

	switch mode {
	case syncRPCFail:
		proc.sendJSON(map[string]any{
			"id": id, "type": "response", "command": typ, "success": false, "error": "unknown slash command __plume_sync",
		})
		return
	case syncNoAck:
		proc.sendJSON(map[string]any{
			"id": id, "type": "response", "command": typ, "success": true, "data": map[string]any{"disposition": "handled"},
		})
		return
	case syncExitBeforeAck:
		proc.sendJSON(map[string]any{
			"id": id, "type": "response", "command": typ, "success": true, "data": map[string]any{"disposition": "handled"},
		})
		proc.finish(fmt.Errorf("exit status 1"))
		return
	case syncAckReject:
		ackBytes, _ := json.Marshal(bridge.Ack{Op: "sync", ReqID: sp.ReqID, OK: false, Error: "mcp mount failed"})
		proc.sendJSON(map[string]any{
			"type": "extension_ui_request", "id": "st-sync", "method": "setStatus",
			"statusKey": bridge.StatusAckKey, "statusText": string(ackBytes),
		})
		proc.sendJSON(map[string]any{
			"id": id, "type": "response", "command": typ, "success": true, "data": map[string]any{"disposition": "handled"},
		})
		return
	default:
		ackBytes, _ := json.Marshal(bridge.Ack{Op: "sync", ReqID: sp.ReqID, OK: true, MCPSupported: true})
		proc.sendJSON(map[string]any{
			"type": "extension_ui_request", "id": "st-sync", "method": "setStatus",
			"statusKey": bridge.StatusAckKey, "statusText": string(ackBytes),
		})
		proc.sendJSON(map[string]any{
			"id": id, "type": "response", "command": typ, "success": true, "data": map[string]any{"disposition": "handled"},
		})
	}
}

type fakeTurnRun struct {
	req             pluginapi.EngineTurnRequest
	stores          map[string]*memKV
	mu              sync.Mutex
	events          []pluginapi.EngineTurnEvent
	approveReqs     []pluginsdk.ApproveRequest
	approveDecision pluginapi.ApproveDecisionKind
	approveErr      error
	askHumanResult  *pluginsdk.AskHumanResult
}

func (r *fakeTurnRun) Request() pluginapi.EngineTurnRequest { return r.req }
func (r *fakeTurnRun) Emit(_ context.Context, ev pluginapi.EngineTurnEvent) error {
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.mu.Unlock()
	return nil
}
func (r *fakeTurnRun) Approve(_ context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
	r.mu.Lock()
	r.approveReqs = append(r.approveReqs, req)
	dec := r.approveDecision
	err := r.approveErr
	r.mu.Unlock()
	if err != nil {
		return pluginsdk.ApproveResult{}, err
	}
	if dec == "" {
		dec = pluginapi.ApproveDecisionAllowOnce
	}
	return pluginsdk.ApproveResult{Decision: dec}, nil
}
func (r *fakeTurnRun) AskHuman(_ context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
	if err := pluginapi.ValidateAskHumanRequest(req); err != nil {
		return pluginsdk.AskHumanResult{}, err
	}
	r.mu.Lock()
	res := r.askHumanResult
	r.mu.Unlock()
	if res == nil {
		return pluginsdk.AskHumanResult{
			Outcome: pluginsdk.AskHumanOutcomeAnswered,
			Answers: []pluginsdk.AskHumanAnswer{{QuestionID: "q1", CustomText: "ok"}},
		}, nil
	}
	return *res, nil
}
func (r *fakeTurnRun) SessionStore() enginekit.SessionKV { return r.SessionStoreFor(r.req.SessionID) }
func (r *fakeTurnRun) SessionStoreFor(id string) enginekit.SessionKV {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stores[id] == nil {
		r.stores[id] = newMemKV()
	}
	return r.stores[id]
}

package presets

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func TestFixedFivePresetsContract(t *testing.T) {
	all := All()
	if len(all) != 5 {
		t.Fatalf("expected exactly 5 fixed presets, got %d", len(all))
	}
	wantIDs := []string{"antigravity", "gemini", "opencode", "kiro", "qwen"}
	for i, p := range all {
		if p.ID != wantIDs[i] {
			t.Fatalf("preset[%d]=%q want %q", i, p.ID, wantIDs[i])
		}
		if p.Dialect == nil {
			t.Fatalf("preset %s missing Dialect", p.ID)
		}
	}
	for _, forbidden := range []string{"copilot", "cursor", "custom"} {
		if _, ok := ByID(forbidden); ok {
			t.Fatalf("forbidden preset %q must not exist", forbidden)
		}
	}

	// StripEnvPatterns（GEMINI_API_KEY/GOOGLE_*）严格仅限 antigravity 槽位。
	agy, _ := ByID(EngineAntigravity)
	if !slices.Contains(agy.StripEnv, "GEMINI_API_KEY") {
		t.Fatalf("antigravity must strip GEMINI_API_KEY, got %v", agy.StripEnv)
	}
	for _, id := range []string{EngineGemini, EngineOpenCode, EngineKiro, EngineQwen} {
		p, _ := ByID(id)
		if slices.Contains(p.StripEnv, "GEMINI_API_KEY") || slices.Contains(p.StripEnv, "GOOGLE_*") {
			t.Fatalf("preset %s must NOT strip GEMINI_API_KEY/GOOGLE_*: %v", id, p.StripEnv)
		}
		if p.SupportsSteer {
			t.Fatalf("preset %s must have SupportsSteer=false", id)
		}
	}
	if !agy.SupportsSteer || !agy.AcceptsUnadvertisedHTTPMCP || !agy.ApplyAntigravityPromptRules || !agy.HasQuotaMeter {
		t.Fatalf("unexpected antigravity flags: %+v", agy)
	}
}

func TestGeminiPresetArgsOAuthHijackAndSyntheticCatalog(t *testing.T) {
	p, ok := ByID(EngineGemini)
	if !ok {
		t.Fatal("missing gemini preset")
	}
	spec := p.BuildProcessSpec("", "/repo")
	if strings.Join(spec.Args, " ") != "--acp --approval-mode default" {
		t.Fatalf("gemini args=%v want [--acp --approval-mode default]", spec.Args)
	}
	if spec.Env["NO_BROWSER"] != "true" {
		t.Fatalf("gemini must set NO_BROWSER=true, got %v", spec.Env)
	}
	if !p.KeepsEverySession || !p.LinksFileMentions {
		t.Fatalf("gemini flags mismatch: %+v", p)
	}
	if !DetectGeminiStdoutOAuthHijack("Please visit the following URL to authorize: https://accounts.google.com/o/oauth2/v2/auth") {
		t.Fatal("expected stdout OAuth hijack detected")
	}
	if DetectGeminiStdoutOAuthHijack(`{"jsonrpc":"2.0","id":1}`) {
		t.Fatal("valid JSON-RPC line must not trigger OAuth hijack")
	}
	classified := ClassifyGeminiError("401 UNAUTHENTICATED")
	if !strings.Contains(strings.ToLower(classified), "unauthorized") || !strings.Contains(classified, "/auth") {
		t.Fatalf("expected unauthorized + /auth guidance, got %q", classified)
	}
	cat := DefaultGeminiCatalog(antigravity.VersionCheckResult{Found: true, Supported: true, Version: "0.70.0", Fingerprint: "fp-g"})
	if len(cat.Models) != 1 || cat.Models[0].ID != "default" {
		t.Fatalf("expected single synthetic default model, got %+v", cat.Models)
	}
}

func TestOpenCodePresetDialectChildUpdateCompactionAndCrossDir(t *testing.T) {
	p, _ := ByID(EngineOpenCode)
	spec := p.BuildProcessSpec("", "/repo")
	if spec.Env["OPENCODE_CLIENT"] != "acp" || spec.Env["OPENCODE_ENABLE_QUESTION_TOOL"] != "false" {
		t.Fatalf("opencode env mismatch: %v", spec.Env)
	}
	caps := p.BuildClientCapabilities()
	if caps.Meta["opencode/child-session-updates"] != true {
		t.Fatalf("expected opencode/child-session-updates capability meta, got %+v", caps.Meta)
	}
	if DefaultOpenCodeDialect.PlanModeID() != "plan" || DefaultOpenCodeDialect.DefaultModeID() != "build" {
		t.Fatal("expected OpenCode plan/build mode hints")
	}

	raw := json.RawMessage(`{"childSessionId":"child-1","title":"Explorer","line":"Explorer: scanning files"}`)
	cid, title, isReplay, ok := OpenCodeChildMeta("_opencode/session/child_update", raw)
	if !ok || isReplay || cid != "child-1" || title != "Explorer" {
		t.Fatalf("unexpected OpenCodeChildMeta: cid=%q title=%q replay=%v ok=%v", cid, title, isReplay, ok)
	}
	act, ok := DefaultOpenCodeDialect.ParseChildUpdate("opencode/session/child_update", raw)
	if !ok || act.Line != "scanning files" {
		t.Fatalf("expected stripped title prefix, got ok=%v act=%+v", ok, act)
	}
	// _meta.isReplay=true 必须被过滤。
	replayRaw := json.RawMessage(`{"childSessionId":"child-1","_meta":{"isReplay":true},"line":"old"}`)
	if _, ok := DefaultOpenCodeDialect.ParseChildUpdate("opencode/session/child_update", replayRaw); ok {
		t.Fatal("replayed OpenCode child update must be ignored")
	}

	infoEv, matched := ParseOpenCodeSessionInfoMeta(map[string]any{
		"opencode/compaction": map[string]any{"status": "completed", "summary": "compacted ok"},
		"opencode/retry":      map[string]any{"message": "retrying upstream", "attempt": float64(2)},
	})
	if !matched || infoEv.CompactionSummary != "compacted ok" || infoEv.RetryAttempt != 2 {
		t.Fatalf("unexpected OpenCode session info meta: %+v", infoEv)
	}
	if !IsOpenCodeCrossDirLoadError(&acpkit.RPCError{Code: -32602, Message: "session belongs to another directory"}) {
		t.Fatal("expected -32602 cross-dir load error detected")
	}
	cold := FormatOpenCodeColdStartError(&acpkit.RPCError{Code: -32603, Message: "internal init failure"})
	if !strings.Contains(cold, "opencode auth login") {
		t.Fatalf("expected friendly cold-start guidance, got %q", cold)
	}
}

func TestKiroPresetAutopilotUsageWindowWhoamiAndSubtask(t *testing.T) {
	p, _ := ByID(EngineKiro)
	if !p.DisableSetMode || p.SupportsPlanMode || p.CompactRPCMethod != "_kiro/session/compact" {
		t.Fatalf("unexpected kiro flags: %+v", p)
	}
	if opt := KiroAutopilotConfigOption("ask"); opt.ConfigID != "autopilot" || opt.Value != "off" {
		t.Fatalf("non-auto permission must force autopilot=off, got %+v", opt)
	}
	if opt := KiroAutopilotConfigOption("auto"); opt.ConfigID != "autopilot" || opt.Value != "on" {
		t.Fatalf("auto permission should set autopilot=on, got %+v", opt)
	}
	if _, _, ok := ComputeKiroContextEstimate(42.5, 0); ok {
		t.Fatal("MUST NEVER forge WindowTokens=100 when real context window is unknown")
	}
	used, win, ok := ComputeKiroContextEstimate(25, 200000)
	if !ok || used != 50000 || win != 200000 {
		t.Fatalf("unexpected kiro context estimate: used=%d win=%d ok=%v", used, win, ok)
	}
	if pct, ok := ExtractKiroUsagePercentage(map[string]any{"kiro": map[string]any{"usagePercentage": 37.5}}); !ok || pct != 37.5 {
		t.Fatalf("expected usagePercentage 37.5, got pct=%v ok=%v", pct, ok)
	}
	if id, ok := ExtractKiroSubtaskID(map[string]any{"_meta": map[string]any{"kiro": map[string]any{"agentSubtaskId": "sub-9"}}}); !ok || id != "sub-9" {
		t.Fatalf("expected agentSubtaskId sub-9, got id=%q ok=%v", id, ok)
	}
	filtered := DefaultKiroDialect.FilterSlashCommands([]acpkit.SlashCommand{{Name: "fetch_cloud_config"}, {Name: "review"}})
	if len(filtered) != 1 || filtered[0].Name != "review" {
		t.Fatalf("expected fetch_cloud_config filtered, got %+v", filtered)
	}

	// whoami 首行 JSON 门控：未登录直接返回 unauthorized，不执行 --list-models。
	var invokedArgs [][]string
	spawnUnauth := func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
		invokedArgs = append(invokedArgs, append([]string(nil), spec.Args...))
		return newShortMockProc(`{"authenticated":false}`+"\nWARNING: trailing noise", "", nil), nil
	}
	if _, err := DiscoverKiroModelsViaCLI(context.Background(), "", antigravity.VersionCheckResult{Found: true, Supported: true}, spawnUnauth); err == nil || !strings.Contains(strings.ToLower(err.Error()), "unauthorized") {
		t.Fatalf("expected unauthorized error from whoami gate, got %v", err)
	}
	if len(invokedArgs) != 1 || strings.Join(invokedArgs[0], " ") != "whoami --format json" {
		t.Fatalf("expected only whoami invoked when unauthenticated, got %v", invokedArgs)
	}
}

type fakeAskHumanActor struct {
	reply pluginsdk.AskHumanResult
}

func (f fakeAskHumanActor) Approve(_ context.Context, _ pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
	return pluginsdk.ApproveResult{}, errors.New("unexpected approve call")
}

func (f fakeAskHumanActor) AskHuman(_ context.Context, _ pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
	return f.reply, nil
}

func TestQwenPresetUserQuestionInboundDialectPreparingAndListModels(t *testing.T) {
	p, _ := ByID(EngineQwen)
	if !p.DisableLegacySetModel || !p.ForceExplicitDefaultOnAsk || p.CompactCommand != "/compress" || !p.KeepsEverySession {
		t.Fatalf("unexpected qwen flags: %+v", p)
	}
	if DefaultQwenDialect.SupportsLegacySetModel(nil) {
		t.Fatal("qwen must NEVER allow legacy session/set_model")
	}

	// 反向扩展请求。
	reply, handled, err := DefaultQwenDialect.HandleDialectRequest(context.Background(), "craft/drainMidTurnQueue", nil)
	if err != nil || !handled {
		t.Fatalf("expected craft/drainMidTurnQueue handled, err=%v handled=%v", err, handled)
	}
	m, _ := reply.(map[string]any)
	if m["hasQueuedPrompt"] != false {
		t.Fatalf("unexpected drainMidTurnQueue reply: %+v", reply)
	}
	reply2, handled2, err2 := DefaultQwenDialect.HandleDialectRequest(context.Background(), "_qwencode/start_turn", nil)
	if err2 != nil || !handled2 || reply2.(map[string]any)["accepted"] != true {
		t.Fatalf("unexpected _qwencode/start_turn reply: %+v %v %v", reply2, handled2, err2)
	}

	// user_question 转 AskHuman 并顶层回填 ExtraFields["answers"] + proceed_once。
	req := acpkit.PermissionRequest{
		ToolCall: &acpkit.ToolCall{
			ToolCallID: "uq-1",
			Title:      "Choose target",
			Meta:       map[string]any{"qwenInteractionKind": "user_question"},
			RawInput: map[string]any{
				"questions": []any{
					map[string]any{"question": "Which runtime?", "options": []any{"Go", "Rust"}},
				},
			},
		},
		Options: []acpkit.PermissionOption{{OptionID: "proceed_once", Kind: "allow_once"}},
	}
	out, ok := HandleQwenUserQuestion(context.Background(), fakeAskHumanActor{
		reply: pluginsdk.AskHumanResult{Answered: true, Answer: "Go"},
	}, req, "")
	if !ok || out.Outcome != "selected" || out.OptionID != "proceed_once" {
		t.Fatalf("unexpected HandleQwenUserQuestion outcome: ok=%v out=%+v", ok, out)
	}
	answers, _ := out.ExtraFields["answers"].(map[string]any)
	if answers["Which runtime?"] != "Go" {
		t.Fatalf("expected answers map populated, got %+v", out.ExtraFields)
	}

	// preparing 占位与 parentToolCallId 与截断模型 ID 过滤。
	if !IsQwenPreparingPlaceholder(map[string]any{"_meta": map[string]any{"phase": "preparing"}, "rawInput": map[string]any{}}) {
		t.Fatal("expected preparing placeholder with empty rawInput dropped")
	}
	if IsQwenPreparingPlaceholder(map[string]any{"_meta": map[string]any{"phase": "preparing"}, "rawInput": map[string]any{"path": "a.go"}}) {
		t.Fatal("non-empty rawInput must not be treated as empty preparing placeholder")
	}
	if pid, ok := ExtractQwenParentToolCallID(map[string]any{"_meta": map[string]any{"parentToolCallId": "ptc-7"}}); !ok || pid != "ptc-7" {
		t.Fatalf("expected parentToolCallId ptc-7, got %q %v", pid, ok)
	}
	models := ParseQwenListModels("qwen3-coder-plus\nqwen3-very-long-model-id…\nqwen-turbo...\n")
	if len(models) != 1 || models[0].ID != "qwen3-coder-plus" {
		t.Fatalf("expected truncated ellipsis model IDs filtered out, got %+v", models)
	}
	filteredCmds := DefaultQwenDialect.FilterSlashCommands([]acpkit.SlashCommand{
		{Name: "compress"}, {Name: "clear"}, {Name: "reset"}, {Name: "new"}, {Name: "help"},
	})
	if len(filteredCmds) != 1 || filteredCmds[0].Name != "help" {
		t.Fatalf("expected compress/clear/reset/new filtered, got %+v", filteredCmds)
	}
}

type shortMockProc struct {
	outR *io.PipeReader
	errR *io.PipeReader
	inW  *io.PipeWriter
	err  error
}

func newShortMockProc(stdout, stderr string, waitErr error) *shortMockProc {
	_, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	go func() {
		_, _ = outW.Write([]byte(stdout))
		_ = outW.Close()
		_, _ = errW.Write([]byte(stderr))
		_ = errW.Close()
	}()
	return &shortMockProc{outR: outR, errR: errR, inW: inW, err: waitErr}
}

func (p *shortMockProc) Stdin() io.WriteCloser         { return p.inW }
func (p *shortMockProc) Stdout() io.ReadCloser         { return p.outR }
func (p *shortMockProc) Stderr() io.ReadCloser         { return p.errR }
func (p *shortMockProc) PID() int                      { return 99 }
func (p *shortMockProc) ResolvedCWD() string           { return "/tmp" }
func (p *shortMockProc) TempDir() string               { return "/tmp" }
func (p *shortMockProc) Wait() error                   { return p.err }
func (p *shortMockProc) CloseStdin() error             { return p.inW.Close() }
func (p *shortMockProc) Terminate(time.Duration) error { return nil }
func (p *shortMockProc) Kill() error                   { return nil }

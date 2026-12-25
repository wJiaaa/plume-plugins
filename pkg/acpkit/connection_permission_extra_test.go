// connection_permission_extra_test.go 承接规范工具归一化、Elicitation form/url 桥接与 MCP 指纹单测，
// 保持各测试文件严格不超过 650 行。
package acpkit

import (
	"context"
	"strings"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func TestCanonicalToolNormalization(t *testing.T) {
	if got := CanonicalizeToolName("replace_file_content", "edit", true); got != "edit" {
		t.Fatalf("got %q, want edit", got)
	}
	if got := CanonicalizeToolName("Run update_steps", "other", false); got != "todo_write" {
		t.Fatalf("got %q, want todo_write", got)
	}
	if got := CanonicalizeToolName("Run shell command", "execute", false); got != "bash" {
		t.Fatalf("got %q, want bash", got)
	}
	if got := CanonicalizeToolName("mcp:github:search", "other", true); got != "mcp__github__search" {
		t.Fatalf("got %q, want mcp__github__search", got)
	}
	norm := NormalizeToolInput(map[string]any{
		"AbsolutePath":       "/workspace/a.go",
		"CommandLine":        "echo hi \r",
		"Pattern":            "TODO",
		"TargetContent":      "old",
		"ReplacementContent": "new",
	})
	if norm["path"] != "/workspace/a.go" || norm["command"] != "echo hi \r" || norm["pattern"] != "TODO" ||
		norm["old_string"] != "old" || norm["new_string"] != "new" {
		t.Fatalf("unexpected NormalizeToolInput output: %+v", norm)
	}
}

func TestBridgeElicitationFormURLB4AndSubagent(t *testing.T) {
	// 1. Form 模式：保留合法空串 const:""、多选保留伴随 _other、且子代理归属透传到 Question。
	formReq := ElicitationRequest{
		Mode:    ElicitationModeForm,
		Message: "Configure release",
		RequestedSchema: map[string]any{
			"required": []any{"q1", "q2", "q3"},
			"properties": map[string]any{
				"q1": map[string]any{
					"type":  "string",
					"title": "Prefix",
					"oneOf": []any{
						map[string]any{"const": "", "title": "None"},
						map[string]any{"const": "v", "title": "v-prefix"},
					},
				},
				"q2": map[string]any{
					"type":     "array",
					"title":    "Modules",
					"minItems": 2,
					"items":    map[string]any{"enum": []any{"api", "ui", "cli"}},
				},
				"q2_other": map[string]any{"type": "string", "title": "Extra module note"},
				"q3":       map[string]any{"type": "boolean", "title": "Dry run?"},
			},
		},
	}
	subCtx := WithRouteContext(context.Background(), RouteContext{SubagentID: "c1", SubagentLabel: "Release Bot"})
	actor := &fakeTurnActor{
		askQueue: []pluginsdk.AskHumanResult{
			{Outcome: pluginsdk.AskHumanOutcomeAnswered, Answers: []pluginsdk.AskHumanAnswer{{QuestionID: "q1", Selected: []int{0}}}},
			{Outcome: pluginsdk.AskHumanOutcomeAnswered, Answers: []pluginsdk.AskHumanAnswer{{QuestionID: "q1", Selected: []int{0, 1}}}},
			{Outcome: pluginsdk.AskHumanOutcomeAnswered, Answers: []pluginsdk.AskHumanAnswer{{QuestionID: "q1", Selected: []int{0}}}},
			{Outcome: pluginsdk.AskHumanOutcomeAnswered, Answers: []pluginsdk.AskHumanAnswer{{QuestionID: "q1", CustomText: "also docs"}}},
		},
	}
	res := BridgeElicitation(subCtx, actor, formReq)
	if res.Action != "accept" || res.Content["q1"] != "" || res.Content["q3"] != true || res.Content["q2_other"] != "also docs" {
		t.Fatalf("unexpected form elicitation result: %+v", res)
	}
	if len(actor.askReqs) == 0 || len(actor.askReqs[0].Questions) == 0 || !strings.HasPrefix(actor.askReqs[0].Questions[0].Question, "[Subagent: Release Bot]") {
		t.Fatalf("expected subagent prefix on question, got %+v", actor.askReqs)
	}

	// 2. B4 前置校验：必填 integer 填入非数字无法产出合法值时必须 decline 而非发送非法 accept。
	badIntReq := ElicitationRequest{
		Mode: ElicitationModeForm,
		RequestedSchema: map[string]any{
			"required": []any{"retries"},
			"properties": map[string]any{
				"retries": map[string]any{"type": "integer", "title": "Retry count"},
			},
		},
	}
	badActor := &fakeTurnActor{askQueue: []pluginsdk.AskHumanResult{{
		Outcome: pluginsdk.AskHumanOutcomeAnswered,
		Answers: []pluginsdk.AskHumanAnswer{{QuestionID: "q1", CustomText: "not-a-number"}},
	}}}
	if badRes := BridgeElicitation(context.Background(), badActor, badIntReq); badRes.Action != "decline" {
		t.Fatalf("expected decline for invalid required integer, got %+v", badRes)
	}

	// 2b. AskHumanOutcomeExpired 超时必须返回 cancel，绝不可误落为 decline。
	expFormActor := &fakeTurnActor{askQueue: []pluginsdk.AskHumanResult{{Outcome: pluginsdk.AskHumanOutcomeExpired}}}
	if expRes := BridgeElicitation(context.Background(), expFormActor, badIntReq); expRes.Action != "cancel" {
		t.Fatalf("expected cancel for expired form elicitation, got %+v", expRes)
	}
	expFreeActor := &fakeTurnActor{askQueue: []pluginsdk.AskHumanResult{{Outcome: pluginsdk.AskHumanOutcomeExpired}}}
	if expRes := BridgeElicitation(context.Background(), expFreeActor, ElicitationRequest{
		Mode: ElicitationModeForm, Message: "Need confirmation",
	}); expRes.Action != "cancel" {
		t.Fatalf("expected cancel for expired freeform elicitation, got %+v", expRes)
	}
	expURLActor := &fakeTurnActor{askQueue: []pluginsdk.AskHumanResult{{Outcome: pluginsdk.AskHumanOutcomeExpired}}}
	if expRes := BridgeElicitation(context.Background(), expURLActor, ElicitationRequest{
		Mode: ElicitationModeURL, URL: "https://auth.example.test/verify", Message: "Verify",
	}); expRes.Action != "cancel" {
		t.Fatalf("expected cancel for expired URL elicitation, got %+v", expRes)
	}
	expChooserActor := &fakeTurnActor{askQueue: []pluginsdk.AskHumanResult{{Outcome: pluginsdk.AskHumanOutcomeExpired}}}
	expChooserOut := BridgePermission(context.Background(), expChooserActor, PermissionRequest{
		SessionID: "s-exp",
		Options: []PermissionOption{
			{OptionID: "opt-a", Name: "Plan A", Kind: "allow_once"},
			{OptionID: "opt-b", Name: "Plan B", Kind: "allow_once"},
		},
	}, ApprovalBridgeContext{})
	if expChooserOut.Outcome != "cancelled" {
		t.Fatalf("expected cancelled for expired chooser request, got %+v", expChooserOut)
	}

	// 3. URL 模式：HTTPS 渲染可点击 ActionURL，非 HTTPS 降级纯文字且不填 ActionURL。
	httpsActor := &fakeTurnActor{askQueue: []pluginsdk.AskHumanResult{{Outcome: pluginsdk.AskHumanOutcomeAnswered}}}
	urlRes := BridgeElicitation(subCtx, httpsActor, ElicitationRequest{
		Mode:          ElicitationModeURL,
		ElicitationID: "el-1",
		URL:           "https://auth.example.test/verify",
		Message:       "Complete verification",
	})
	if urlRes.Action != "accept" || len(httpsActor.askReqs) != 1 || httpsActor.askReqs[0].ActionURL != "https://auth.example.test/verify" ||
		len(httpsActor.askReqs[0].Questions) == 0 || !strings.HasPrefix(httpsActor.askReqs[0].Questions[0].Question, "[Subagent: Release Bot]") {
		t.Fatalf("unexpected HTTPS URL elicitation: res=%+v reqs=%+v", urlRes, httpsActor.askReqs)
	}

	httpActor := &fakeTurnActor{askQueue: []pluginsdk.AskHumanResult{{Outcome: pluginsdk.AskHumanOutcomeAnswered}}}
	_ = BridgeElicitation(context.Background(), httpActor, ElicitationRequest{
		Mode:          ElicitationModeURL,
		ElicitationID: "el-2",
		URL:           "http://user:secret@insecure.example.test/login",
		Message:       "Sign in",
	})
	if len(httpActor.askReqs) != 1 || httpActor.askReqs[0].ActionURL != "" || len(httpActor.askReqs[0].Questions) == 0 || strings.Contains(httpActor.askReqs[0].Questions[0].Question, "secret") {
		t.Fatalf("non-HTTPS URL must degrade without clickable ActionURL or credentials: %+v", httpActor.askReqs)
	}

	// 4. MCP 零密钥指纹与三档配置校验。
	s1 := []pluginapi.EngineMCPServer{{Name: "docs", URL: "https://docs.local/mcp", Headers: map[string]string{"Authorization": "Bearer secret-a"}}}
	s2 := []pluginapi.EngineMCPServer{{Name: "docs", URL: "https://docs.local/mcp", Headers: map[string]string{"Authorization": "Bearer secret-b"}}}
	if ComputeMCPFingerprint(s1) != ComputeMCPFingerprint(s2) {
		t.Fatal("MCP fingerprint must NOT depend on secret header values")
	}
	built, err := BuildMCPServerConfigs(MCPBuildOptions{WireVersion: 2, SupportsHTTP: true, Servers: s1})
	if err != nil || built.Tier != MCPTierHTTP || len(built.WireServers) != 1 {
		t.Fatalf("unexpected HTTP MCP build: %+v err=%v", built, err)
	}
	if !CanReuseMCPServers(CollectMCPServerKeys(s1), "", CollectMCPServerKeys(append(s1, pluginapi.EngineMCPServer{Name: "new", URL: "https://new.local"})), "") {
		t.Fatal("adding an MCP server should still allow session reuse")
	}
	if CanReuseMCPServers(CollectMCPServerKeys(s1), "", nil, "") {
		t.Fatal("removing an MCP server must disallow session reuse")
	}
}

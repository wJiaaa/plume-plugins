// regression_test.go 覆盖 P0-2、P0-3 与 P1-11 审批字段透传及问答/MCP 表单强校验修复。
package policy

import (
	"context"
	"strings"
	"testing"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func TestApprovalRequestsPopulateAllowAlwaysSubjectAndReason(t *testing.T) {
	router := NewServerRequestRouter()
	var captured []pluginsdk.ApproveRequest
	actor := stubActor{
		approveFn: func(_ context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
			captured = append(captured, req)
			return pluginsdk.ApproveResult{Decision: pluginsdk.ApproveDecisionAlwaysAllow}, nil
		},
	}
	rc := ServerRequestContext{Actor: actor, CWD: "/repo"}

	// 1. 普通命令审批：上报 ApproveOpBash+EnforcementSandboxed，Plume 返回 AlwaysAllow 时仍向 Codex 仅回传单次 accept。
	res1, err := router.HandleRequest(context.Background(), protocol.MethodCommandExecutionRequestApproval, map[string]any{
		"command": "go test ./...",
		"reason":  "运行单测",
	}, protocol.IntRPCID(1), rc)
	if err != nil || res1.(map[string]any)["decision"] != "accept" {
		t.Fatalf("unexpected command approval: %+v err=%v", res1, err)
	}
	// 2. humanCommand：ForceHuman=true 且 AllowAlways=false。
	_, _ = router.HandleRequest(context.Background(), protocol.MethodCommandExecutionRequestApproval, map[string]any{
		"kind":    "humanCommand",
		"command": "deploy.sh",
	}, protocol.IntRPCID(2), rc)
	// 3. 文件修改审批：ApproveOpWrite + PathsComplete=true + DiffPath + Subject + Reason。
	res3, err := router.HandleRequest(context.Background(), protocol.MethodFileChangeRequestApproval, map[string]any{
		"paths":  []any{"main.go"},
		"reason": "更新入口",
	}, protocol.IntRPCID(3), rc)
	if err != nil || res3.(map[string]any)["decision"] != "accept" {
		t.Fatalf("unexpected file change approval: %+v err=%v", res3, err)
	}
	// 4. 扩展权限审批：ApproveOpConfirm，回填单回合 scope="turn"。
	res4, _ := router.HandleRequest(context.Background(), protocol.MethodPermissionsRequestApproval, map[string]any{
		"permissions": map[string]any{"network": map[string]any{"enabled": true}},
		"reason":      "拉取依赖",
	}, protocol.IntRPCID(4), rc)
	if res4.(map[string]any)["scope"] != "turn" {
		t.Fatalf("expected scope=turn (Plume-exclusive AlwaysAllow), got %+v", res4)
	}
	// 5. MCP 工具调用审批：ApproveOpConfirm + _meta=nil。
	res5, _ := router.HandleRequest(context.Background(), protocol.MethodMcpServerElicitationRequest, map[string]any{
		"mode":            "form",
		"serverName":      "github",
		"message":         "Create PR",
		"requestedSchema": map[string]any{"properties": map[string]any{}},
		"_meta":           map[string]any{"codex_approval_kind": "mcp_tool_call", "tool_name": "create_pr", "persist": []any{"session"}},
	}, protocol.IntRPCID(5), rc)
	if res5.(map[string]any)["action"] != "accept" || res5.(map[string]any)["_meta"] != nil {
		t.Fatalf("expected mcp accept with nil _meta, got %+v", res5)
	}

	if len(captured) != 5 {
		t.Fatalf("expected 5 approve requests, got %d", len(captured))
	}
	if captured[0].Op != pluginsdk.ApproveOpBash || !captured[0].AllowAlways || captured[0].Subject == "" || captured[0].Reason == "" {
		t.Fatalf("command approval missing structured fields: %+v", captured[0])
	}
	if !captured[1].ForceHuman || captured[1].AllowAlways {
		t.Fatalf("humanCommand must set ForceHuman=true and AllowAlways=false: %+v", captured[1])
	}
	if captured[2].Op != pluginsdk.ApproveOpWrite || !captured[2].AllowAlways || captured[2].Subject == "" || captured[2].DiffPath != "main.go" || captured[2].Reason == "" {
		t.Fatalf("file change approval incomplete: %+v", captured[2])
	}
	if captured[3].Op != pluginsdk.ApproveOpConfirm || !captured[3].AllowAlways || captured[3].Subject == "" || captured[3].Reason == "" {
		t.Fatalf("permissions approval incomplete: %+v", captured[3])
	}
	if captured[4].Op != pluginsdk.ApproveOpConfirm || !captured[4].AllowAlways || !strings.Contains(captured[4].Subject, "github") || captured[4].Reason == "" {
		t.Fatalf("mcp approval incomplete: %+v", captured[4])
	}
}

func TestRequestUserInputCustomInputAndStructuredAnswers(t *testing.T) {
	router := NewServerRequestRouter()
	var reqs []pluginsdk.AskHumanRequest
	actor := stubActor{
		askHumanFn: func(_ context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
			reqs = append(reqs, req)
			return pluginsdk.AskHumanResult{
				Outcome: pluginsdk.AskHumanOutcomeAnswered,
				Answers: []pluginsdk.AskHumanAnswer{{QuestionID: "q1", Selected: []int{0}, CustomText: "custom-b"}},
			}, nil
		},
	}

	res, err := router.HandleRequest(context.Background(), protocol.MethodToolRequestUserInput, map[string]any{
		"questions": []any{
			map[string]any{"id": "q1", "question": "Pick one", "options": []any{"opt-a", "opt-b"}, "isOther": true},
			map[string]any{"id": "q2", "question": "Free text"},
		},
	}, protocol.IntRPCID(10), ServerRequestContext{Actor: actor})
	if err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 2 || len(reqs[0].Questions) != 1 || len(reqs[1].Questions) != 1 || !reqs[0].Questions[0].AllowCustomInput || !reqs[1].Questions[0].AllowCustomInput {
		t.Fatalf("expected AllowCustomInput=true for isOther and free-text questions: %+v", reqs)
	}
	q1Ans := res.(map[string]any)["answers"].(map[string]any)["q1"].(map[string]any)["answers"].([]string)
	if len(q1Ans) != 2 || q1Ans[0] != "opt-a" || q1Ans[1] != "custom-b" {
		t.Fatalf("expected structured res.Answers preserved, got %+v", q1Ans)
	}
}

func TestMcpURLActionButtonAndFormValidation(t *testing.T) {
	router := NewServerRequestRouter()

	// 1. HTTPS URL 须填充 ActionURL + ActionLabel，非 HTTPS URL 不得填充。
	var urlReqs []pluginsdk.AskHumanRequest
	urlActor := stubActor{
		askHumanFn: func(_ context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
			urlReqs = append(urlReqs, req)
			return pluginsdk.AskHumanResult{
				Outcome: pluginsdk.AskHumanOutcomeAnswered,
				Answers: []pluginsdk.AskHumanAnswer{{QuestionID: "q1", Selected: []int{0}}},
			}, nil
		},
	}
	_, _ = router.HandleRequest(context.Background(), protocol.MethodMcpServerElicitationRequest, map[string]any{
		"mode": "url", "serverName": "oauth", "url": "https://auth.example.com/login",
	}, protocol.IntRPCID(20), ServerRequestContext{Actor: urlActor})
	_, _ = router.HandleRequest(context.Background(), protocol.MethodMcpServerElicitationRequest, map[string]any{
		"mode": "url", "serverName": "oauth", "url": "javascript:alert(1)",
	}, protocol.IntRPCID(21), ServerRequestContext{Actor: urlActor})
	_, _ = router.HandleRequest(context.Background(), protocol.MethodMcpServerElicitationRequest, map[string]any{
		"mode": "url", "serverName": "oauth", "url": "https://user:pass@auth.example.com/login",
	}, protocol.IntRPCID(29), ServerRequestContext{Actor: urlActor})
	if len(urlReqs) != 3 || urlReqs[0].ActionURL != "https://auth.example.com/login" || urlReqs[0].ActionLabel != "打开授权链接" {
		t.Fatalf("expected HTTPS ActionURL and ActionLabel, got %+v", urlReqs[0])
	}
	if urlReqs[1].ActionURL != "" || urlReqs[2].ActionURL != "" {
		t.Fatalf("unsafe URL must not populate ActionURL: non-https=%+v userinfo=%+v", urlReqs[1], urlReqs[2])
	}
	expiredActor := stubActor{
		askHumanFn: func(context.Context, pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
			return pluginsdk.AskHumanResult{Outcome: pluginsdk.AskHumanOutcomeExpired}, nil
		},
	}
	expForm, err := router.HandleRequest(context.Background(), protocol.MethodMcpServerElicitationRequest, map[string]any{
		"mode": "form", "serverName": "demo",
		"requestedSchema": map[string]any{"required": []any{"s"}, "properties": map[string]any{"s": map[string]any{"type": "string"}}},
	}, protocol.IntRPCID(28), ServerRequestContext{Actor: expiredActor})
	if err != nil || expForm.(map[string]any)["action"] != "cancel" {
		t.Fatalf("expired form elicitation must return cancel (not decline), got %+v err=%v", expForm, err)
	}

	// 2. approvalKind=mcp_tool_call 但 properties 非空时，须走表单采集（含 oneOf、enumNames、int64、AllowCustomInput）。
	var formReqs []pluginsdk.AskHumanRequest
	formActor := stubActor{
		askHumanFn: func(_ context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
			formReqs = append(formReqs, req)
			q := ""
			if len(req.Questions) > 0 {
				q = req.Questions[0].Question
			}
			switch {
			case strings.Contains(q, "env"):
				return pluginsdk.AskHumanResult{
					Outcome: pluginsdk.AskHumanOutcomeAnswered,
					Answers: []pluginsdk.AskHumanAnswer{{QuestionID: "q1", Selected: []int{0}}},
				}, nil
			case strings.Contains(q, "region"):
				return pluginsdk.AskHumanResult{
					Outcome: pluginsdk.AskHumanOutcomeAnswered,
					Answers: []pluginsdk.AskHumanAnswer{{QuestionID: "q1", Selected: []int{0}}},
				}, nil
			case strings.Contains(q, "retries"):
				return pluginsdk.AskHumanResult{
					Outcome: pluginsdk.AskHumanOutcomeAnswered,
					Answers: []pluginsdk.AskHumanAnswer{{QuestionID: "q1", CustomText: "42"}},
				}, nil
			default:
				return pluginsdk.AskHumanResult{
					Outcome: pluginsdk.AskHumanOutcomeAnswered,
					Answers: []pluginsdk.AskHumanAnswer{{QuestionID: "q1", CustomText: "hello"}},
				}, nil
			}
		},
	}
	formRes, err := router.HandleRequest(context.Background(), protocol.MethodMcpServerElicitationRequest, map[string]any{
		"mode":       "form",
		"serverName": "deploy",
		"_meta":      map[string]any{"codex_approval_kind": "mcp_tool_call"},
		"requestedSchema": map[string]any{
			"type":     "object",
			"required": []any{"env", "note", "region", "retries"},
			"properties": map[string]any{
				"env": map[string]any{
					"type": "string",
					"oneOf": []any{
						map[string]any{"const": "prod", "title": "Production"},
						map[string]any{"const": "staging", "title": "Staging"},
					},
				},
				"region": map[string]any{
					"type":      "string",
					"enum":      []any{"us-east-1", "eu-west-1"},
					"enumNames": []any{"US East", "EU West"},
				},
				"retries": map[string]any{"type": "integer"},
				"note":    map[string]any{"type": "string"},
			},
		},
	}, protocol.IntRPCID(22), ServerRequestContext{Actor: formActor})
	if err != nil {
		t.Fatal(err)
	}
	fm := formRes.(map[string]any)
	content, _ := fm["content"].(map[string]any)
	if fm["action"] != "accept" || content["env"] != "prod" || content["region"] != "us-east-1" || content["retries"] != int64(42) || content["note"] != "hello" {
		t.Fatalf("unexpected form result: %#v", fm)
	}
	// note 与 retries 无 enum/oneOf，须开启 AllowCustomInput=true。
	for _, r := range formReqs {
		if len(r.Questions) > 0 && (strings.Contains(r.Questions[0].Question, "note") || strings.Contains(r.Questions[0].Question, "retries")) && !r.Questions[0].AllowCustomInput {
			t.Fatalf("expected AllowCustomInput=true for free-text/integer field: %+v", r)
		}
	}

	// 3. 必填空白 string、小数 integer 与非法 enum 值均须严格拒绝（fail-closed cancel）。
	badCases := []struct {
		name   string
		schema map[string]any
		ans    string
	}{
		{
			name:   "blank required string",
			schema: map[string]any{"required": []any{"s"}, "properties": map[string]any{"s": map[string]any{"type": "string"}}},
			ans:    "   ",
		},
		{
			name:   "fractional integer",
			schema: map[string]any{"required": []any{"n"}, "properties": map[string]any{"n": map[string]any{"type": "integer"}}},
			ans:    "3.5",
		},
		{
			name:   "invalid enum value",
			schema: map[string]any{"required": []any{"e"}, "properties": map[string]any{"e": map[string]any{"type": "string", "enum": []any{"a", "b"}}}},
			ans:    "evil",
		},
	}
	for i, tc := range badCases {
		badActor := stubActor{
			askHumanFn: func(context.Context, pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
				return pluginsdk.AskHumanResult{
					Outcome: pluginsdk.AskHumanOutcomeAnswered,
					Answers: []pluginsdk.AskHumanAnswer{{QuestionID: "q1", CustomText: tc.ans}},
				}, nil
			},
		}
		got, err := router.HandleRequest(context.Background(), protocol.MethodMcpServerElicitationRequest, map[string]any{
			"mode": "form", "serverName": "demo", "requestedSchema": tc.schema,
		}, protocol.IntRPCID(int64(30+i)), ServerRequestContext{Actor: badActor})
		if err != nil || got.(map[string]any)["action"] != "cancel" {
			t.Fatalf("%s: expected fail-closed cancel, got %+v err=%v", tc.name, got, err)
		}
	}
}

// elicitation_test.go 验证 elicitation 表单 Schema 解析、url 模式 HTTPS 安全链接校验、
// 认证期请求作用域/会话作用域路由以及 elicitation/complete 并发唤醒。
package acpkit

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBuildURLElicitationPromptValidateAskHumanAction(t *testing.T) {
	// 1. 合法无凭证 HTTPS 链接渲染可点击动作。
	okPrompt := BuildURLElicitationPrompt(ElicitationRequest{
		Mode:          ElicitationModeURL,
		ElicitationID: "el-https",
		URL:           "https://accounts.example.com/oauth/authorize?state=abc",
		Message:       "Sign in to continue",
	}, "Open browser")
	if !okPrompt.HasClickableAction || okPrompt.ActionURL != "https://accounts.example.com/oauth/authorize?state=abc" || okPrompt.ActionLabel != "Open browser" {
		t.Fatalf("valid HTTPS URL must produce clickable action: %+v", okPrompt)
	}

	// 2. 非 HTTPS / 危险 scheme / 携带 userinfo 凭证的 URL 必须降级为非可点击纯文字指引且剥离凭证。
	badCases := []struct {
		name      string
		rawURL    string
		forbidden string
	}{
		{"plain_http", "http://example.com/login", ""},
		{"javascript_scheme", "javascript:alert(1)", ""},
		{"file_scheme", "file:///etc/passwd", ""},
		{"https_with_userinfo", "https://alice:topsecret@example.com/oauth", "topsecret"},
	}
	for _, tc := range badCases {
		p := BuildURLElicitationPrompt(ElicitationRequest{
			Mode:          ElicitationModeURL,
			ElicitationID: "el-" + tc.name,
			URL:           tc.rawURL,
			Message:       "Verify account",
		}, "")
		if p.HasClickableAction || p.ActionURL != "" || p.ActionLabel != "" {
			t.Fatalf("case %s: unsafe URL must NOT produce clickable action: %+v", tc.name, p)
		}
		if !strings.Contains(p.Question, "Manual step required") {
			t.Fatalf("case %s: expected explicit manual guidance in Question: %q", tc.name, p.Question)
		}
		if tc.forbidden != "" && strings.Contains(p.Question, tc.forbidden) {
			t.Fatalf("case %s: credentials leaked into fallback guidance: %q", tc.name, p.Question)
		}
	}
}

func TestElicitationRouterRequestScopeSessionScopeAndComplete(t *testing.T) {
	router := NewElicitationRouter()

	var routeHit string
	unbindReq := router.BindRequestScope("req-auth-1", func(_ context.Context, req ElicitationRequest) ElicitationResult {
		routeHit = "request:" + req.RequestID
		return ElicitationResult{Action: "accept"}
	})
	unbindSess := router.BindSessionScope("sess-1", func(_ context.Context, req ElicitationRequest) ElicitationResult {
		routeHit = "session:" + req.SessionID
		return ElicitationResult{Action: "accept"}
	})
	router.SetFallbackHandler(func(_ context.Context, _ ElicitationRequest) ElicitationResult {
		routeHit = "fallback"
		return ElicitationResult{Action: "decline"}
	})

	// 1. 认证期请求作用域优先命中 requestId（无 sessionId）。
	resAuth := router.Dispatch(context.Background(), ElicitationRequest{
		Mode:      ElicitationModeURL,
		RequestID: "req-auth-1",
		URL:       "https://auth.example.com/device",
		Message:   "Authenticate",
	})
	if resAuth.Action != "accept" || routeHit != "request:req-auth-1" {
		t.Fatalf("request-scoped routing failed: res=%+v hit=%q", resAuth, routeHit)
	}

	// 2. 会话作用域命中 sessionId。
	resSess := router.Dispatch(context.Background(), ElicitationRequest{
		Mode:      ElicitationModeForm,
		SessionID: "sess-1",
		Message:   "Pick option",
	})
	if resSess.Action != "accept" || routeHit != "session:sess-1" {
		t.Fatalf("session-scoped routing failed: res=%+v hit=%q", resSess, routeHit)
	}

	// 3. 解绑后退回 fallback。
	unbindReq()
	unbindSess()
	resFallback := router.Dispatch(context.Background(), ElicitationRequest{
		Mode:      ElicitationModeForm,
		RequestID: "req-auth-1",
		Message:   "After unbind",
	})
	if resFallback.Action != "decline" || routeHit != "fallback" {
		t.Fatalf("expected fallback after unbind: res=%+v hit=%q", resFallback, routeHit)
	}

	// 4. 在途 url 征询被并发 elicitation/complete 唤醒后归一化为 accept。
	started := make(chan struct{})
	router.BindRequestScope("req-url-wait", func(ctx context.Context, _ ElicitationRequest) ElicitationResult {
		close(started)
		<-ctx.Done()
		return ElicitationResult{Action: "cancel"}
	})

	var wg sync.WaitGroup
	var waitRes ElicitationResult
	wg.Add(1)
	go func() {
		defer wg.Done()
		waitRes = router.Dispatch(context.Background(), ElicitationRequest{
			Mode:          ElicitationModeURL,
			RequestID:     "req-url-wait",
			ElicitationID: "el-wait-1",
			URL:           "https://auth.example.com/wait",
			Message:       "Waiting for OAuth callback",
		})
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("url elicitation handler did not start")
	}
	if !router.HandleComplete(ElicitationCompleteNotification{ElicitationID: "el-wait-1"}) {
		t.Fatal("HandleComplete must report active match for in-flight elicitation")
	}
	wg.Wait()
	if waitRes.Action != "accept" || !router.IsCompleted("el-wait-1") || router.ActivePendingCount() != 0 {
		t.Fatalf("completed url elicitation mismatch: res=%+v completed=%v pending=%d", waitRes, router.IsCompleted("el-wait-1"), router.ActivePendingCount())
	}

	// 5. 早于 Dispatch 到达的 elicitation/complete 同样生效，避免竞态丢通知。
	router.HandleComplete(ElicitationCompleteNotification{ElicitationID: "el-early-1"})
	resEarly := router.Dispatch(context.Background(), ElicitationRequest{
		Mode:          ElicitationModeURL,
		ElicitationID: "el-early-1",
		URL:           "https://auth.example.com/early",
		Message:       "Early complete",
	})
	if resEarly.Action != "accept" {
		t.Fatalf("early completed elicitation must return accept, got %+v", resEarly)
	}
}

func TestParseElicitationQuestionsAndBuildContent(t *testing.T) {
	req := ElicitationRequest{
		Mode:    ElicitationModeForm,
		Message: "The agent has 3 questions.",
		RequestedSchema: map[string]any{
			"required": []any{"q10"},
			"properties": map[string]any{
				"q10": map[string]any{
					"type":  "boolean",
					"title": "Enable strict mode?",
				},
				"q2": map[string]any{
					"type":  "string",
					"title": "Select target",
					"oneOf": []any{
						map[string]any{"const": "staging", "title": "Staging Env"},
						map[string]any{"const": "prod", "title": "Production Env"},
					},
				},
				"q2_other": map[string]any{
					"type": "string",
				},
				"q3": map[string]any{
					"type":     "array",
					"title":    "Pick tags",
					"minItems": 1,
					"maxItems": 2,
					"items":    map[string]any{"enum": []any{"go", "rust", "ts"}},
				},
				"q3_other": map[string]any{
					"type":  "string",
					"title": "Extra note",
				},
			},
		},
	}
	qs := ParseElicitationQuestions(req)
	// q2（可选单选 string）折叠 q2_other；q3（多选 array）保留独立 q3_other！
	if len(qs) != 4 || qs[0].ID != "q2" || !qs[0].AllowOther || qs[0].OtherKey != "q2_other" || qs[1].ID != "q3" || qs[1].OtherKey != "" || qs[2].ID != "q10" || qs[3].ID != "q3_other" {
		t.Fatalf("ParseElicitationQuestions mismatch: %+v", qs)
	}
	content := BuildElicitationContent(qs, map[string]ElicitationAnswer{
		"q2":       {Choice: "Staging Env", Custom: "custom-note"},
		"q3":       {Choices: []string{"go", "rust"}},
		"q10":      {Choice: "yes"},
		"q3_other": {Custom: "keep-independent"},
	})
	if content["q2"] != "staging" || content["q2_other"] != "custom-note" || content["q10"] != true || content["q3_other"] != "keep-independent" {
		t.Fatalf("BuildElicitationContent mismatch: %+v", content)
	}
	if !ValidateElicitationContent(qs, content) {
		t.Fatalf("expected valid elicitation content: %+v", content)
	}
	delete(content, "q10")
	if ValidateElicitationContent(qs, content) {
		t.Fatal("ValidateElicitationContent must reject missing required field")
	}
	content["q10"] = true
	content["q3"] = []string{"go", "rust", "ts"}
	if ValidateElicitationContent(qs, content) {
		t.Fatal("ValidateElicitationContent must reject array exceeding maxItems")
	}
}

func TestElicitationEmptyStringValueAndDuplicateLabelDisambiguation(t *testing.T) {
	req := ElicitationRequest{
		Mode: ElicitationModeForm,
		RequestedSchema: map[string]any{
			"required": []any{"q1"},
			"properties": map[string]any{
				"q1": map[string]any{
					"type":  "string",
					"title": "Optional prefix",
					"oneOf": []any{
						map[string]any{"const": "", "title": "None"},
						map[string]any{"const": "v1", "title": "SameLabel"},
						map[string]any{"const": "v2", "title": "SameLabel"},
					},
				},
			},
		},
	}
	qs := ParseElicitationQuestions(req)
	if len(qs) != 1 || len(qs[0].OptionItems) != 3 {
		t.Fatalf("unexpected parsed options: %+v", qs)
	}
	if qs[0].OptionItems[0].Value != "" || qs[0].OptionItems[0].Label != "None" {
		t.Fatalf("empty string option corrupted: %+v", qs[0].OptionItems[0])
	}
	if qs[0].OptionItems[1].Label != `"v1"` || qs[0].OptionItems[2].Label != `"v2"` {
		t.Fatalf("duplicate labels not disambiguated: %+v", qs[0].OptionItems)
	}
	content := BuildElicitationContent(qs, map[string]ElicitationAnswer{"q1": {Choice: "None"}})
	val, ok := content["q1"]
	if !ok || val != "" {
		t.Fatalf("expected explicit empty string value in content, got %+v", content)
	}
	if !ValidateElicitationContent(qs, content) {
		t.Fatalf("explicit empty string enum choice must pass ValidateElicitationContent: %+v", content)
	}

	// 4. 空 Choice + 非空 Custom 绝不被 {const: ""} 选项吞掉，且空回答不误写 ""。
	customContent := BuildElicitationContent(qs, map[string]ElicitationAnswer{"q1": {Custom: "custom-val"}})
	if customContent["q1"] != "custom-val" {
		t.Fatalf("empty Choice must not swallow Custom value: %+v", customContent)
	}
	emptyAns := BuildElicitationContent(qs, map[string]ElicitationAnswer{"q1": {}})
	if _, exists := emptyAns["q1"]; exists {
		t.Fatalf("empty ElicitationAnswer must not synthesize empty-string choice: %+v", emptyAns)
	}

	// 5. MinLength 必须按 UTF-8 rune 计数（minLength: 3 拒绝 "你好"、放行 "你好呀"）。
	minQs := ParseElicitationQuestions(ElicitationRequest{
		Mode: ElicitationModeForm,
		RequestedSchema: map[string]any{
			"required": []any{"q1"},
			"properties": map[string]any{
				"q1": map[string]any{"type": "string", "minLength": 3},
			},
		},
	})
	if ValidateElicitationContent(minQs, map[string]any{"q1": "你好"}) {
		t.Fatal("MinLength must count runes, not UTF-8 bytes")
	}
	if !ValidateElicitationContent(minQs, map[string]any{"q1": "你好呀"}) {
		t.Fatal("3-rune string must satisfy minLength=3")
	}
}

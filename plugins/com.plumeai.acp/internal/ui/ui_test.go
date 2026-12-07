package ui

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/quota"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func assertValidDocument(t *testing.T, doc uischema.Document) []byte {
	t.Helper()
	if err := doc.Validate(); err != nil {
		t.Fatalf("doc.Validate() failed: %v", err)
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal doc failed: %v", err)
	}
	if len(raw) > uischema.MaxDocumentBytes {
		t.Fatalf("document exceeds 64 KiB: %d", len(raw))
	}
	if _, err := uischema.DecodeDocument(raw); err != nil {
		t.Fatalf("uischema.DecodeDocument failed: %v", err)
	}
	return raw
}

func TestBuildRailMeterDocumentStates(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	hidden := BuildRailMeterDocument(RailMeterInput{Now: now})
	if !hidden.Hidden {
		t.Fatal("expected hidden rail meter when CLI unavailable and no prior meter")
	}
	assertValidDocument(t, hidden.Document)

	ready := BuildRailMeterDocument(RailMeterInput{ReadyForManualQuery: true, Now: now})
	if ready.Hidden {
		t.Fatal("expected visible manual-query rail meter when CLI ready")
	}
	assertValidDocument(t, ready.Document)

	active := BuildRailMeterDocument(RailMeterInput{
		ReadyForManualQuery: true,
		Now:                 now,
		Snapshot: &quota.UsageSnapshot{
			FetchedAtMs: now.UnixMilli(),
			Windows: []quota.UsageWindow{
				{ID: "w1", Label: "5 小时配额", Group: "Gemini", RemainingPercent: 72, WindowHours: 5, ResetAt: now.Add(2 * time.Hour).Format(time.RFC3339)},
				{ID: "w2", Label: "每周配额", Group: "Gemini", RemainingPercent: 18, WindowHours: 168, ResetAt: now.Add(48 * time.Hour).Format(time.RFC3339)},
				{ID: "w3", Label: "每周配额", Group: "Claude", RemainingPercent: 85, WindowHours: 168},
			},
		},
	})
	assertValidDocument(t, active.Document)
	if err := uischema.ValidateAction(active.Document, uischema.ActionEvent{
		DocumentID: active.Document.ID,
		Slot:       active.Document.Slot,
		Revision:   1,
		ActionID:   RailMeterRefreshActionID,
		Values:     map[string]json.RawMessage{},
	}); err != nil {
		t.Fatalf("rail_meter refresh action validation failed: %v", err)
	}

	broken := BuildRailMeterDocument(RailMeterInput{CircuitBroken: true, CircuitReason: "tripped", Now: now})
	assertValidDocument(t, broken.Document)

	// 英文上游字段应自动本地化为中文，且重置提示不重复窗口名与百分比。
	localized := BuildRailMeterDocument(RailMeterInput{
		ReadyForManualQuery: true,
		Now:                 now,
		Snapshot: &quota.UsageSnapshot{
			FetchedAtMs: now.UnixMilli(),
			Windows: []quota.UsageWindow{
				{ID: "w1", Label: "Weekly Limit Remaining", Group: "Gemini models", RemainingPercent: 64, WindowHours: 168, ResetAt: now.Add(5*24*time.Hour + 17*time.Hour).Format(time.RFC3339)},
				{ID: "w2", Label: "Five Hour Limit Remaining", Group: "Gemini models", RemainingPercent: 95, WindowHours: 5, ResetAt: now.Add(90 * time.Minute).Format(time.RFC3339)},
				{ID: "w3", Label: "Weekly Limit Remaining", Group: "Claude and GPT models", RemainingPercent: 100, WindowHours: 168},
			},
		},
	})
	assertValidDocument(t, localized.Document)
	if len(localized.Document.Nodes) < 3 {
		t.Fatalf("expected >=3 nodes, got %d", len(localized.Document.Nodes))
	}
	if localized.Document.Nodes[0].Label != "每周配额" || localized.Document.Nodes[0].Tooltip != "约 5 天 17 小时后重置" {
		t.Fatalf("unexpected weekly localized node: %+v", localized.Document.Nodes[0])
	}
	if localized.Document.Nodes[1].Label != "5 小时配额" || localized.Document.Nodes[1].Tooltip != "约 1 小时 30 分钟后重置" {
		t.Fatalf("unexpected 5h localized node: %+v", localized.Document.Nodes[1])
	}
	if localized.Document.Nodes[2].Key != "Claude / GPT 模型" {
		t.Fatalf("unexpected secondary group label: %+v", localized.Document.Nodes[2])
	}

	// 英文界面下应输出完整英文浮层标签与倒计时。
	enMeter := BuildRailMeterDocument(RailMeterInput{
		Locale:              "en",
		ReadyForManualQuery: true,
		Now:                 now,
		Snapshot: &quota.UsageSnapshot{
			FetchedAtMs: now.UnixMilli(),
			Windows: []quota.UsageWindow{
				{ID: "w1", Label: "Weekly Limit Remaining", Group: "Gemini models", RemainingPercent: 64, WindowHours: 168, ResetAt: now.Add(5*24*time.Hour + 17*time.Hour).Format(time.RFC3339)},
				{ID: "w2", Label: "Five Hour Limit Remaining", Group: "Gemini models", RemainingPercent: 95, WindowHours: 5, ResetAt: now.Add(90 * time.Minute).Format(time.RFC3339)},
				{ID: "w3", Label: "Weekly Limit Remaining", Group: "Claude and GPT models", RemainingPercent: 100, WindowHours: 168},
			},
		},
	})
	assertValidDocument(t, enMeter.Document)
	if enMeter.Document.Nodes[0].Label != "Weekly limit" || enMeter.Document.Nodes[0].Tooltip != "Resets in 5d 17h" {
		t.Fatalf("unexpected English weekly node: %+v", enMeter.Document.Nodes[0])
	}
	if enMeter.Document.Nodes[1].Label != "5-hour limit" || enMeter.Document.Nodes[1].Tooltip != "Resets in 1h 30m" {
		t.Fatalf("unexpected English 5h node: %+v", enMeter.Document.Nodes[1])
	}
	if enMeter.Document.Nodes[2].Key != "Claude / GPT models" || enMeter.Document.Nodes[2].Value != "100% left" {
		t.Fatalf("unexpected English secondary group node: %+v", enMeter.Document.Nodes[2])
	}
}

func TestBuildNativeSettingsDocumentAndActions(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	models := make([]antigravity.DiscoveredModel, 0, 22)
	for i := 0; i < 22; i++ {
		models = append(models, antigravity.DiscoveredModel{
			ID:              fmt.Sprintf("model-%02d", i),
			Name:            fmt.Sprintf("Model %02d", i),
			ThinkingOptions: []string{"low", "medium", "high"},
			ContextWindow:   200000,
		})
	}

	doc := BuildNativeSettingsDocument(NativeSettingsState{
		CLI: antigravity.VersionCheckResult{
			Found:       true,
			Path:        "/usr/local/bin/agy",
			Version:     "1.6.2",
			Supported:   true,
			Platform:    "darwin",
			Fingerprint: "abcdef0123456789abcdef",
			SSHEnvVar:   "SSH_CONNECTION",
		},
		SSHWarning:     "SSH 远程登录隔离提示",
		AuthWarning:    "需要登录",
		ActiveProfiles: 2,
		ActiveTurns:    1,
		UsageSnapshot: &quota.UsageSnapshot{
			FetchedAtMs: now.UnixMilli(),
			Windows: []quota.UsageWindow{
				{ID: "5h", Label: "5 小时配额", RemainingPercent: 55, WindowHours: 5},
				{ID: "7d", Label: "每周配额", RemainingPercent: 8, WindowHours: 168},
			},
		},
		Models:          models,
		Commands:        []acp.SlashCommand{{Name: "plan"}, {Name: "compact"}},
		ModelsFromCache: true,
		Form: SettingsFormValues{
			OverridePath:      "/opt/agy/bin/agy",
			SandboxMode:       "workspace-write",
			PermissionPolicy:  "follow",
			ExtraBlockedRoots: "/Users/me/.secrets\n/etc/vault",
		},
		FormError: "模拟内联校验错误",
		Now:       now,
	})
	assertValidDocument(t, doc)

	// 校验 4 个按钮动作均通过 uischema.ValidateAction 强校验。
	formVals := map[string]json.RawMessage{
		FieldOverridePath:      json.RawMessage(`"/opt/agy/bin/agy"`),
		FieldSandboxMode:       json.RawMessage(`"workspace-write"`),
		FieldPermissionPolicy:  json.RawMessage(`"auto"`),
		FieldAutoTitleMode:     json.RawMessage(`"dedicated"`),
		FieldExtraBlockedRoots: json.RawMessage(`"/Users/me/.secrets"`),
	}
	for _, actID := range []string{ActionRecheck, ActionQueryUsage, ActionRefreshModels, ActionSaveSettings} {
		ev := uischema.ActionEvent{
			DocumentID: doc.ID,
			Slot:       doc.Slot,
			Revision:   1,
			ActionID:   actID,
			Values:     formVals,
		}
		if err := uischema.ValidateAction(doc, ev); err != nil {
			t.Fatalf("ValidateAction(%q) failed: %v", actID, err)
		}
	}
}

func TestBuildNativeSettingsDocumentDashboardContract(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	// 1. 正常状态：无顶层 Badge，顶部恰有 3 个 KPI、零常驻告警、Align=end 快捷操作，及 3 个标准 Tab。
	normalDoc := BuildNativeSettingsDocument(NativeSettingsState{
		CLI: antigravity.VersionCheckResult{
			Found:       true,
			Path:        "/usr/local/bin/agy",
			Version:     "1.6.2",
			Supported:   true,
			Platform:    "darwin",
			Fingerprint: "abcdef0123456789",
		},
		ActiveProfiles: 1,
		ActiveTurns:    0,
		UsageSnapshot: &quota.UsageSnapshot{
			FetchedAtMs: now.UnixMilli(),
			Windows: []quota.UsageWindow{
				{ID: "5h", Label: "5 小时配额", Group: "Gemini", RemainingPercent: 84, WindowHours: 5},
			},
		},
		Models: []antigravity.DiscoveredModel{
			{ID: "gemini-3-pro", Name: "Gemini 3 Pro", ThinkingOptions: []string{"low", "high"}, ContextWindow: 1000000},
		},
		Form: SettingsFormValues{
			SandboxMode:      "read-only",
			PermissionPolicy: "auto",
		},
		Now: now,
	})
	assertValidDocument(t, normalDoc)
	if normalDoc.Badge != "" {
		t.Fatalf("expected empty top-level Badge, got %q", normalDoc.Badge)
	}

	var (
		tabs             []string
		preambleKVs      []uischema.Node
		preambleCallouts int
		preambleEndRow   bool
		seenFirstTab     bool
		sandboxNode      *uischema.Node
		policyNode       *uischema.Node
		autoTitleNode    *uischema.Node
	)
	for i := range normalDoc.Nodes {
		n := normalDoc.Nodes[i]
		if n.Kind == uischema.NodeDivider && n.Label != "" {
			seenFirstTab = true
			tabs = append(tabs, n.Label)
			continue
		}
		if !seenFirstTab {
			switch n.Kind {
			case uischema.NodeKV:
				preambleKVs = append(preambleKVs, n)
			case uischema.NodeCallout:
				preambleCallouts++
			case uischema.NodeRow:
				if n.Align == "end" && len(n.Children) == 1 && n.Children[0].ID == ActionRecheck {
					preambleEndRow = true
				}
			}
		}
		if n.ID == FieldSandboxMode {
			cp := n
			sandboxNode = &cp
		}
		if n.ID == FieldPermissionPolicy {
			cp := n
			policyNode = &cp
		}
		if n.ID == FieldAutoTitleMode {
			cp := n
			autoTitleNode = &cp
		}
	}
	if len(preambleKVs) != 3 {
		t.Fatalf("expected 3 preamble KPI KVs, got %d", len(preambleKVs))
	}
	if preambleKVs[0].Value != "v1.6.2" || preambleKVs[1].Value != "Gemini 剩 84%" || preambleKVs[2].Value != "1" {
		t.Fatalf("unexpected KPI values: %+v", preambleKVs)
	}
	if preambleCallouts != 0 {
		t.Fatalf("expected 0 preamble callouts in normal state, got %d", preambleCallouts)
	}
	if !preambleEndRow {
		t.Fatal("expected preamble quick action row with Align=end and ActionRecheck")
	}
	wantTabs := []string{"偏好与安全", "配额与模型", "运行诊断"}
	if strings.Join(tabs, "|") != strings.Join(wantTabs, "|") {
		t.Fatalf("unexpected tabs: got %v, want %v", tabs, wantTabs)
	}
	if sandboxNode == nil || !strings.Contains(sandboxNode.Tooltip, "仅允许读取") {
		t.Fatalf("expected dynamic read-only tooltip on sandbox select, got %+v", sandboxNode)
	}
	if policyNode == nil || !strings.Contains(policyNode.Tooltip, "安全读写自动放行") {
		t.Fatalf("expected dynamic auto tooltip on policy select, got %+v", policyNode)
	}
	if autoTitleNode == nil || autoTitleNode.Value != "native_only" || !strings.Contains(autoTitleNode.Tooltip, "不另起 agy 并发进程") {
		t.Fatalf("expected default native_only select for auto_title_mode, got %+v", autoTitleNode)
	}

	// 验证英文 locale 与 dedicated 选项合法性。
	enDoc := BuildNativeSettingsDocument(NativeSettingsState{
		Locale: "en",
		Form:   SettingsFormValues{AutoTitleMode: "dedicated"},
		Now:    now,
	})
	assertValidDocument(t, enDoc)

	// 2. 告警状态：验证鉴权提示自动附带反引号命令，熔断态 KPI 正确展示。
	alertDoc := BuildNativeSettingsDocument(NativeSettingsState{
		CLI: antigravity.VersionCheckResult{
			Found:     true,
			Path:      "/usr/local/bin/agy",
			Version:   "1.6.2",
			Supported: true,
		},
		AuthWarning:      "需要重新登录",
		UsageCircuitOpen: true,
		UsageCircuitMsg:  "熔断保护已触发",
		Now:              now,
	})
	rawAlert := assertValidDocument(t, alertDoc)
	if !strings.Contains(string(rawAlert), "`"+antigravity.AgyLoginCommand+"`") {
		t.Fatalf("expected backtick-wrapped login command in alert doc")
	}
}

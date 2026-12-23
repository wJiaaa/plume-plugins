// manifest_parity_test.go 验证磁盘 manifest.json 与 Go 后端清单定义、版本号、TSX 槽位及 brief.state RPC 严格一致。
package review

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestManifestJSONMatchesCodeAndValidates(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	diskM, err := pluginapi.ParseManifest(raw)
	if err != nil {
		t.Fatalf("ParseManifest(manifest.json) failed: %v", err)
	}

	_, codeM := NewServer(pluginapi.Identity{}, nil)
	if diskM.ID != codeM.ID || diskM.ID != PluginID {
		t.Fatalf("manifest id mismatch: disk=%q code=%q const=%q", diskM.ID, codeM.ID, PluginID)
	}
	if diskM.Version != codeM.Version || diskM.Version != PluginVersion {
		t.Fatalf("manifest version mismatch: disk=%q code=%q const=%q", diskM.Version, codeM.Version, PluginVersion)
	}
	if diskM.API != codeM.API {
		t.Fatalf("manifest API range mismatch: disk=%+v code=%+v", diskM.API, codeM.API)
	}
	if len(diskM.Capabilities) != len(codeM.Capabilities) {
		t.Fatalf("capabilities count mismatch: disk=%d code=%d", len(diskM.Capabilities), len(codeM.Capabilities))
	}
	if len(diskM.UISlots) != len(codeM.UISlots) {
		t.Fatalf("uiSlots count mismatch: disk=%d code=%d", len(diskM.UISlots), len(codeM.UISlots))
	}
	var foundTSXCard, foundToolLine bool
	for _, sl := range diskM.UISlots {
		if sl.Kind == pluginapi.UISlotToolCard && sl.ID == toolCardSlotID &&
			sl.Presentation == pluginapi.PresentationTSX && sl.Entry == toolCardEntry {
			foundTSXCard = true
		}
		if sl.Kind == pluginapi.UISlotToolLine && sl.ID == toolLineSlotID && len(sl.ToolLine) > 0 {
			foundToolLine = true
		}
	}
	if !foundTSXCard {
		t.Fatalf("manifest.json missing TSX tool_card slot %s -> %s: %+v", toolCardSlotID, toolCardEntry, diskM.UISlots)
	}
	if !foundToolLine {
		t.Fatalf("manifest.json missing tool_line slot %s: %+v", toolLineSlotID, diskM.UISlots)
	}
}

func TestBriefStateRPCReturnsCachedDetails(t *testing.T) {
	srv, _ := NewServer(pluginapi.Identity{ID: PluginID, Version: PluginVersion, API: PluginAPIRange}, nil)
	h := plugintest.New(t, srv,
		plugintest.WithCapabilities(allReviewCaps...),
		plugintest.WithSessions(pluginsdk.SessionSummary{ID: "s-rpc", IsTopLevel: true}),
	)

	emptyRes, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "ext:com.plumeai.review:review-brief-card:c1",
		Method:    briefStateRPCMethod,
		SessionID: "s-rpc",
		Args:      json.RawMessage(`{"sessionId":"s-rpc","callId":"c1"}`),
	})
	if err != nil {
		t.Fatalf("brief.state before write failed: %v", err)
	}
	var emptyOut struct {
		Found bool `json:"found"`
	}
	if err := json.Unmarshal(emptyRes.Result, &emptyOut); err != nil || emptyOut.Found {
		t.Fatalf("expected found=false before brief write, got %s err=%v", string(emptyRes.Result), err)
	}

	out, err := h.CallToolContext(context.Background(), pluginapi.ToolCall{
		CallID:    "c1",
		Tool:      BriefToolName,
		SessionID: "s-rpc",
		Input:     json.RawMessage(`{"background":"verify rpc hydration","implementation":"added brief.state","files":["a.go"]}`),
	})
	if err != nil || out.Result.IsError {
		t.Fatalf("CallTool(review_brief) failed: out=%+v err=%v", out, err)
	}

	gotRes, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "ext:com.plumeai.review:review-brief-card:c1",
		Method:    briefStateRPCMethod,
		SessionID: "s-rpc",
		Args:      json.RawMessage(`{"sessionId":"s-rpc","callId":"c1"}`),
	})
	if err != nil {
		t.Fatalf("brief.state after write failed: %v", err)
	}
	var gotOut struct {
		Found   bool          `json:"found"`
		Details *BriefDetails `json:"details"`
	}
	if err := json.Unmarshal(gotRes.Result, &gotOut); err != nil || !gotOut.Found || gotOut.Details == nil {
		t.Fatalf("expected cached brief details, got %s err=%v", string(gotRes.Result), err)
	}
	if gotOut.Details.CallID != "c1" || gotOut.Details.Background != "verify rpc hydration" || gotOut.Details.FileCount != 1 {
		t.Fatalf("unexpected brief.state payload: %+v", gotOut.Details)
	}

	// 不匹配的 callId 不得串读另一条工具调用的简报缓存。
	missRes, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "ext:com.plumeai.review:review-brief-card:c-other",
		Method:    briefStateRPCMethod,
		SessionID: "s-rpc",
		Args:      json.RawMessage(`{"sessionId":"s-rpc","callId":"c-other"}`),
	})
	if err != nil {
		t.Fatalf("brief.state mismatch callId failed: %v", err)
	}
	var missOut struct {
		Found bool `json:"found"`
	}
	if err := json.Unmarshal(missRes.Result, &missOut); err != nil || missOut.Found {
		t.Fatalf("mismatched callId must not return cached brief: %s err=%v", string(missRes.Result), err)
	}
}

// server_test.go 基于 pkg/pluginsdk/plugintest 对 com.plumeai.gallery 全部私有 RPC、
// 清单契约、血缘拓扑树、多父槽道布局、动作路由与面板宽度持久化执行无头端到端验证。
package gallery

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func allGalleryCapabilities() []pluginapi.Capability {
	return []pluginapi.Capability{
		pluginapi.CapMediaRW,
		pluginapi.CapSessionsRead,
		pluginapi.CapClipboardWrite,
		pluginapi.CapFilesExport,
		pluginapi.CapStoreRead,
		pluginapi.CapStoreWrite,
		pluginapi.CapUIPublish,
		pluginapi.CapUIHostAction,
	}
}

func startGalleryHarness(t *testing.T, opts ...plugintest.Option) *plugintest.Harness {
	t.Helper()
	srv, _ := NewServer(pluginapi.Identity{
		ID:      PluginID,
		Version: PluginVersion,
		API:     PluginAPIRange,
	})
	baseOpts := []plugintest.Option{
		plugintest.WithCapabilities(allGalleryCapabilities()...),
	}
	baseOpts = append(baseOpts, opts...)
	h := plugintest.New(t, srv, baseOpts...)
	return h
}

func callGalleryRPC[T any](t *testing.T, h *plugintest.Harness, method string, args any) T {
	t.Helper()
	rawArgs, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal rpc args for %s: %v", method, err)
	}
	resp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "ext:com.plumeai.gallery:gallery",
		Method:    method,
		Args:      rawArgs,
	})
	if err != nil {
		t.Fatalf("CallUIRPC %s failed: %v", method, err)
	}
	var out T
	if err := json.Unmarshal(resp.Result, &out); err != nil {
		t.Fatalf("unmarshal %s result (%s): %v", method, string(resp.Result), err)
	}
	return out
}

func TestManifestParityWithDisk(t *testing.T) {
	manifestPath := filepath.Join("..", "..", "manifest.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Skipf("manifest.json not yet written (%v)", err)
		return
	}
	disk, err := pluginapi.ParseManifest(raw)
	if err != nil {
		t.Fatalf("ParseManifest(manifest.json) failed: %v", err)
	}
	built := BuildManifest(pluginapi.Identity{
		ID:      PluginID,
		Version: PluginVersion,
		API:     PluginAPIRange,
	})

	if disk.ID != built.ID || disk.Version != built.Version {
		t.Fatalf("identity mismatch: disk=%s@%s built=%s@%s", disk.ID, disk.Version, built.ID, built.Version)
	}
	if disk.API != built.API {
		t.Fatalf("api mismatch: disk=%+v built=%+v", disk.API, built.API)
	}
	if disk.Category != pluginapi.CategoryWorkspace || disk.Icon != PageIconName {
		t.Fatalf("unexpected category/icon: %q / %q", disk.Category, disk.Icon)
	}
	if disk.Activation.Mode != pluginapi.ActivationOnDemand {
		t.Fatalf("expected onDemand activation, got %q", disk.Activation.Mode)
	}
	if len(disk.Capabilities) != len(built.Capabilities) {
		t.Fatalf("capabilities count mismatch: disk=%d built=%d", len(disk.Capabilities), len(built.Capabilities))
	}
	for i := range built.Capabilities {
		if disk.Capabilities[i].Name != built.Capabilities[i].Name {
			t.Fatalf("cap[%d] mismatch: disk=%q built=%q", i, disk.Capabilities[i].Name, built.Capabilities[i].Name)
		}
	}
	if len(disk.UISlots) != 1 {
		t.Fatalf("expected exactly 1 uiSlot (no start_pane_item), got %d", len(disk.UISlots))
	}
	slot := disk.UISlots[0]
	if slot.Kind != pluginapi.UISlotPage || slot.ID != PageSlotID || slot.Presentation != pluginapi.PresentationTSX || slot.Entry != PageEntryPath {
		t.Fatalf("unexpected uiSlot: %+v", slot)
	}
}

func TestGalleryListEmptyAndFilteringWithExtraPassthrough(t *testing.T) {
	t.Run("empty library", func(t *testing.T) {
		h := startGalleryHarness(t)
		resp := callGalleryRPC[ListResponse](t, h, RPCMethodList, ListRequest{})
		if !resp.EmptyLibrary || resp.Total != 0 || resp.LibraryTotal != 0 || len(resp.Items) != 0 {
			t.Fatalf("expected empty library, got %+v", resp)
		}
	})

	t.Run("filters, session enrichment, extra fields, and familySize", func(t *testing.T) {
		extraGen := json.RawMessage(`{"revisedPrompt":"A vibrant neon cat","quality":"high","durationMs":4200,"batchCount":2,"modelName":"Flux Pro","projectName":"BrandKit","seed":42,"steps":30}`)
		h := startGalleryHarness(t,
			plugintest.WithSessions(
				pluginsdk.SessionSummary{ID: "s-1", Title: "海报视觉探索", ProjectName: "BrandKit"},
				pluginsdk.SessionSummary{ID: "s-2", Title: "产品截屏整理", ProjectName: "Docs"},
			),
			plugintest.WithMediaAssets(
				pluginapi.MediaAssetItem{
					ObjectID:      "obj-ref-1.png",
					MediaRef:      "media://_imagegen/obj-ref-1.png",
					Scope:         "_imagegen",
					Kind:          "reference",
					Source:        "plume.image",
					MIME:          "image/png",
					Title:         "上传参考底图",
					SessionID:     "s-1",
					Width:         1024,
					Height:        1024,
					CreatedAtUnix: 1700000500,
				},
				pluginapi.MediaAssetItem{
					ObjectID:      "obj-gen-1.png",
					MediaRef:      "media://_imagegen/obj-gen-1.png",
					Scope:         "_imagegen",
					Kind:          "generated",
					Source:        "plume.image",
					MIME:          "image/png",
					Title:         "霓虹赛博猫",
					Prompt:        "neon cyber cat",
					Model:         "flux-pro",
					AspectRatio:   "16:9",
					SessionID:     "s-1",
					CallID:        "call-1",
					BatchIndex:    0,
					Width:         1280,
					Height:        720,
					Extra:         extraGen,
					CreatedAtUnix: 1700001000,
				},
				pluginapi.MediaAssetItem{
					ObjectID:      "obj-ann-1.png",
					MediaRef:      "media://_imagegen/obj-ann-1.png",
					Scope:         "_imagegen",
					Kind:          "annotated",
					Source:        "host.annotate",
					MIME:          "image/png",
					Title:         "圈出眼睛位置",
					SessionID:     "s-1",
					Width:         1280,
					Height:        720,
					CreatedAtUnix: 1700002000,
				},
				pluginapi.MediaAssetItem{
					ObjectID:      "obj-shot-1.png",
					MediaRef:      "media://_screencap/obj-shot-1.png",
					Scope:         "_screencap",
					Kind:          "screenshot",
					Source:        "com.plumeai.screenshot",
					MIME:          "image/png",
					Title:         "主界面布局截屏",
					SessionID:     "s-2",
					Width:         1440,
					Height:        900,
					CreatedAtUnix: 1700003000,
				},
			),
			plugintest.WithMediaLineage(
				pluginapi.MediaLineageEdge{ParentID: "obj-ref-1.png", ChildID: "obj-gen-1.png", Relation: "edit"},
				pluginapi.MediaLineageEdge{ParentID: "obj-gen-1.png", ChildID: "obj-ann-1.png", Relation: "annotate"},
			),
		)

		allResp := callGalleryRPC[ListResponse](t, h, RPCMethodList, ListRequest{})
		// 纯 reference 原图默认不混入主相册列表，但仍计入 obj-gen-1.png 的 FamilySize (3 步: ref -> gen -> ann)。
		if allResp.EmptyLibrary || allResp.Total != 3 || len(allResp.Items) != 3 {
			t.Fatalf("expected 3 visible album items (excluding reference), got %+v", allResp)
		}
		if allResp.Counts[KindGenerated] != 1 || allResp.Counts[KindAnnotated] != 1 || allResp.Counts[KindScreenshot] != 1 {
			t.Fatalf("unexpected kind counts: %+v", allResp.Counts)
		}
		if len(allResp.Sessions) != 2 {
			t.Fatalf("expected 2 session options, got %+v", allResp.Sessions)
		}

		var genItem GalleryItem
		for _, it := range allResp.Items {
			if it.Kind == KindReference {
				t.Fatalf("reference item must not leak into default main list: %+v", it)
			}
			if it.ObjectID == "obj-gen-1.png" {
				genItem = it
			}
		}
		if genItem.FamilySize != 3 {
			t.Fatalf("expected familySize=3 (ref->gen->ann) for obj-gen-1.png, got %d", genItem.FamilySize)
		}
		// 详情谱系仍完整返回 reference 父节点供点击切换查看。
		detGen := callGalleryRPC[DetailResponse](t, h, RPCMethodDetail, DetailRequest{MediaRef: "media://_imagegen/obj-gen-1.png"})
		if len(detGen.Family) != 3 || !detGen.Nodes[0].IsReference || detGen.Nodes[0].ID != "obj-ref-1.png" {
			t.Fatalf("expected reference root node in detail lineage, got nodes=%+v", detGen.Nodes)
		}
		if genItem.SessionTitle != "海报视觉探索" || genItem.ProjectName != "BrandKit" {
			t.Fatalf("expected session/project enrichment, got title=%q project=%q", genItem.SessionTitle, genItem.ProjectName)
		}
		if genItem.RevisedPrompt != "A vibrant neon cat" || genItem.Quality != "high" || genItem.DurationMs != 4200 || genItem.BatchCount != 2 || genItem.ModelName != "Flux Pro" {
			t.Fatalf("expected extra extraction, got %+v", genItem)
		}
		var extraMap map[string]any
		if err := json.Unmarshal(genItem.Extra, &extraMap); err != nil || extraMap["seed"] != float64(42) || extraMap["steps"] != float64(30) {
			t.Fatalf("expected complete extra passthrough, got %s", string(genItem.Extra))
		}

		// Category filter must preserve full library counts & sessions so filter controls do not collapse
		shotResp := callGalleryRPC[ListResponse](t, h, RPCMethodList, ListRequest{Kind: KindScreenshot})
		if shotResp.EmptyLibrary || len(shotResp.Items) != 1 || shotResp.Items[0].ObjectID != "obj-shot-1.png" {
			t.Fatalf("expected only screenshot item, got %+v", shotResp)
		}
		if shotResp.Counts[KindAll] != 3 || shotResp.Counts[KindGenerated] != 1 || shotResp.Counts[KindAnnotated] != 1 || shotResp.Counts[KindScreenshot] != 1 || len(shotResp.Sessions) != 2 {
			t.Fatalf("category filter collapsed baseline counts/sessions: counts=%+v sessions=%+v", shotResp.Counts, shotResp.Sessions)
		}

		// Session filter must also preserve baseline counts & sessions
		s1Resp := callGalleryRPC[ListResponse](t, h, RPCMethodList, ListRequest{SessionID: "s-1"})
		if len(s1Resp.Items) != 2 {
			t.Fatalf("expected 2 visible items for s-1 (excluding reference), got %d", len(s1Resp.Items))
		}
		if s1Resp.Counts[KindAll] != 3 || len(s1Resp.Sessions) != 2 {
			t.Fatalf("session filter collapsed baseline counts/sessions: counts=%+v sessions=%+v", s1Resp.Counts, s1Resp.Sessions)
		}

		// Multi-word search with no match must keep EmptyLibrary=false and preserve counts & sessions
		noMatch := callGalleryRPC[ListResponse](t, h, RPCMethodList, ListRequest{Query: "neon nonexistent"})
		if noMatch.EmptyLibrary || len(noMatch.Items) != 0 || noMatch.LibraryTotal != 3 || noMatch.Counts[KindAll] != 3 || len(noMatch.Sessions) != 2 {
			t.Fatalf("expected noMatch with emptyLibrary=false and preserved baseline, got %+v", noMatch)
		}

		// Explicit reference filter returns reference items while keeping EmptyLibrary based on visible album items
		refResp := callGalleryRPC[ListResponse](t, h, RPCMethodList, ListRequest{Kind: KindReference})
		if len(refResp.Items) != 1 || refResp.Items[0].ObjectID != "obj-ref-1.png" || refResp.Counts[KindAll] != 3 {
			t.Fatalf("expected explicit reference query to return obj-ref-1.png, got %+v", refResp)
		}

		// Multi-word search hit
		hit := callGalleryRPC[ListResponse](t, h, RPCMethodList, ListRequest{Query: "neon cat"})
		if len(hit.Items) != 1 || hit.Items[0].ObjectID != "obj-gen-1.png" {
			t.Fatalf("expected neon cat hit, got %+v", hit.Items)
		}
	})

	t.Run("reference-only library reports EmptyLibrary=true", func(t *testing.T) {
		h := startGalleryHarness(t,
			plugintest.WithMediaAssets(
				pluginapi.MediaAssetItem{
					ObjectID:      "only-ref.png",
					MediaRef:      "media://_imagegen/only-ref.png",
					Scope:         "_imagegen",
					Kind:          "reference",
					CreatedAtUnix: 1700000100,
				},
			),
		)
		resp := callGalleryRPC[ListResponse](t, h, RPCMethodList, ListRequest{})
		if !resp.EmptyLibrary || len(resp.Items) != 0 || resp.Counts[KindAll] != 0 {
			t.Fatalf("expected EmptyLibrary=true when only reference items exist, got %+v", resp)
		}
	})
}

func TestComputeFamilySizesFallback(t *testing.T) {
	items := []pluginapi.MediaAssetItem{
		{ObjectID: "a", MediaRef: "media://_imagegen/a.png", ChildIDs: []string{"b"}},
		{ObjectID: "b", MediaRef: "media://_imagegen/b.png", ParentIDs: []string{"a"}, ChildIDs: []string{"c"}},
		{ObjectID: "c", MediaRef: "media://_imagegen/c.png", ParentIDs: []string{"b"}},
		{ObjectID: "solo", MediaRef: "media://_imagegen/solo.png"},
	}
	sizes := ComputeFamilySizes(items)
	if sizes["a"] != 3 || sizes["b"] != 3 || sizes["c"] != 3 || sizes["solo"] != 1 {
		t.Fatalf("unexpected fallback family sizes: %+v", sizes)
	}
}

func TestGalleryDetailMultiParentLineageTopologyAndLanes(t *testing.T) {
	// DAG: A.png (t=100) -> B.png (annotate, t=200), A.png -> D.png (edit, t=250), (A.png, B.png) -> C.png (multi-parent merge, t=300)
	h := startGalleryHarness(t,
		plugintest.WithMediaAssets(
			pluginapi.MediaAssetItem{ObjectID: "A.png", MediaRef: "media://_imagegen/A.png", Scope: "_imagegen", Kind: "generated", Title: "root", SessionID: "s-1", CreatedAtUnix: 100},
			pluginapi.MediaAssetItem{ObjectID: "B.png", MediaRef: "media://_imagegen/B.png", Scope: "_imagegen", Kind: "annotated", Title: "mark", CreatedAtUnix: 200},
			pluginapi.MediaAssetItem{ObjectID: "D.png", MediaRef: "media://_imagegen/D.png", Scope: "_imagegen", Kind: "generated", Title: "branch", SessionID: "s-1", CreatedAtUnix: 250},
			pluginapi.MediaAssetItem{ObjectID: "C.png", MediaRef: "media://_imagegen/C.png", Scope: "_imagegen", Kind: "generated", Title: "merged", SessionID: "s-1", CreatedAtUnix: 300},
		),
		plugintest.WithMediaLineage(
			pluginapi.MediaLineageEdge{ParentID: "A.png", ChildID: "B.png", Relation: "annotate", CreatedAtUnix: 200},
			pluginapi.MediaLineageEdge{ParentID: "A.png", ChildID: "D.png", Relation: "edit", CreatedAtUnix: 250},
			pluginapi.MediaLineageEdge{ParentID: "A.png", ChildID: "C.png", Relation: "edit", CreatedAtUnix: 300},
			pluginapi.MediaLineageEdge{ParentID: "B.png", ChildID: "C.png", Relation: "edit", CreatedAtUnix: 300},
		),
	)

	det := callGalleryRPC[DetailResponse](t, h, RPCMethodDetail, DetailRequest{MediaRef: "media://_imagegen/C.png"})
	if det.Item.ID != "C.png" || len(det.Family) != 4 || len(det.Nodes) != 4 {
		t.Fatalf("unexpected detail family: item=%q len=%d", det.Item.ID, len(det.Family))
	}
	if !det.HasSession || det.OpenSessionID != "s-1" {
		t.Fatalf("expected OpenSessionID=s-1, got has=%v sid=%q", det.HasSession, det.OpenSessionID)
	}

	rowOf := make(map[string]int, len(det.Nodes))
	var nodeB LineageNodeLayout
	for _, n := range det.Nodes {
		rowOf[n.ID] = n.Row
		if n.ID == "B.png" {
			nodeB = n
		}
	}
	if !nodeB.IsAnnotation {
		t.Fatalf("expected node B.png IsAnnotation=true")
	}
	// Multi-parent merge C.png must appear strictly below BOTH parents A.png and B.png.
	if !(rowOf["A.png"] < rowOf["C.png"] && rowOf["B.png"] < rowOf["C.png"] && rowOf["A.png"] < rowOf["B.png"] && rowOf["A.png"] < rowOf["D.png"]) {
		t.Fatalf("topological downward invariant violated: rows=%+v", rowOf)
	}

	// Verify all links flow strictly downward, adjacent links use lane -1, non-adjacent links use lane >= 0.
	onPathCount := 0
	for _, link := range det.Links {
		if link.From >= link.To {
			t.Fatalf("expected downward link, got %+v", link)
		}
		if link.To == link.From+1 && link.Lane != -1 {
			t.Fatalf("adjacent link should use lane -1, got %+v", link)
		}
		if link.To > link.From+1 && link.Lane < 0 {
			t.Fatalf("bent link should use lane >= 0, got %+v", link)
		}
		if link.OnPath {
			onPathCount++
		}
	}
	// Ancestors of C.png are A.png and B.png, so edges A->B, A->C, B->C (3 edges) are onPath; A->D is NOT onPath.
	if onPathCount != 3 {
		t.Fatalf("expected 3 onPath links for C.png, got %d (links=%+v)", onPathCount, det.Links)
	}
	if det.Lanes < 1 {
		t.Fatalf("expected at least 1 bent lane, got %d", det.Lanes)
	}

	// Querying detail for annotated node B.png (empty SessionID) should still resolve OpenSessionID from derived child C.png.
	detB := callGalleryRPC[DetailResponse](t, h, RPCMethodDetail, DetailRequest{ItemID: "B.png"})
	if !detB.HasSession || detB.OpenSessionID != "s-1" {
		t.Fatalf("expected B.png OpenSessionID resolved from child C.png, got has=%v sid=%q", detB.HasSession, detB.OpenSessionID)
	}
}

func TestGalleryActionsAndGestureEnforcement(t *testing.T) {
	var copiedRefs []string
	var hostActions []uischema.HostAction
	sendMode := "sent"

	h := startGalleryHarness(t,
		plugintest.WithMediaAssets(
			pluginapi.MediaAssetItem{
				ObjectID:  "img-1.png",
				MediaRef:  "media://_imagegen/img-1.png",
				Scope:     "_imagegen",
				Kind:      "generated",
				SessionID: "s-1",
			},
			pluginapi.MediaAssetItem{
				ObjectID:  "ann-1.png",
				MediaRef:  "media://_imagegen/ann-1.png",
				Scope:     "_imagegen",
				Kind:      "annotated",
				SessionID: "s-1",
			},
		),
		plugintest.WithCapabilityHandler(pluginapi.CapClipboardWrite, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			var in struct {
				MediaRef string `json:"mediaRef"`
			}
			_ = json.Unmarshal(req.Payload, &in)
			copiedRefs = append(copiedRefs, in.MediaRef)
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
		}),
		plugintest.WithHostActionHandler(func(_ context.Context, act uischema.HostAction) (json.RawMessage, error) {
			hostActions = append(hostActions, act)
			if act.Kind == uischema.HostActionSend {
				return json.Marshal(map[string]any{
					"sent":      sendMode == "sent",
					"mode":      sendMode,
					"sessionId": act.Target,
				})
			}
			return json.RawMessage(`{"ok":true}`), nil
		}),
	)

	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: "ext:com.plumeai.gallery:gallery",
		SlotID:    PageSlotID,
		Kind:      pluginapi.UISlotPage,
		MountSeq:  1,
	}); err != nil {
		t.Fatalf("MountUI failed: %v", err)
	}

	// 1. copy
	copyRes := callGalleryRPC[ActionResponse](t, h, RPCMethodAction, ActionRequest{
		Action:   ActionCopy,
		MediaRef: "media://_imagegen/img-1.png",
	})
	if !copyRes.OK || copyRes.Status != "copied" || !slices.Equal(copiedRefs, []string{"media://_imagegen/img-1.png"}) {
		t.Fatalf("copy failed: res=%+v refs=%+v", copyRes, copiedRefs)
	}

	// 2. save_as rejects missing gestureToken, succeeds with gestureToken
	rawNoTok, _ := json.Marshal(ActionRequest{Action: ActionSaveAs, MediaRef: "media://_imagegen/img-1.png"})
	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "ext:com.plumeai.gallery:gallery",
		Method:    RPCMethodAction,
		Args:      rawNoTok,
	}); err == nil {
		t.Fatalf("expected save_as without gestureToken to fail")
	}
	saveRes := callGalleryRPC[ActionResponse](t, h, RPCMethodAction, ActionRequest{
		Action:       ActionSaveAs,
		MediaRef:     "media://_imagegen/img-1.png",
		GestureToken: "tok-save",
	})
	if !saveRes.OK || saveRes.Status != "saved" || saveRes.Path == "" {
		t.Fatalf("save_as failed: %+v", saveRes)
	}

	// 3. reveal
	revRes := callGalleryRPC[ActionResponse](t, h, RPCMethodAction, ActionRequest{
		Action:       ActionReveal,
		MediaRef:     "media://_imagegen/img-1.png",
		GestureToken: "tok-reveal",
	})
	if !revRes.OK || revRes.Status != "revealed" || len(h.RevealedMedia()) != 1 || h.RevealedMedia()[0].GestureToken != "tok-reveal" {
		t.Fatalf("reveal failed: res=%+v calls=%+v", revRes, h.RevealedMedia())
	}

	// 4. attach
	attRes := callGalleryRPC[ActionResponse](t, h, RPCMethodAction, ActionRequest{
		Action:       ActionAttach,
		MediaRef:     "media://_imagegen/img-1.png",
		SessionID:    "s-1",
		GestureToken: "tok-attach",
	})
	if !attRes.OK || attRes.Status != "attached" {
		t.Fatalf("attach failed: %+v", attRes)
	}
	lastAct := hostActions[len(hostActions)-1]
	if lastAct.Kind != uischema.HostActionDraftInSession || lastAct.Target != "s-1" || lastAct.Payload["openSession"] != true {
		t.Fatalf("unexpected attach HostAction: %+v", lastAct)
	}

	// 5. open_session (uses HostActionOpenSession, no image.locate)
	openRes := callGalleryRPC[ActionResponse](t, h, RPCMethodAction, ActionRequest{
		Action:       ActionOpenSession,
		SessionID:    "s-1",
		GestureToken: "tok-open",
	})
	if !openRes.OK || openRes.Status != "opened" {
		t.Fatalf("open_session failed: %+v", openRes)
	}
	lastAct = hostActions[len(hostActions)-1]
	if lastAct.Kind != uischema.HostActionOpenSession || lastAct.Target != "s-1" {
		t.Fatalf("unexpected open_session HostAction: %+v", lastAct)
	}

	// 6a. edit_send (direct sent with text)
	sendMode = "sent"
	editSent := callGalleryRPC[ActionResponse](t, h, RPCMethodAction, ActionRequest{
		Action:       ActionEditSend,
		MediaRef:     "media://_imagegen/img-1.png",
		SessionID:    "s-1",
		Text:         "make background sunset",
		GestureToken: "tok-edit-1",
	})
	if !editSent.OK || editSent.Status != "sent" {
		t.Fatalf("edit_send sent failed: %+v", editSent)
	}
	lastAct = hostActions[len(hostActions)-1]
	if lastAct.Kind != uischema.HostActionSend || lastAct.Payload["openSession"] != true {
		t.Fatalf("unexpected edit_send HostAction: %+v", lastAct)
	}

	// 6b. edit_send with annotated extraMediaRef and EMPTY text -> replaces original with extraMediaRef, handles drafted fallback
	sendMode = "drafted"
	editMarked := callGalleryRPC[ActionResponse](t, h, RPCMethodAction, ActionRequest{
		Action:        ActionEditSend,
		MediaRef:      "media://_imagegen/img-1.png",
		ExtraMediaRef: "media://_imagegen/ann-1.png",
		SessionID:     "s-1",
		Text:          "",
		GestureToken:  "tok-edit-2",
	})
	if !editMarked.OK || editMarked.Status != "drafted" {
		t.Fatalf("edit_send drafted failed: %+v", editMarked)
	}
	lastAct = hostActions[len(hostActions)-1]
	gotRefs, _ := lastAct.Payload["attachMediaRefs"].([]any)
	if len(gotRefs) != 1 || gotRefs[0] != "media://_imagegen/ann-1.png" {
		t.Fatalf("expected extraMediaRef to replace original image, got %+v", lastAct.Payload)
	}

	// 7. delete removes shared asset and publishes gallery.updated
	delRes := callGalleryRPC[ActionResponse](t, h, RPCMethodAction, ActionRequest{
		Action:   ActionDelete,
		ItemID:   "img-1.png",
		MediaRef: "media://_imagegen/img-1.png",
	})
	if !delRes.OK || delRes.Status != "deleted" || !delRes.Refresh {
		t.Fatalf("delete failed: %+v", delRes)
	}
	remaining := h.MediaAssets()
	if len(remaining) != 1 || remaining[0].ObjectID != "ann-1.png" {
		t.Fatalf("expected img-1.png removed from shared scope, remaining=%+v", remaining)
	}
	pubEvents := h.PublishedUIs()
	foundUpdated := false
	for _, ev := range pubEvents {
		if ev.Event == EventGalleryUpdated && ev.SurfaceID == "ext:com.plumeai.gallery:gallery" {
			foundUpdated = true
		}
	}
	if !foundUpdated {
		t.Fatalf("expected gallery.updated publish event after delete, got %+v", pubEvents)
	}
}

func TestPanelWidthPersistence(t *testing.T) {
	h := startGalleryHarness(t)

	// Default width before any persistence
	def := callGalleryRPC[PanelWidthResponse](t, h, RPCMethodPanelWidth, PanelWidthRequest{Op: "get"})
	if def.Width != DefaultPanelWidth {
		t.Fatalf("expected default panel width %.0f, got %.1f", DefaultPanelWidth, def.Width)
	}

	// Set valid width
	saved := callGalleryRPC[PanelWidthResponse](t, h, RPCMethodPanelWidth, PanelWidthRequest{Op: "set", Width: 420})
	if saved.Width != 420 {
		t.Fatalf("expected saved width 420, got %.1f", saved.Width)
	}

	// Read back from KV store
	loaded := callGalleryRPC[PanelWidthResponse](t, h, RPCMethodPanelWidth, PanelWidthRequest{Op: "get"})
	if loaded.Width != 420 {
		t.Fatalf("expected persisted width 420, got %.1f", loaded.Width)
	}

	// Out-of-range rejected
	badArgs, _ := json.Marshal(PanelWidthRequest{Op: "set", Width: 100})
	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "ext:com.plumeai.gallery:gallery",
		Method:    RPCMethodPanelWidth,
		Args:      badArgs,
	}); err == nil {
		t.Fatalf("expected out-of-range panel width to be rejected")
	}
}

func checkGalleryLayerIsolationSource(pageSrc, albumSrc, detailSrc string) string {
	if !strings.Contains(pageSrc, "inactive={() => Boolean(openItem())}") {
		return "GalleryPage.tsx must pass reactive inactive state to GalleryAlbum while detail is open"
	}
	if !strings.Contains(albumSrc, "disabled={() => props.inactive()}") {
		return "GalleryAlbum.tsx must disable background album subtree while covered by GalleryDetail"
	}
	detailKeyIdx := strings.Index(detailSrc, `key="gallery-detail"`)
	if detailKeyIdx < 0 {
		return "GalleryDetail.tsx missing gallery-detail root container"
	}
	endTagIdx := strings.Index(detailSrc[detailKeyIdx:], ">")
	if endTagIdx < 0 {
		return "GalleryDetail.tsx malformed gallery-detail opening tag"
	}
	openingTag := detailSrc[detailKeyIdx : detailKeyIdx+endTagIdx]
	if strings.Contains(openingTag, "onScroll") {
		return "gallery-detail root Box must not intercept Pass-1 onScroll and starve inner PlumeScrollView"
	}
	if strings.Contains(openingTag, "onClick") {
		return "gallery-detail root Box must not attach dummy onClick now that occluded album is disabled"
	}
	return ""
}

func TestGalleryDetailLayerIsolationAndScrollContract(t *testing.T) {
	// 成对负例自检：证实外层误挂 onScroll 或底层漏掉 disabled 时断言必然失败，绝非恒真检查。
	if reason := checkGalleryLayerIsolationSource(
		`<GalleryAlbum />`,
		`<Column key="gallery-album">`,
		`<Box key="gallery-detail" onScroll={() => true}>`,
	); reason == "" {
		t.Fatal("expected missing inactive prop to fail contract check")
	}
	if reason := checkGalleryLayerIsolationSource(
		`<GalleryAlbum inactive={() => Boolean(openItem())} />`,
		`<Column key="gallery-album" disabled={() => props.inactive()}>`,
		`<Box key="gallery-detail" onScroll={() => true}>`,
	); !strings.Contains(reason, "onScroll") {
		t.Fatalf("expected Pass-1 onScroll trap on gallery-detail to fail, got %q", reason)
	}

	uiDir := filepath.Join("..", "..", "ui")
	pageRaw, err := os.ReadFile(filepath.Join(uiDir, "GalleryPage.tsx"))
	if err != nil {
		t.Fatalf("read GalleryPage.tsx: %v", err)
	}
	albumRaw, err := os.ReadFile(filepath.Join(uiDir, "GalleryAlbum.tsx"))
	if err != nil {
		t.Fatalf("read GalleryAlbum.tsx: %v", err)
	}
	detailRaw, err := os.ReadFile(filepath.Join(uiDir, "GalleryDetail.tsx"))
	if err != nil {
		t.Fatalf("read GalleryDetail.tsx: %v", err)
	}

	if reason := checkGalleryLayerIsolationSource(string(pageRaw), string(albumRaw), string(detailRaw)); reason != "" {
		t.Fatalf("gallery UI layer isolation contract violated: %s", reason)
	}
}

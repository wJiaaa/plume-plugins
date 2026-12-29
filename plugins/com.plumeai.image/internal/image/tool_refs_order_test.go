// tool_refs_order_test.go 验证 #1/#2 参考图完全基于 media.rw/list_meta 由新到旧确定性排序，
// 确保 #1 恒为当前会话最新一张图片、同时间戳条目保序、非图片附件自动跳过且血缘父节点准确更新。
package image

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"sync"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestHashRefOrderUsesSessionMediaMetaNewestFirst(t *testing.T) {
	pngA := makeTestPNGBytes(t, 30, 30, 10, 20, 30)
	pngB := makeTestPNGBytes(t, 40, 20, 40, 50, 60)
	pngC := makeTestPNGBytes(t, 50, 50, 70, 80, 90)
	pngOut := makeTestPNGBytes(t, 60, 40, 200, 100, 50)

	mediaData := map[string]string{
		"media://sess-order/upload-A.png": base64.StdEncoding.EncodeToString(pngA),
		"media://sess-order/upload-B.png": base64.StdEncoding.EncodeToString(pngB),
		"media://sess-order/gen-C.png":    base64.StdEncoding.EncodeToString(pngC),
		"media://sess-order/edit-1.png":   base64.StdEncoding.EncodeToString(pngOut),
		"media://sess-order/edit-2.png":   base64.StdEncoding.EncodeToString(pngOut),
	}

	var (
		mu        sync.Mutex
		nextClock int64 = 3000
		metaItems       = []pluginapi.MediaMetaItem{
			{
				MediaRef:      "media://sess-order/upload-A.png",
				SessionID:     "sess-order",
				MIME:          "image/png",
				Width:         30,
				Height:        30,
				UpdatedAtUnix: 1000,
			},
			{
				MediaRef:      "media://sess-order/upload-B.png",
				SessionID:     "sess-order",
				MIME:          "image/png",
				Width:         40,
				Height:        20,
				UpdatedAtUnix: 1000,
			},
			{
				MediaRef:      "media://sess-order/gen-C.png",
				SessionID:     "sess-order",
				MIME:          "image/png",
				Width:         50,
				Height:        50,
				UpdatedAtUnix: 2000,
			},
			{
				// 非图片媒体必须被忽略，不占用 #N 槽位。
				MediaRef:      "media://sess-order/notes.pdf",
				SessionID:     "sess-order",
				MIME:          "application/pdf",
				UpdatedAtUnix: 9999,
			},
		}
		registered = map[string]string{
			"media://sess-order/gen-C.png": "generated",
		}
		upsertsByRef = make(map[string]pluginapi.MediaAssetUpsertRequest)
		genCall      int
	)

	srv, _ := NewServer(pluginapi.Identity{})
	h := plugintest.New(t, srv,
		plugintest.WithSessionID("sess-order"),
		plugintest.WithCapabilities(allImageCapabilities()...),
		plugintest.WithCapabilityHandler(pluginapi.CapMediaRW, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			switch req.Action {
			case "list_meta":
				mu.Lock()
				items := append([]pluginapi.MediaMetaItem(nil), metaItems...)
				mu.Unlock()
				raw, _ := json.Marshal(pluginapi.MediaListMetaResponse{
					SessionID: "sess-order",
					Items:     items,
					Total:     len(items),
					Limit:     pluginapi.MaxViewListLimit,
				})
				return pluginapi.CapabilityResult{Data: raw}, nil
			case "read":
				var in struct {
					URI string `json:"uri"`
				}
				_ = json.Unmarshal(req.Payload, &in)
				b64, ok := mediaData[in.URI]
				if !ok {
					return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeNotFound, "not found")
				}
				raw, _ := json.Marshal(pluginsdk.MediaObject{URI: in.URI, MimeType: "image/png", DataBase64: b64})
				return pluginapi.CapabilityResult{Data: raw}, nil
			case pluginapi.MediaAssetActionLineage:
				var in pluginapi.MediaAssetLineageRequest
				_ = json.Unmarshal(req.Payload, &in)
				mu.Lock()
				kind, ok := registered[in.MediaRef]
				mu.Unlock()
				if !ok {
					return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeNotFound, "not registered")
				}
				raw, _ := json.Marshal(pluginapi.MediaAssetLineageResponse{
					Root: pluginapi.MediaAssetItem{
						ObjectID: MediaFilename(in.MediaRef),
						MediaRef: in.MediaRef,
						Kind:     kind,
					},
					Items: []pluginapi.MediaAssetItem{},
					Edges: []pluginapi.MediaLineageEdge{},
				})
				return pluginapi.CapabilityResult{Data: raw}, nil
			case pluginapi.MediaAssetActionUpsert:
				var in pluginapi.MediaAssetUpsertRequest
				if err := json.Unmarshal(req.Payload, &in); err != nil {
					return pluginapi.CapabilityResult{}, err
				}
				if err := in.Validate(); err != nil {
					return pluginapi.CapabilityResult{}, err
				}
				mu.Lock()
				upsertsByRef[in.MediaRef] = in
				registered[in.MediaRef] = in.Kind
				if in.Kind == "generated" {
					nextClock += 10
					metaItems = append(metaItems, pluginapi.MediaMetaItem{
						MediaRef:      in.MediaRef,
						SessionID:     "sess-order",
						MIME:          "image/png",
						Width:         in.Width,
						Height:        in.Height,
						UpdatedAtUnix: nextClock,
					})
				}
				mu.Unlock()
				return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
			default:
				return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "unexpected media action")
			}
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapModelImage, func(_ context.Context, _ pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			mu.Lock()
			genCall++
			call := genCall
			mu.Unlock()
			ref := "media://sess-order/edit-1.png"
			if call == 2 {
				ref = "media://sess-order/edit-2.png"
			}
			raw, _ := json.Marshal(pluginsdk.ImageGenResult{
				Images: []pluginsdk.GeneratedImage{{Ref: ref, Mime: "image/png", Width: 60, Height: 40}},
			})
			return pluginapi.CapabilityResult{Data: raw}, nil
		}),
	)

	// #1 必须解析为最新生成的 gen-C.png，#2 为 upload-A.png，#3 为 upload-B.png（同时间戳保序）。
	out1, err := h.CallTool(ToolName, json.RawMessage(`{"prompt":"combine all three","images":["#1","#2","#3"]}`))
	if err != nil || out1.Result.IsError {
		t.Fatalf("CallTool with #1/#2/#3 failed: err=%v res=%+v", err, out1.Result)
	}
	var det1 ToolOutputDetails
	if err := json.Unmarshal(out1.Result.Details, &det1); err != nil {
		t.Fatalf("decode details: %v", err)
	}
	wantOrder := []string{
		"media://sess-order/gen-C.png",
		"media://sess-order/upload-A.png",
		"media://sess-order/upload-B.png",
	}
	if len(det1.SourceMedias) != 3 ||
		det1.SourceMedias[0] != wantOrder[0] ||
		det1.SourceMedias[1] != wantOrder[1] ||
		det1.SourceMedias[2] != wantOrder[2] {
		t.Fatalf("unexpected #1/#2/#3 order: got %v, want %v", det1.SourceMedias, wantOrder)
	}

	mu.Lock()
	edit1Upsert := upsertsByRef["media://sess-order/edit-1.png"]
	_, genCOverwritten := upsertsByRef["media://sess-order/gen-C.png"]
	uploadAUpsert := upsertsByRef["media://sess-order/upload-A.png"]
	uploadBUpsert := upsertsByRef["media://sess-order/upload-B.png"]
	mu.Unlock()

	if genCOverwritten {
		t.Fatal("already-registered generated image gen-C.png must not be overwritten as reference")
	}
	if uploadAUpsert.Kind != "reference" || uploadBUpsert.Kind != "reference" {
		t.Fatalf("expected unregistered uploads upserted as reference, got A=%+v B=%+v", uploadAUpsert, uploadBUpsert)
	}
	if len(edit1Upsert.Parents) != 3 || edit1Upsert.Parents[0].MediaRef != wantOrder[0] || edit1Upsert.Parents[0].Relation != "edit" {
		t.Fatalf("expected edit-1.png parents matching #1/#2/#3, got %+v", edit1Upsert.Parents)
	}

	// 新生成 edit-1.png 后，下一次调用中 #1 必须自动更新为最新的 edit-1.png。
	out2, err := h.CallTool(ToolName, json.RawMessage(`{"prompt":"polish latest","images":["#1"]}`))
	if err != nil || out2.Result.IsError {
		t.Fatalf("second CallTool with #1 failed: err=%v res=%+v", err, out2.Result)
	}
	var det2 ToolOutputDetails
	if err := json.Unmarshal(out2.Result.Details, &det2); err != nil {
		t.Fatalf("decode second details: %v", err)
	}
	if len(det2.SourceMedias) != 1 || det2.SourceMedias[0] != "media://sess-order/edit-1.png" {
		t.Fatalf("expected #1 to advance to edit-1.png, got %v", det2.SourceMedias)
	}
	mu.Lock()
	edit2Upsert := upsertsByRef["media://sess-order/edit-2.png"]
	mu.Unlock()
	if len(edit2Upsert.Parents) != 1 || edit2Upsert.Parents[0].MediaRef != "media://sess-order/edit-1.png" {
		t.Fatalf("expected edit-2.png parent edit-1.png, got %+v", edit2Upsert.Parents)
	}

	// 越界引用 #99 必须明确报错。
	outOOB, err := h.CallTool(ToolName, json.RawMessage(`{"prompt":"oob","images":["#99"]}`))
	if err != nil {
		t.Fatalf("oob rpc error: %v", err)
	}
	if !outOOB.Result.IsError {
		t.Fatalf("expected #99 out of range error, got %+v", outOOB.Result)
	}
}

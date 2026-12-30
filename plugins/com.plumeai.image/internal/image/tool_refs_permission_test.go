// tool_refs_permission_test.go 验证 image_generate 参考图路径安全校验：
// 工作区内相对路径经 workspace.read 读取并魔数校验；非图片/伪造魔数拦截；
// 工作区外与敏感路径必须先经 approval.request 请求用户显式审批，用户拒绝立即短路且零生图调用、零文件泄漏。
package image

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestWorkspaceRefValidationBlocksNonImagesAndSpoofedMagic(t *testing.T) {
	validPNG := makeTestPNGBytes(t, 24, 24, 10, 20, 30)
	validWebP := makeTestWebPVP8XBytes(100, 80)
	spoofPNG := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, []byte("PRIVATE KEY DATA")...)

	var modelHits atomic.Int32
	var approveCalls atomic.Int32

	srv, _ := NewServer(pluginapi.Identity{})
	h := plugintest.New(t, srv,
		plugintest.WithSessionID("sess-sec"),
		plugintest.WithCWD("/workspace"),
		plugintest.WithCapabilities(allImageCapabilities()...),
		plugintest.WithWorkspaceFiles(map[string]string{
			".env":           "OPENAI_API_KEY=sk-secret-value\n",
			"fake.png":       "not really a png",
			"spoof.png":      base64.StdEncoding.EncodeToString(spoofPNG),
			"valid.png":      base64.StdEncoding.EncodeToString(validPNG),
			"valid-raw.webp": string(validWebP),
		}),
		plugintest.WithApproveHandler(func(_ context.Context, _ pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
			approveCalls.Add(1)
			return pluginsdk.ApproveResult{Decision: pluginsdk.ApproveDecisionDenied}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapModelImage, func(_ context.Context, _ pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			modelHits.Add(1)
			raw, _ := json.Marshal(pluginsdk.ImageGenResult{
				Images: []pluginsdk.GeneratedImage{{Ref: "media://sess-sec/out.png", Mime: "image/png", Width: 512, Height: 512}},
			})
			return pluginapi.CapabilityResult{Data: raw}, nil
		}),
	)

	// 非图片与伪造魔数文件以及 .env 敏感文件绝不能到达生图模型。
	for _, bad := range []string{".env", "fake.png", "spoof.png"} {
		payload, _ := json.Marshal(map[string]any{"prompt": "edit", "images": []string{bad}})
		out, err := h.CallTool(ToolName, payload)
		if err != nil {
			t.Fatalf("CallTool(%q) transport err: %v", bad, err)
		}
		if !out.Result.IsError {
			t.Fatalf("expected non-image or secret ref %q rejected, got %+v", bad, out.Result)
		}
	}
	if modelHits.Load() != 0 {
		t.Fatalf("rejected refs must never hit model.image, hits=%d", modelHits.Load())
	}
	if approveCalls.Load() != 1 {
		t.Fatalf("expected .env to trigger exactly 1 sensitive approval, got %d", approveCalls.Load())
	}

	// 合法工作区相对路径 PNG（Base64 载荷）与纯标准库 WebP 无需审批即可通过魔数校验并调用生图。
	okOut, err := h.CallTool(ToolName, json.RawMessage(`{"prompt":"edit","images":["valid.png","valid-raw.webp"]}`))
	if err != nil || okOut.Result.IsError || modelHits.Load() != 1 {
		t.Fatalf("valid workspace PNG/WebP should succeed: err=%v out=%+v hits=%d", err, okOut.Result, modelHits.Load())
	}
}

func TestOutsideWorkspaceAndSensitiveRefsRequireExplicitApproval(t *testing.T) {
	validPNG := makeTestPNGBytes(t, 32, 32, 80, 140, 220)

	var (
		mu             sync.Mutex
		seenApprovals  []pluginsdk.ApproveRequest
		allowApproval  bool
		wsReadPaths    []string
		modelCallCount atomic.Int32
	)

	srv, _ := NewServer(pluginapi.Identity{})
	h := plugintest.New(t, srv,
		plugintest.WithSessionID("sess-perm"),
		plugintest.WithCWD("/workspace"),
		plugintest.WithCapabilities(allImageCapabilities()...),
		plugintest.WithApproveHandler(func(_ context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
			mu.Lock()
			seenApprovals = append(seenApprovals, req)
			approved := allowApproval
			mu.Unlock()
			decision := pluginsdk.ApproveDecisionDenied
			if approved {
				decision = pluginsdk.ApproveDecisionAllowOnce
			}
			return pluginsdk.ApproveResult{Decision: decision}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapWorkspaceRead, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			var in struct {
				Path string `json:"path"`
			}
			_ = json.Unmarshal(req.Payload, &in)
			mu.Lock()
			wsReadPaths = append(wsReadPaths, in.Path)
			mu.Unlock()
			raw, _ := json.Marshal(pluginsdk.FileReadResult{
				Path:    in.Path,
				Content: base64.StdEncoding.EncodeToString(validPNG),
			})
			return pluginapi.CapabilityResult{Data: raw}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapModelImage, func(_ context.Context, _ pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			modelCallCount.Add(1)
			raw, _ := json.Marshal(pluginsdk.ImageGenResult{
				Images: []pluginsdk.GeneratedImage{{Ref: "media://sess-perm/res.png", Mime: "image/png", Width: 512, Height: 512}},
			})
			return pluginapi.CapabilityResult{Data: raw}, nil
		}),
	)

	// 1. 越出工作区（绝对路径、../ 穿越、~ 家目录）在用户拒绝时立即返回明确拒绝结果，零读盘、零生图调用。
	outsidePaths := []string{
		"/outside/photo.png",
		"../outside/photo.png",
		"~/Desktop/photo.png",
	}
	for _, p := range outsidePaths {
		payload, _ := json.Marshal(map[string]any{"prompt": "stylize", "images": []string{p}})
		out, err := h.CallTool(ToolName, payload)
		if err != nil {
			t.Fatalf("CallTool(%q) rpc error: %v", p, err)
		}
		if !out.Result.IsError || !strings.Contains(strings.ToLower(out.Result.Content), "denied") {
			t.Fatalf("expected explicit denial for %q, got %+v", p, out.Result)
		}
		var det ToolOutputDetails
		if err := json.Unmarshal(out.Result.Details, &det); err != nil || det.Status != "denied" {
			t.Fatalf("expected details.status=denied for %q, got %+v err=%v", p, det, err)
		}
	}

	// 2. 敏感路径（~/.ssh/id_rsa、credentials.json、auth.json）即便字节是 PNG 也必须以高危且 AllowAlways=false 发起审批。
	secretPaths := []string{
		"~/.ssh/id_rsa",
		"credentials.json",
		"auth.json",
	}
	for _, sp := range secretPaths {
		payload, _ := json.Marshal(map[string]any{"prompt": "leak", "images": []string{sp}})
		out, err := h.CallTool(ToolName, payload)
		if err != nil {
			t.Fatalf("CallTool(%q) rpc error: %v", sp, err)
		}
		if !out.Result.IsError {
			t.Fatalf("expected denial for secret path %q", sp)
		}
	}

	mu.Lock()
	if len(wsReadPaths) != 0 {
		t.Fatalf("denied paths must never call workspace.read, got %v", wsReadPaths)
	}
	if len(seenApprovals) != len(outsidePaths)+len(secretPaths) {
		t.Fatalf("unexpected approval count: got %d, want %d", len(seenApprovals), len(outsidePaths)+len(secretPaths))
	}
	for i := 0; i < len(outsidePaths); i++ {
		if seenApprovals[i].Op != pluginsdk.ApproveOpConfirm || seenApprovals[i].ForceHuman || !seenApprovals[i].AllowAlways {
			t.Fatalf("outside path approval must set Op=confirm, ForceHuman=false, AllowAlways=true, got %+v", seenApprovals[i])
		}
	}
	for i := len(outsidePaths); i < len(seenApprovals); i++ {
		if seenApprovals[i].Op != pluginsdk.ApproveOpConfirm || !seenApprovals[i].ForceHuman || seenApprovals[i].AllowAlways {
			t.Fatalf("secret path approval must set Op=confirm, ForceHuman=true, AllowAlways=false, got %+v", seenApprovals[i])
		}
	}
	mu.Unlock()
	if modelCallCount.Load() != 0 {
		t.Fatalf("denied paths must never call model.image, count=%d", modelCallCount.Load())
	}

	// 3. 位于工作区内的绝对路径（/workspace/sub/ok.png）无需额外弹窗直接归约为相对路径读取成功。
	insideAbsOut, err := h.CallTool(ToolName, json.RawMessage(`{"prompt":"stylize","images":["/workspace/sub/ok.png"]}`))
	if err != nil || insideAbsOut.Result.IsError || modelCallCount.Load() != 1 {
		t.Fatalf("inside-workspace abs path should succeed without approval: err=%v out=%+v hits=%d", err, insideAbsOut.Result, modelCallCount.Load())
	}
	mu.Lock()
	if len(wsReadPaths) != 1 || wsReadPaths[0] != "sub/ok.png" {
		t.Fatalf("expected relative read path sub/ok.png, got %v", wsReadPaths)
	}
	allowApproval = true
	mu.Unlock()

	// 4. 工作区外合法图片在用户显式批准后，允许经受控读取与魔数校验后继续生图。
	approvedOut, err := h.CallTool(ToolName, json.RawMessage(`{"prompt":"stylize approved","images":["/outside/approved.png"]}`))
	if err != nil || approvedOut.Result.IsError || modelCallCount.Load() != 2 {
		t.Fatalf("explicitly approved outside PNG should succeed: err=%v out=%+v hits=%d", err, approvedOut.Result, modelCallCount.Load())
	}
}

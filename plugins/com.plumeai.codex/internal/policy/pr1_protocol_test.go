// pr1_protocol_test.go 验证 PR-1 权限策略不覆盖内置 collaborationMode 指令、显式用户审批与文件变更路径水合。
package policy

import (
	"context"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func TestResolveTurnPolicyPreservesBuiltInModeInstructions(t *testing.T) {
	pPlan := ResolveTurnPolicy(TurnPolicyInput{
		PermissionMode:        "auto",
		ReadOnly:              true,
		Model:                 "gpt-5-codex",
		Effort:                "high",
		DeveloperInstructions: "Plume plan guidance",
	})
	settings, _ := pPlan.CollaborationMode["settings"].(map[string]any)
	if settings == nil {
		t.Fatalf("expected collaborationMode.settings, got %+v", pPlan.CollaborationMode)
	}
	if settings["developer_instructions"] != nil {
		t.Fatalf("collaborationMode.settings.developer_instructions must be nil to preserve Codex built-in plan prompt, got %#v", settings["developer_instructions"])
	}
	if pPlan.ApprovalsReviewer != DefaultApprovalsReviewer {
		t.Fatalf("expected approvalsReviewer=%q, got %q", DefaultApprovalsReviewer, pPlan.ApprovalsReviewer)
	}

	pDefault := ResolveTurnPolicy(TurnPolicyInput{
		PermissionMode:        "auto",
		ReadOnly:              false,
		Model:                 "gpt-5-codex",
		DeveloperInstructions: "Plume default guidance",
	})
	defSettings, _ := pDefault.CollaborationMode["settings"].(map[string]any)
	if defSettings == nil || defSettings["developer_instructions"] != nil {
		t.Fatalf("default mode collaborationMode.settings.developer_instructions must be nil, got %+v", pDefault.CollaborationMode)
	}
}

func TestBuildAdditionalContextUTF8Chunking(t *testing.T) {
	// 2500 个中文字符 = 7500 字节，必须按 UTF-8 字符边界分为 2 片，每片 <= 4000 字节且无损拼回。
	src := strings.Repeat("指令片段", 625)
	entries := BuildAdditionalContext(src)
	if len(entries) != 2 {
		t.Fatalf("expected 2 chunks for 7500-byte UTF-8 text, got %d", len(entries))
	}
	var rebuilt strings.Builder
	for i, e := range entries {
		if e.Kind != "application" {
			t.Fatalf("entry %d kind = %q, want application", i, e.Kind)
		}
		if len(e.Value) > MaxAdditionalContextChunkBytes {
			t.Fatalf("entry %d exceeds %d bytes: %d", i, MaxAdditionalContextChunkBytes, len(e.Value))
		}
		if !utf8.ValidString(e.Value) {
			t.Fatalf("entry %d produced invalid UTF-8", i)
		}
		rebuilt.WriteString(e.Value)
	}
	if rebuilt.String() != src {
		t.Fatalf("reassembled text mismatch")
	}
	if entries[0].Key != "plume_instructions_01" || entries[1].Key != "plume_instructions_02" {
		t.Fatalf("unexpected chunk keys: %+v", entries)
	}
	wire := AdditionalContextAsMap(entries)
	if len(wire) != 2 {
		t.Fatalf("expected map with 2 keys, got %+v", wire)
	}
	first, _ := wire["plume_instructions_01"].(map[string]any)
	if first == nil || first["kind"] != "application" || first["value"] != entries[0].Value {
		t.Fatalf("unexpected wire entry: %+v", first)
	}
}

func TestFileChangeCachePatchUpdatedHydratesApproval(t *testing.T) {
	cache := NewFileChangeCache()
	cache.RecordFromNotification("item/started", map[string]any{
		"item": map[string]any{
			"id":      "fc-patch",
			"type":    "fileChange",
			"changes": []any{map[string]any{"path": "/repo/readme.md", "kind": "update"}},
		},
	})
	cache.RecordFromNotification("item/fileChange/patchUpdated", map[string]any{
		"itemId": "fc-patch",
		"changes": []any{
			map[string]any{"path": "/repo/readme.md", "kind": "update", "diff": "+hello"},
			map[string]any{"path": "/Users/alice/.ssh/config", "kind": "update", "diff": "+Host x"},
		},
	})

	var captured pluginsdk.ApproveRequest
	router := NewServerRequestRouter()
	res, err := router.HandleRequest(context.Background(), protocol.MethodFileChangeRequestApproval, map[string]any{
		"itemId": "fc-patch",
		"reason": "Apply patch",
	}, protocol.IntRPCID(20), ServerRequestContext{
		Actor: stubActor{
			approveFn: func(_ context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
				captured = req
				return pluginsdk.ApproveResult{Decision: pluginsdk.ApproveDecisionDenied}, nil
			},
		},
		CWD:               "/repo",
		LookupFileChanges: cache.LookupWithThread,
	})
	if err != nil || res.(map[string]any)["decision"] != "decline" {
		t.Fatalf("unexpected approval result: %+v err=%v", res, err)
	}
	if captured.Op != pluginsdk.ApproveOpWrite || captured.Enforcement != pluginsdk.EnforcementSandboxed ||
		!slices.Contains(captured.Paths, "/Users/alice/.ssh/config") || !strings.Contains(captured.Description, "变更预览") {
		t.Fatalf("expected hydrated sensitive path and diff preview, got op=%q paths=%v desc=%q", captured.Op, captured.Paths, captured.Description)
	}
}

func TestFileChangeCacheMovePathMultiFileAndPathCleanSecurity(t *testing.T) {
	cache := NewFileChangeCache()
	// 1. 重命名目标 move_path 指向敏感文件 .env，即使原路径普通也必须标高风险。
	cache.RecordFromNotification("item/started", map[string]any{
		"threadId": "child-1",
		"item": map[string]any{
			"id":   "fc-move",
			"type": "fileChange",
			"changes": []any{
				map[string]any{
					"path": "/repo/tmp.txt",
					"kind": map[string]any{"type": "update", "move_path": "/repo/.env"},
				},
			},
		},
	})
	var moveReq pluginsdk.ApproveRequest
	router := NewServerRequestRouter()
	_, _ = router.HandleRequest(context.Background(), protocol.MethodFileChangeRequestApproval, map[string]any{
		"threadId": "child-1",
		"itemId":   "fc-move",
	}, protocol.IntRPCID(21), ServerRequestContext{
		Actor: stubActor{
			approveFn: func(_ context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
				moveReq = req
				return pluginsdk.ApproveResult{Decision: pluginsdk.ApproveDecisionDenied}, nil
			},
		},
		CWD:               "/repo",
		LookupFileChanges: cache.LookupWithThread,
	})
	if moveReq.Op != pluginsdk.ApproveOpWrite || !slices.Contains(moveReq.Paths, "/repo/.env") {
		t.Fatalf("move_path targeting .env must be forwarded in ApproveRequest.Paths, got paths=%v desc=%q", moveReq.Paths, moveReq.Description)
	}

	// 2. 40 个文件变更，第 40 个是敏感文件 /Users/alice/.codex/./auth.json（验证全部 40 条路径均完整上报宿主）。
	many := make([]any, 0, 40)
	for i := 0; i < 39; i++ {
		many = append(many, map[string]any{"path": "/repo/src/f" + string(rune('a'+i%26)) + ".go", "kind": "update"})
	}
	many = append(many, map[string]any{"path": "/Users/alice/.codex/./auth.json", "kind": "update"})
	cache.RecordForThread("thr-main", "fc-many", many)
	var manyReq pluginsdk.ApproveRequest
	_, _ = router.HandleRequest(context.Background(), protocol.MethodFileChangeRequestApproval, map[string]any{
		"threadId": "thr-main",
		"itemId":   "fc-many",
	}, protocol.IntRPCID(22), ServerRequestContext{
		Actor: stubActor{
			approveFn: func(_ context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
				manyReq = req
				return pluginsdk.ApproveResult{Decision: pluginsdk.ApproveDecisionDenied}, nil
			},
		},
		CWD:               "/repo",
		LookupFileChanges: cache.LookupWithThread,
	})
	if !slices.Contains(manyReq.Paths, "/Users/alice/.codex/./auth.json") {
		t.Fatalf("40th file targeting .codex/./auth.json must be forwarded in Paths, got %v", manyReq.Paths)
	}

	// 3. 缓存未命中且无 grantRoot/paths 时保守设置 PathsComplete=false 与 ForceHuman=true。
	var unknownReq pluginsdk.ApproveRequest
	_, _ = router.HandleRequest(context.Background(), protocol.MethodFileChangeRequestApproval, map[string]any{
		"threadId": "thr-main",
		"itemId":   "fc-missing",
	}, protocol.IntRPCID(23), ServerRequestContext{
		Actor: stubActor{
			approveFn: func(_ context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
				unknownReq = req
				return pluginsdk.ApproveResult{Decision: pluginsdk.ApproveDecisionDenied}, nil
			},
		},
		CWD:               "/repo",
		LookupFileChanges: cache.LookupWithThread,
	})
	if !unknownReq.ForceHuman || unknownReq.PathsComplete == nil || *unknownReq.PathsComplete || !strings.Contains(unknownReq.Description, "未能获取") {
		t.Fatalf("unknown file change target must set ForceHuman=true and PathsComplete=false, got %+v", unknownReq)
	}
}

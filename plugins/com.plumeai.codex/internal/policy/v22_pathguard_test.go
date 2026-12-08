// v22_pathguard_test.go 验证 enginekit 路径归一化、ProtectedDirs 敏感目录检测与非法路径 fail-closed 硬拦截。
package policy

import (
	"context"
	"strings"
	"testing"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func TestV22ProtectedDirsAndInvalidPathHardBlock(t *testing.T) {
	router := NewServerRequestRouter()

	// 1. 含 NUL 字节或非法 URL scheme 的文件路径在审批路由层直接 fail-closed 硬拒绝（不弹窗、不放行）。
	calledApprove := false
	actor := stubActor{
		approveFn: func(_ context.Context, _ pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
			calledApprove = true
			return pluginsdk.ApproveResult{Approved: true, Always: true}, nil
		},
	}
	resBad, err := router.HandleRequest(context.Background(), protocol.MethodFileChangeRequestApproval, map[string]any{
		"paths": []any{"/repo/ok.go", "/repo/evil\x00.go"},
	}, protocol.IntRPCID(101), ServerRequestContext{Actor: actor, CWD: "/repo"})
	if err != nil || resBad.(map[string]any)["decision"] != "decline" || calledApprove {
		t.Fatalf("NUL path must hard-decline without asking approval, got res=%+v err=%v called=%v", resBad, err, calledApprove)
	}

	// 2. 命中宿主下发的 ProtectedDirs 时，必须升级为 high risk 且强制 AllowAlways=false（禁止 acceptForSession）。
	var captured pluginsdk.ApproveRequest
	protActor := stubActor{
		approveFn: func(_ context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
			captured = req
			return pluginsdk.ApproveResult{Approved: true, Always: true}, nil
		},
	}
	resProt, err := router.HandleRequest(context.Background(), protocol.MethodFileChangeRequestApproval, map[string]any{
		"paths": []any{"/Users/alice/custom-vault/secrets.json"},
	}, protocol.IntRPCID(102), ServerRequestContext{
		Actor:         protActor,
		CWD:           "/repo",
		ProtectedDirs: []string{"/Users/alice/custom-vault"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if captured.Risk != "high" || captured.AllowAlways || !strings.Contains(captured.Description, "高风险警示") {
		t.Fatalf("ProtectedDirs hit must set Risk=high and AllowAlways=false, got req=%+v", captured)
	}
	if resProt.(map[string]any)["decision"] != "accept" {
		t.Fatalf("sensitive approval must downgrade acceptForSession to accept, got %+v", resProt)
	}
}

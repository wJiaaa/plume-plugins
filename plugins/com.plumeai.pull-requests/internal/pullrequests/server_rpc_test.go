// server_rpc_test.go 验证外部 PR 插件的 pr.select 跨表面广播、pr.detail/patch/action/detail_meta 与 read_pull_request 工具闭环。
package pullrequests

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestPRSelectBroadcastDetailPatchActionAndReadTool(t *testing.T) {
	const (
		pat    = "ghp_rpc_e2e_secret_1234567890"
		acctID = "acc-e2e-1"
	)

	var baseURL string
	var reviewSubmitted atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/search/issues"):
			if strings.Contains(r.URL.RawQuery, "review-requested") {
				_, _ = fmt.Fprintf(w,
					`{"items":[{"number":42,"title":"Add PlumeDiff","state":"open","updated_at":"2026-12-23T08:00:00Z","html_url":"%s/acme/plume/pull/42","repository_url":"%s/api/v3/repos/acme/plume","user":{"login":"bob"}}]}`,
					baseURL, baseURL)
				return
			}
			_, _ = io.WriteString(w, `{"items":[]}`)
		case strings.HasSuffix(r.URL.Path, "/repos/acme/plume/pulls/42") && r.Header.Get("Accept") == "application/vnd.github.v3.diff":
			_, _ = io.WriteString(w, "diff --git a/diff.go b/diff.go\n--- a/diff.go\n+++ b/diff.go\n@@ -1,1 +1,2 @@\n-old()\n+new()\n+more()\n")
		case strings.HasSuffix(r.URL.Path, "/repos/acme/plume/pulls/42"):
			_, _ = fmt.Fprintf(w,
				`{"number":42,"title":"Add PlumeDiff","body":"Hello PR body","state":"open","draft":false,"additions":2,"deletions":1,"changed_files":1,"html_url":"%s/acme/plume/pull/42","user":{"login":"bob"},"head":{"ref":"feat/diff","sha":"abc1234567"},"base":{"ref":"main"},"updated_at":"2026-12-23T08:00:00Z","created_at":"2026-12-23T06:00:00Z"}`,
				baseURL)
		case strings.HasSuffix(r.URL.Path, "/pulls/42/files"):
			_, _ = io.WriteString(w, `[{"filename":"diff.go","status":"modified","additions":2,"deletions":1,"patch":"@@ -1,1 +1,2 @@\n-old()\n+new()\n+more()"}]`)
		case strings.HasSuffix(r.URL.Path, "/pulls/42/reviews") && r.Method == http.MethodPost:
			reviewSubmitted.Store(true)
			_, _ = io.WriteString(w, `{"id":99}`)
		case strings.HasSuffix(r.URL.Path, "/pulls/42/reviews"):
			_, _ = io.WriteString(w, `[{"id":1,"state":"COMMENTED","body":"Looks neat","user":{"login":"carol"},"submitted_at":"2026-12-23T07:00:00Z"}]`)
		case strings.HasSuffix(r.URL.Path, "/pulls/42/commits"):
			_, _ = io.WriteString(w, `[{"sha":"abc1234567","commit":{"message":"feat: add PlumeDiff","author":{"name":"Bob","date":"2026-12-23T06:30:00Z"}}}]`)
		case strings.HasSuffix(r.URL.Path, "/issues/42/comments"):
			_, _ = io.WriteString(w, `[]`)
		case strings.HasSuffix(r.URL.Path, "/pulls/42/comments"):
			_, _ = io.WriteString(w, `[]`)
		case strings.Contains(r.URL.Path, "/commits/abc1234567/check-runs"):
			_, _ = io.WriteString(w, `{"check_runs":[{"name":"ci/test","status":"completed","conclusion":"success"}]}`)
		case strings.Contains(r.URL.Path, "/commits/abc1234567/status"):
			_, _ = io.WriteString(w, `{"statuses":[]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	defer ts.Close()
	baseURL = ts.URL

	seededAcct := Account{
		ID:       acctID,
		Platform: PlatformGitHub,
		BaseURL:  ts.URL,
		Label:    "Corp",
		Username: "alice",
		Enabled:  true,
	}
	sealedVal := testCustomSealPrefix + base64.StdEncoding.EncodeToString([]byte(pat))

	var sealCalls, unsealCalls atomic.Int32
	srv, manifest := NewServer(pluginapi.Identity{})
	if manifest.ID != PluginID {
		t.Fatalf("unexpected manifest id %q", manifest.ID)
	}
	opts := []plugintest.Option{
		plugintest.WithAllCapabilities(),
		plugintest.WithStore(map[string]any{
			accountsKVKey:          accountsKVDoc{Version: 1, Accounts: []Account{seededAcct}},
			SealedTokenKey(acctID): sealedVal,
		}),
	}
	opts = append(opts, newTrackedSecretHandlers(&sealCalls, &unsealCalls)...)
	h := plugintest.New(t, srv, opts...)

	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: RailPageID,
		SlotID:    RailPageID,
		Kind:      pluginapi.UISlotPage,
		MountSeq:  1,
	}); err != nil {
		t.Fatalf("MountUI page failed: %v", err)
	}
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: PageSidebarSlotID,
		SlotID:    PageSidebarSlotID,
		Kind:      pluginapi.UISlotPageSidebar,
		MountSeq:  2,
	}); err != nil {
		t.Fatalf("MountUI sidebar failed: %v", err)
	}

	listRaw, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: PageSidebarSlotID,
		Method:    rpcPRList,
		Args:      json.RawMessage(`{"refresh":true}`),
	})
	if err != nil {
		t.Fatalf("pr.list failed: %v", err)
	}
	var listResp PRListResponse
	if err := json.Unmarshal(listRaw.Result, &listResp); err != nil || len(listResp.Items) != 1 {
		t.Fatalf("unexpected list response: %+v err=%v", listResp, err)
	}
	itemID := listResp.Items[0].ID

	// 1. 侧栏触发 pr.select 必须向已挂载的 page 与 page_sidebar 广播 pr.selected 事件。
	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: PageSidebarSlotID,
		Method:    rpcPRSelect,
		Args:      mustMarshalJSON(t, PRSelectRequest{ItemID: itemID}),
	}); err != nil {
		t.Fatalf("pr.select failed: %v", err)
	}
	foundPageSelected := false
	for _, pub := range h.PublishedUIs() {
		if pub.SurfaceID == RailPageID && pub.Event == eventPRSelected && strings.Contains(string(pub.Payload), itemID) {
			foundPageSelected = true
		}
	}
	if !foundPageSelected {
		t.Fatal("expected pr.selected event broadcast to mounted page surface")
	}

	// 2. pr.detail + pr.patch + pr.detail_meta 正常返回。
	detRaw, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: RailPageID,
		Method:    rpcPRDetail,
		Args:      mustMarshalJSON(t, PRDetailRequest{ItemID: itemID}),
	})
	if err != nil {
		t.Fatalf("pr.detail failed: %v", err)
	}
	var detResp PRDetailResponse
	if err := json.Unmarshal(detRaw.Result, &detResp); err != nil || len(detResp.Files) != 1 {
		t.Fatalf("unexpected detail response: %+v err=%v", detResp, err)
	}

	patchRaw, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: RailPageID,
		Method:    rpcPRPatch,
		Args:      mustMarshalJSON(t, PRPatchRequest{ItemID: itemID, FilePath: "diff.go"}),
	})
	if err != nil {
		t.Fatalf("pr.patch failed: %v", err)
	}
	var patchResp PRPatchResponse
	if err := json.Unmarshal(patchRaw.Result, &patchResp); err != nil || !strings.Contains(patchResp.Patch, "+new()") {
		t.Fatalf("unexpected patch response: %+v err=%v", patchResp, err)
	}

	// 3. pr.action：批准审查与生成 Agent 提示词。
	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: RailPageID,
		Method:    rpcPRAction,
		Args:      mustMarshalJSON(t, PRActionRequest{ItemID: itemID, ActionID: prActionApprove, Body: "LGTM"}),
	}); err != nil {
		t.Fatalf("pr.action approve failed: %v", err)
	}
	if !reviewSubmitted.Load() {
		t.Fatal("expected review POST sent to forge server")
	}

	promptRaw, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: RailPageID,
		Method:    rpcPRAction,
		Args:      mustMarshalJSON(t, PRActionRequest{ItemID: itemID, ActionID: prActionReviewAgent}),
	})
	if err != nil {
		t.Fatalf("pr.action review_with_agent failed: %v", err)
	}
	var actResp PRActionResponse
	if err := json.Unmarshal(promptRaw.Result, &actResp); err != nil || !strings.Contains(actResp.PromptText, "read_pull_request") {
		t.Fatalf("unexpected review_with_agent prompt: %+v err=%v", actResp, err)
	}

	// 4. read_pull_request 只读工具端到端正常返回。
	toolOut, err := h.CallTool(ToolReadPullRequest, map[string]any{
		"account_id": acctID,
		"repo":       "acme/plume",
		"number":     42,
	})
	if err != nil || toolOut.Result.IsError || !strings.Contains(toolOut.Result.Content, "Add PlumeDiff") {
		t.Fatalf("read_pull_request failed: res=%+v err=%v", toolOut.Result, err)
	}
}

func TestQueryRepoHeadReadsLocalGitDirAndWorktree(t *testing.T) {
	// 1. 普通 .git 目录（从子目录向上查找）
	repoRoot := t.TempDir()
	dotGit := filepath.Join(repoRoot, ".git")
	if err := os.MkdirAll(filepath.Join(repoRoot, "sub", "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dotGit, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dotGit, "HEAD"), []byte("ref: refs/heads/feat/chat-pane\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCfg := "[core]\n\trepositoryformatversion = 0\n[remote \"origin\"]\n\turl = git@github.com:acme/plume.git\n"
	if err := os.WriteFile(filepath.Join(dotGit, "config"), []byte(gitCfg), 0o644); err != nil {
		t.Fatal(err)
	}

	svc := NewService(nil)
	info, ok := svc.QueryRepoHead(context.Background(), nil, filepath.Join(repoRoot, "sub", "dir"))
	if !ok || info.Branch != "feat/chat-pane" || info.OriginURL != "git@github.com:acme/plume.git" {
		t.Fatalf("unexpected normal repo head: ok=%v info=%+v", ok, info)
	}

	// 2. Git worktree（.git 文件指向 worktree gitdir + commondir 指向公共 config）
	wtRoot := t.TempDir()
	wtGitDir := filepath.Join(dotGit, "worktrees", "wt-1")
	if err := os.MkdirAll(wtGitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtGitDir, "HEAD"), []byte("ref: refs/heads/fix/worktree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtGitDir, "commondir"), []byte("../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtRoot, ".git"), []byte("gitdir: "+wtGitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	wtInfo, ok := svc.QueryRepoHead(context.Background(), nil, wtRoot)
	if !ok || wtInfo.Branch != "fix/worktree" || wtInfo.OriginURL != "git@github.com:acme/plume.git" {
		t.Fatalf("unexpected worktree repo head: ok=%v info=%+v", ok, wtInfo)
	}

	// 3. 非 Git 目录静默返回 false
	if _, ok := svc.QueryRepoHead(context.Background(), nil, t.TempDir()); ok {
		t.Fatal("expected non-git dir to return ok=false")
	}
}

func TestPRAssistantSessionEnsureRecoverAndLaunch(t *testing.T) {
	srv, manifest := NewServer(pluginapi.Identity{})
	var hasRead, hasSub, hasGit bool
	for _, c := range manifest.Capabilities {
		switch c.Name {
		case pluginapi.CapSessionsRead:
			hasRead = true
		case pluginapi.CapSessionsSubsession:
			hasSub = true
		case pluginapi.CapWorkspaceGit:
			hasGit = true
		}
	}
	if !hasRead || !hasSub || hasGit {
		t.Fatalf("unexpected PR capabilities: read=%v sub=%v git=%v", hasRead, hasSub, hasGit)
	}

	var (
		mu       sync.Mutex
		sessions = map[string]struct {
			owner    string
			archived bool
		}{}
		launchCalls int
	)
	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsRead, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			mu.Lock()
			defer mu.Unlock()
			switch req.Action {
			case "list":
				var list []map[string]any
				for id, st := range sessions {
					list = append(list, map[string]any{"id": id, "owner": st.owner, "archived": st.archived})
				}
				raw, _ := json.Marshal(map[string]any{"sessions": list})
				return pluginapi.CapabilityResult{Data: raw}, nil
			case "get":
				var in struct {
					SessionID string `json:"sessionId"`
				}
				_ = json.Unmarshal(req.Payload, &in)
				st, ok := sessions[in.SessionID]
				if !ok {
					return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeNotFound, "not found")
				}
				raw, _ := json.Marshal(map[string]any{"session": map[string]any{"id": in.SessionID, "owner": st.owner, "archived": st.archived}})
				return pluginapi.CapabilityResult{Data: raw}, nil
			default:
				return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "unexpected action")
			}
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsSubsession, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			var in pluginapi.SubsessionLaunchRequest
			_ = json.Unmarshal(req.Payload, &in)
			if in.Owner != PluginID || in.StartTurn {
				return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "unexpected launch params")
			}
			mu.Lock()
			launchCalls++
			sid := fmt.Sprintf("pr-sess-%d", launchCalls)
			sessions[sid] = struct {
				owner    string
				archived bool
			}{owner: PluginID, archived: false}
			mu.Unlock()
			raw, _ := json.Marshal(pluginapi.SubsessionLaunchResponse{OK: true, SessionID: sid})
			return pluginapi.CapabilityResult{Data: raw}, nil
		}),
	)

	resp1, err := h.CallUIRPC(pluginapi.UIRPCRequest{SurfaceID: RailPageID, Method: rpcPRAssistantEnsure, Args: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatalf("pr.assistant.ensure #1: %v", err)
	}
	if !strings.Contains(string(resp1.Result), `"assistantSessionId":"pr-sess-1"`) {
		t.Fatalf("unexpected ensure #1 result: %s", resp1.Result)
	}

	// 二次调用应复用已持久化且活跃的归属会话，不再重复创建。
	resp2, err := h.CallUIRPC(pluginapi.UIRPCRequest{SurfaceID: RailPageID, Method: rpcPRAssistantEnsure, Args: json.RawMessage(`{}`)})
	if err != nil || !strings.Contains(string(resp2.Result), `"assistantSessionId":"pr-sess-1"`) || launchCalls != 1 {
		t.Fatalf("expected reuse of pr-sess-1 (launches=%d), got %s err=%v", launchCalls, resp2.Result, err)
	}
}

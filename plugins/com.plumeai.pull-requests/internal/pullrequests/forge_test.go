// forge_test.go 验证四大代码托管平台（GitHub/GitLab/Gitea/Gitee）客户端解析、安全护栏（禁重定向/响应限流/脱敏）与 Diff 截断。
package pullrequests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func mockJSONResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestForgeSecurityNoRedirectSizeLimitRedactionAndNoDirectSocket(t *testing.T) {
	const pat = "ghp_super_secret_token_9876543210abcd"

	// 1. 无 Host 且无自定义 Transport 时严禁直连外网 Socket，必须显式拒绝。
	noNetClient, err := NewForgeClient(ClientOptions{
		Account: Account{ID: "a0", Platform: PlatformGitHub, BaseURL: "https://github.com"},
		Token:   pat,
	})
	if err != nil {
		t.Fatalf("NewForgeClient failed: %v", err)
	}
	if _, err := noNetClient.Verify(context.Background()); err == nil {
		t.Fatal("expected error when both Host and Transport are nil")
	}

	// 2. 强制阻断 3xx 重定向并返回 ErrRedirectBlocked。
	for _, code := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect} {
		rtRedirect := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: code,
				Header:     http.Header{"Location": []string{"https://evil.example/steal"}},
				Body:       io.NopCloser(strings.NewReader("")),
			}, nil
		})
		cl, err := NewForgeClient(ClientOptions{
			Account:   Account{ID: "a1", Platform: PlatformGitHub, BaseURL: "https://ghe.example.com"},
			Token:     pat,
			Transport: rtRedirect,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cl.Verify(context.Background()); !errors.Is(err, ErrRedirectBlocked) {
			t.Fatalf("HTTP %d expected ErrRedirectBlocked, got %v", code, err)
		}
	}

	// 3. JSON 响应超过 8 MiB 必须返回 ErrResponseTooLarge。
	rtHuge := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("a"), int(MaxJSONBytes)+1024))),
		}, nil
	})
	clHuge, _ := NewForgeClient(ClientOptions{
		Account:   Account{ID: "a2", Platform: PlatformGitHub, BaseURL: "https://ghe.example.com"},
		Token:     pat,
		Transport: rtHuge,
	})
	if _, err := clHuge.Verify(context.Background()); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("expected ErrResponseTooLarge, got %v", err)
	}

	// 4. 平台错误正文中的 PAT 与常见凭据前缀必须全脱敏。
	rtLeak := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		msg := `{"message":"bad token ` + pat + ` gho_1234567890abcdef1234 glpat-abcdef1234567890 Bearer tok_abcdef12345 PRIVATE-TOKEN: priv_secret_12345"}`
		return mockJSONResp(http.StatusForbidden, msg), nil
	})
	clLeak, _ := NewForgeClient(ClientOptions{
		Account:   Account{ID: "a3", Platform: PlatformGitHub, BaseURL: "https://ghe.example.com"},
		Token:     pat,
		Transport: rtLeak,
	})
	_, err = clLeak.Verify(context.Background())
	if err == nil {
		t.Fatal("expected HTTP 403 error")
	}
	for _, secret := range []string{pat, "gho_1234567890abcdef1234", "glpat-abcdef1234567890", "tok_abcdef12345", "priv_secret_12345"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("secret %q leaked in error: %v", secret, err)
		}
	}
}

func TestNormalizeBaseURLAndRemoteMatching(t *testing.T) {
	got, err := NormalizeBaseURL(PlatformGitLab, "git.corp.example/gitlab/?foo=1#frag")
	if err != nil || got != "https://git.corp.example/gitlab" {
		t.Fatalf("NormalizeBaseURL unexpected: got=%q err=%v", got, err)
	}
	if _, err := NormalizeBaseURL(PlatformGitHub, "javascript:alert(1)"); err == nil {
		t.Fatal("expected javascript: scheme rejected")
	}
	if _, err := NormalizeBaseURL(PlatformGitHub, "file:///etc/passwd"); err == nil {
		t.Fatal("expected file:// scheme rejected")
	}
	if !MatchRemoteToPR("git@github.com:Org/Repo.git", "https://github.com", "org/repo") {
		t.Fatal("expected SSH remote to match GitHub repo")
	}
	if !MatchRemoteToPR("https://git.corp.example/gitlab/team/sub/srv.git", "https://git.corp.example/gitlab", "team/sub/srv") {
		t.Fatal("expected GitLab subpath + subgroup remote to match")
	}
	if MatchRemoteToPR("https://other.example/org/repo.git", "https://github.com", "org/repo") {
		t.Fatal("different host must not match")
	}
}

func TestDiffHardCap300FilesAnd4000Lines(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 310; i++ {
		fmt.Fprintf(&b, "diff --git a/f%d.go b/f%d.go\n--- a/f%d.go\n+++ b/f%d.go\n@@ -1,1 +1,2 @@\n+line\n", i, i, i, i)
	}
	diff := ParseUnifiedDiff(b.String())
	if !diff.TruncatedFiles || diff.TotalFiles != 310 || len(diff.Files) != MaxDiffFiles {
		t.Fatalf("expected 300/310 files, got len=%d total=%d trunc=%v", len(diff.Files), diff.TotalFiles, diff.TruncatedFiles)
	}

	var big strings.Builder
	big.WriteString("diff --git a/big.go b/big.go\n--- a/big.go\n+++ b/big.go\n@@ -1,1 +1,4050 @@\n")
	for i := 0; i < 4050; i++ {
		fmt.Fprintf(&big, "+line %d\n", i)
	}
	diffBig := ParseUnifiedDiff(big.String())
	if len(diffBig.Files) != 1 || !diffBig.Files[0].TruncatedLines {
		t.Fatalf("expected line truncation at 4000, got %+v", diffBig.Files)
	}
	if gotLines := len(strings.Split(diffBig.Files[0].Patch, "\n")); gotLines != MaxDiffLinesPerFile {
		t.Fatalf("expected %d lines, got %d", MaxDiffLinesPerFile, gotLines)
	}
}

func TestFourPlatformsFullFlows(t *testing.T) {
	ctx := context.Background()

	// 1. GitHub Enterprise：三分组、检查状态、单文件补丁与审查/评论写回。
	var ghCommentPosted bool
	ghRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Path == "/api/v3/user":
			return mockJSONResp(200, `{"login":"alice","name":"Alice"}`), nil
		case r.URL.Path == "/api/v3/search/issues":
			q := r.URL.Query().Get("q")
			if strings.Contains(q, "review-requested") {
				return mockJSONResp(200, `{"items":[{"number":10,"title":"Fix race","state":"open","html_url":"https://ghe.example/org/app/pull/10","repository_url":"https://ghe.example/api/v3/repos/org/app","user":{"login":"bob"}}]}`), nil
			}
			if strings.Contains(q, "author:@me") {
				return mockJSONResp(200, `{"items":[{"number":11,"title":"My PR","state":"open","html_url":"https://ghe.example/org/app/pull/11","repository_url":"https://ghe.example/api/v3/repos/org/app","user":{"login":"alice"}}]}`), nil
			}
			return mockJSONResp(200, `{"items":[]}`), nil
		case r.URL.Path == "/api/v3/repos/org/app/pulls/11":
			if r.Header.Get("Accept") == "application/vnd.github.v3.diff" {
				return mockJSONResp(200, "diff --git a/a.go b/a.go\n@@ -1 +1 @@\n-old\n+new\n"), nil
			}
			return mockJSONResp(200, `{"number":11,"title":"My PR","body":"desc","state":"open","head":{"ref":"feat/x","sha":"abc"},"base":{"ref":"main"},"user":{"login":"alice"}}`), nil
		case strings.Contains(r.URL.Path, "/check-runs"):
			return mockJSONResp(200, `{"check_runs":[{"name":"CI","status":"completed","conclusion":"success"}]}`), nil
		case strings.HasSuffix(r.URL.Path, "/comments") && r.Method == "POST":
			ghCommentPosted = true
			return mockJSONResp(201, `{"id":99}`), nil
		case strings.HasSuffix(r.URL.Path, "/comments"):
			return mockJSONResp(200, `[{"id":1,"body":"nice","user":{"login":"bob"}}]`), nil
		case strings.HasSuffix(r.URL.Path, "/reviews") && r.Method == "POST":
			return mockJSONResp(200, `{"id":1}`), nil
		default:
			return mockJSONResp(404, `{"message":"not found"}`), nil
		}
	})
	gh, _ := NewForgeClient(ClientOptions{
		Account:   Account{ID: "gh1", Platform: PlatformGitHub, BaseURL: "https://ghe.example"},
		Token:     "ghp_testtoken1234567890",
		Transport: ghRT,
	})
	id, err := gh.Verify(ctx)
	if err != nil || id.Username != "alice" {
		t.Fatalf("gh verify failed: %+v %v", id, err)
	}
	prs, err := gh.ListPRs(ctx, "alice")
	if err != nil || len(prs) != 2 {
		t.Fatalf("gh list failed: len=%d err=%v", len(prs), err)
	}
	patchFile, err := gh.GetFilePatch(ctx, "org/app", 11, "a.go")
	if err != nil || !strings.Contains(patchFile.Patch, "+new") {
		t.Fatalf("gh GetFilePatch failed: %+v err=%v", patchFile, err)
	}
	if err := gh.SubmitReview(ctx, ReviewRequest{RepoFullName: "org/app", Number: 10, Action: ActionRequestChanges, Body: "   "}); err == nil {
		t.Fatal("request changes must reject empty reason")
	}
	if err := gh.SubmitReview(ctx, ReviewRequest{RepoFullName: "org/app", Number: 10, Action: ActionRequestChanges, Body: "请补测试"}); err != nil {
		t.Fatalf("gh request changes failed: %v", err)
	}
	if err := gh.AddComment(ctx, "org/app", 10, "已跟进"); err != nil || !ghCommentPosted {
		t.Fatalf("gh AddComment failed: posted=%v err=%v", ghCommentPosted, err)
	}

	// 2. GitLab（实例子路径 /gitlab + 多级子组 org/sub/srv + 过滤 system notes）。
	glRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Path == "/gitlab/api/v4/user":
			return mockJSONResp(200, `{"username":"gluser","name":"GL"}`), nil
		case r.URL.Path == "/gitlab/api/v4/merge_requests":
			if strings.Contains(r.URL.RawQuery, "created_by_me") {
				return mockJSONResp(200, `[{"iid":7,"title":"Subgroup MR","state":"opened","source_branch":"feat/sub","target_branch":"main","web_url":"https://git.corp/gitlab/org/sub/srv/-/merge_requests/7","references":{"full":"org/sub/srv!7"},"author":{"username":"gluser"},"head_pipeline":{"status":"success"}}]`), nil
			}
			return mockJSONResp(200, `[]`), nil
		case r.URL.RawPath == "/gitlab/api/v4/projects/org%2Fsub%2Fsrv/merge_requests/7":
			return mockJSONResp(200, `{"iid":7,"title":"Subgroup MR","description":"body","state":"opened","source_branch":"feat/sub","target_branch":"main","references":{"full":"org/sub/srv!7"},"author":{"username":"gluser"}}`), nil
		case strings.HasSuffix(r.URL.RawPath, "/diffs"):
			return mockJSONResp(200, `[{"old_path":"a.go","new_path":"a.go","diff":"@@ -1 +1 @@\n-a\n+b"}]`), nil
		case strings.HasSuffix(r.URL.RawPath, "/notes") && r.Method == "POST":
			return mockJSONResp(201, `{"id":3}`), nil
		case strings.HasSuffix(r.URL.RawPath, "/notes"):
			return mockJSONResp(200, `[{"id":1,"body":"<ul><li>sys</li></ul>","system":true,"author":{"username":"gluser"}},{"id":2,"body":"LGTM","system":false,"author":{"username":"alice"}}]`), nil
		case strings.HasSuffix(r.URL.RawPath, "/approvals"):
			return mockJSONResp(200, `{"approved":true,"approved_by":[{"user":{"username":"alice"}}]}`), nil
		case strings.HasSuffix(r.URL.RawPath, "/commits"):
			return mockJSONResp(200, `[{"id":"b3201ea012345","short_id":"b3201ea","title":"feat: init","author_name":"gluser","created_at":"2026-12-07T08:00:00Z"}]`), nil
		default:
			return mockJSONResp(404, `{}`), nil
		}
	})
	gl, _ := NewForgeClient(ClientOptions{
		Account:   Account{ID: "gl1", Platform: PlatformGitLab, BaseURL: "https://git.corp/gitlab"},
		Token:     "glpat-token1234567890",
		Transport: glRT,
	})
	glPRs, err := gl.ListPRs(ctx, "gluser")
	if err != nil || len(glPRs) != 1 || glPRs[0].RepoFullName != "org/sub/srv" || glPRs[0].Checks != CheckSuccess {
		t.Fatalf("gitlab subgroup failed: %+v err=%v", glPRs, err)
	}
	glDet, err := gl.GetPRDetail(ctx, "org/sub/srv", 7, PRDetailOptions{IncludeDiff: true, IncludeComments: true})
	if err != nil || len(glDet.Diff.Files) != 1 || len(glDet.Comments) != 1 || glDet.Comments[0].Body != "LGTM" {
		t.Fatalf("gitlab detail mismatch: %+v err=%v", glDet, err)
	}
	glPatch, err := gl.GetFilePatch(ctx, "org/sub/srv", 7, "a.go")
	if err != nil || !strings.Contains(glPatch.Patch, "+b") {
		t.Fatalf("gitlab GetFilePatch failed: %+v err=%v", glPatch, err)
	}
	if err := gl.AddComment(ctx, "org/sub/srv", 7, "looks good"); err != nil {
		t.Fatalf("gitlab AddComment failed: %v", err)
	}

	// 3. Gitee（扫描最近推送最多 20 仓，无 reviewed 组）。
	var scannedRepos atomic.Int32
	geRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Path == "/api/v5/user":
			return mockJSONResp(200, `{"login":"mayun"}`), nil
		case r.URL.Path == "/api/v5/user/repos":
			var arr []string
			for i := 0; i < 25; i++ {
				arr = append(arr, fmt.Sprintf(`{"full_name":"team/r%d"}`, i))
			}
			return mockJSONResp(200, "["+strings.Join(arr, ",")+"]"), nil
		case strings.HasSuffix(r.URL.Path, "/pulls"):
			scannedRepos.Add(1)
			if strings.Contains(r.URL.Path, "/r0/") {
				return mockJSONResp(200, `[{"number":3,"title":"Gitee PR","state":"open","user":{"login":"other"},"testers":[{"login":"mayun"}],"head":{"ref":"dev"},"base":{"ref":"master"}}]`), nil
			}
			return mockJSONResp(200, `[]`), nil
		case strings.HasSuffix(r.URL.Path, "/pulls/3/files"):
			return mockJSONResp(200, `[{"filename":"g.go","status":"modified","patch":{"diff":"@@ -1 +1 @@\n-x\n+y"}}]`), nil
		default:
			return mockJSONResp(404, `{}`), nil
		}
	})
	ge, _ := NewForgeClient(ClientOptions{
		Account:   Account{ID: "ge1", Platform: PlatformGitee, BaseURL: "https://gitee.com"},
		Token:     "gitee-secret-token",
		Transport: geRT,
	})
	gePRs, err := ge.ListPRs(ctx, "mayun")
	if err != nil || scannedRepos.Load() != giteeMaxRecentRepos || len(gePRs) != 1 || !gePRs[0].HasGroup(GroupWaitingReview) || gePRs[0].HasGroup(GroupReviewed) {
		t.Fatalf("gitee list failed: scanned=%d prs=%+v err=%v", scannedRepos.Load(), gePRs, err)
	}
	gePatch, err := ge.GetFilePatch(ctx, "team/r0", 3, "g.go")
	if err != nil || !strings.Contains(gePatch.Patch, "+y") {
		t.Fatalf("gitee GetFilePatch failed: %+v err=%v", gePatch, err)
	}

	// 4. Gitea / Forgejo（自建子路径 + token 鉴权）。
	gtRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "token gitea-secret-token" {
			return mockJSONResp(401, `{"message":"bad auth"}`), nil
		}
		switch {
		case r.URL.Path == "/git/api/v1/user":
			return mockJSONResp(200, `{"login":"forgeuser"}`), nil
		case r.URL.Path == "/git/api/v1/repos/issues/search":
			if strings.Contains(r.URL.RawQuery, "reviewed=true") {
				return mockJSONResp(200, `[{"number":5,"title":"Forgejo PR","state":"open","repository":{"full_name":"acme/core"},"user":{"login":"someone"}}]`), nil
			}
			return mockJSONResp(200, `[]`), nil
		case r.URL.Path == "/git/api/v1/repos/acme/core/pulls/5.diff":
			return mockJSONResp(200, "diff --git a/c.go b/c.go\n@@ -1 +1 @@\n-1\n+2\n"), nil
		default:
			return mockJSONResp(404, `{}`), nil
		}
	})
	gt, _ := NewForgeClient(ClientOptions{
		Account:   Account{ID: "gt1", Platform: PlatformGitea, BaseURL: "https://code.corp/git"},
		Token:     "gitea-secret-token",
		Transport: gtRT,
	})
	gtPRs, err := gt.ListPRs(ctx, "forgeuser")
	if err != nil || len(gtPRs) != 1 || !gtPRs[0].HasGroup(GroupReviewed) {
		t.Fatalf("gitea list failed: %+v err=%v", gtPRs, err)
	}
	gtPatch, err := gt.GetFilePatch(ctx, "acme/core", 5, "c.go")
	if err != nil || !strings.Contains(gtPatch.Patch, "+2") {
		t.Fatalf("gitea GetFilePatch failed: %+v err=%v", gtPatch, err)
	}
}

func TestDirectHTTPBlocksRedirectsAndPaginationErrors(t *testing.T) {
	ctx := context.Background()

	fullDiff := "diff --git a/big.go b/big.go\n--- a/big.go\n+++ a/big.go\n@@ -1 +1 @@\n-old\n+" + strings.Repeat("x", 1200) + "\n"
	redirTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example/steal", http.StatusFound)
	}))
	defer redirTS.Close()

	clRedir, err := NewForgeClient(ClientOptions{
		Account: Account{ID: "a-redir", Platform: PlatformGitHub, BaseURL: redirTS.URL},
		Token:   "ghp_test1234567890",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := clRedir.Verify(ctx); !errors.Is(err, ErrRedirectBlocked) {
		t.Fatalf("expected ErrRedirectBlocked over direct HTTP, got %v", err)
	}

	makeSearchJSON := func(baseURL string, startNum, count int) string {
		var sb strings.Builder
		sb.WriteString(`{"items":[`)
		for i := 0; i < count; i++ {
			if i > 0 {
				sb.WriteByte(',')
			}
			n := startNum + i
			fmt.Fprintf(&sb,
				`{"number":%d,"title":"Enterprise PR #%d","state":"open","updated_at":"2026-12-15T00:00:00Z","html_url":"%s/acme/core/pull/%d","repository_url":"%s/api/v3/repos/acme/core","user":{"login":"alice"}}`,
				n, n, baseURL, n, baseURL)
		}
		sb.WriteString(`]}`)
		return sb.String()
	}

	var ent1URL string
	ent1TS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/user"):
			_, _ = io.WriteString(w, `{"login":"alice","name":"Alice"}`)
		case strings.HasSuffix(r.URL.Path, "/pulls/11") && r.Header.Get("Accept") == "application/vnd.github.v3.diff":
			_, _ = io.WriteString(w, fullDiff)
		case strings.Contains(r.URL.Path, "/search/issues"):
			q := r.URL.RawQuery
			switch {
			case strings.Contains(q, "review-requested"):
				_, _ = io.WriteString(w, makeSearchJSON(ent1URL, 1, 100))
			case strings.Contains(q, "reviewed-by"):
				_, _ = io.WriteString(w, makeSearchJSON(ent1URL, 201, 10))
			case strings.Contains(q, "author"):
				_, _ = io.WriteString(w, makeSearchJSON(ent1URL, 101, 100))
			default:
				_, _ = io.WriteString(w, `{"items":[]}`)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	defer ent1TS.Close()
	ent1URL = ent1TS.URL

	clDiff, err := NewForgeClient(ClientOptions{
		Account: Account{ID: "a-diff", Platform: PlatformGitHub, BaseURL: ent1TS.URL},
		Token:   "ghp_test1234567890",
	})
	if err != nil {
		t.Fatal(err)
	}
	gotPatch, err := clDiff.GetFilePatch(ctx, "org/app", 11, "big.go")
	if err != nil || !strings.Contains(gotPatch.Patch, strings.Repeat("x", 1200)) {
		t.Fatalf("expected direct diff patch fetched, got %+v err=%v", gotPatch, err)
	}

	var failSecondAcct atomic.Bool
	ent2TS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/user"):
			_, _ = io.WriteString(w, `{"login":"bob","name":"Bob"}`)
		case strings.Contains(r.URL.Path, "/search/issues"):
			if failSecondAcct.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"message":"upstream down"}`)
				return
			}
			_, _ = io.WriteString(w, `{"items":[]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	defer ent2TS.Close()

	var sealCnt, unsealCnt atomic.Int32
	srv, _ := NewServer(pluginapi.Identity{})
	opts := append([]plugintest.Option{plugintest.WithAllCapabilities()}, newTrackedSecretHandlers(&sealCnt, &unsealCnt)...)
	h := plugintest.New(t, srv, opts...)

	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: settingsSlotID,
		Method:    rpcAccountsSave,
		Args:      mustMarshalJSON(t, map[string]any{"platform": "github", "baseUrl": ent1TS.URL, "token": "ghp_ent_1234567890", "label": "Corp GHE", "enabled": true}),
	}); err != nil {
		t.Fatalf("save primary enterprise account failed: %v", err)
	}
	save2, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: settingsSlotID,
		Method:    rpcAccountsSave,
		Args:      mustMarshalJSON(t, map[string]any{"platform": "github", "baseUrl": ent2TS.URL, "token": "ghp_err_1234567890", "label": "Err GHE", "enabled": true}),
	})
	if err != nil {
		t.Fatalf("save failing enterprise account failed: %v", err)
	}
	var saved2 struct {
		Accounts []struct {
			ID      string `json:"id"`
			BaseURL string `json:"baseUrl"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal(save2.Result, &saved2); err != nil {
		t.Fatalf("decode saved secondary account: %s err=%v", save2.Result, err)
	}
	acct2ID := ""
	for _, a := range saved2.Accounts {
		if a.BaseURL == ent2TS.URL {
			acct2ID = a.ID
		}
	}
	if acct2ID == "" {
		t.Fatalf("missing secondary account ID in %s", save2.Result)
	}

	failSecondAcct.Store(true)
	page0Resp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: RailPageID,
		Method:    rpcPRList,
		Args:      json.RawMessage(`{"limit":200,"refresh":true}`),
	})
	if err != nil {
		t.Fatalf("list page 0 failed: %v", err)
	}
	var p0 PRListResponse
	if err := json.Unmarshal(page0Resp.Result, &p0); err != nil {
		t.Fatalf("decode page 0: %v", err)
	}
	if len(p0.Items) != 200 || !p0.HasMore || p0.NextCursor != "200" || p0.Total != 210 {
		t.Fatalf("unexpected page 0 pagination: len=%d hasMore=%v cursor=%q total=%d", len(p0.Items), p0.HasMore, p0.NextCursor, p0.Total)
	}

	page1Resp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: RailPageID,
		Method:    rpcPRList,
		Args:      json.RawMessage(`{"limit":200,"cursor":"200"}`),
	})
	if err != nil {
		t.Fatalf("list page 1 failed: %v", err)
	}
	var p1 PRListResponse
	if err := json.Unmarshal(page1Resp.Result, &p1); err != nil {
		t.Fatalf("decode page 1: %v", err)
	}
	if len(p1.Items) != 10 || p1.HasMore {
		t.Fatalf("unexpected page 1 pagination: len=%d hasMore=%v", len(p1.Items), p1.HasMore)
	}

	acctResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: settingsSlotID,
		Method:    rpcAccountsList,
		Args:      json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatalf("pr.accounts.list failed: %v", err)
	}
	var acctList struct {
		AccountErrors map[string]string `json:"accountErrors"`
		FetchedAtUnix int64             `json:"fetchedAtUnix"`
	}
	if err := json.Unmarshal(acctResp.Result, &acctList); err != nil {
		t.Fatalf("decode accounts list: %v", err)
	}
	if acctList.AccountErrors[acct2ID] == "" || acctList.FetchedAtUnix <= 0 {
		t.Fatalf("expected accountErrors & fetchedAtUnix propagated, got %+v", acctList)
	}
}

func TestRepoSegmentPathTraversalBlockedAcrossAllPlatforms(t *testing.T) {
	ctx := context.Background()
	var reqHits atomic.Int32
	trapRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		reqHits.Add(1)
		return mockJSONResp(200, `{}`), nil
	})

	platforms := []Platform{PlatformGitHub, PlatformGitLab, PlatformGitee, PlatformGitea}
	badRepos := []string{
		"",
		"..",
		".",
		"../users",
		"org/..",
		"org/.",
		"org/sub/..",
		"org/./repo",
		"org/repo?admin=1",
		"org/repo#frag",
		"org/repo%2f..",
		"org/repo\\sub",
		"org/re po",
	}

	for _, plat := range platforms {
		cl, err := NewForgeClient(ClientOptions{
			Account:   Account{ID: "acc-" + string(plat), Platform: plat, BaseURL: "https://git.corp.example"},
			Token:     "tok_test_1234567890",
			Transport: trapRT,
		})
		if err != nil {
			t.Fatalf("NewForgeClient(%s): %v", plat, err)
		}
		for _, bad := range badRepos {
			if _, err := cl.GetPRDetail(ctx, bad, 1, PRDetailOptions{}); !errors.Is(err, ErrInvalidRepoOrNumber) {
				t.Fatalf("%s GetPRDetail(%q) expected ErrInvalidRepoOrNumber, got %v", plat, bad, err)
			}
			if _, err := cl.GetFilePatch(ctx, bad, 1, "a.go"); !errors.Is(err, ErrInvalidRepoOrNumber) {
				t.Fatalf("%s GetFilePatch(%q) expected ErrInvalidRepoOrNumber, got %v", plat, bad, err)
			}
			if err := cl.SubmitReview(ctx, ReviewRequest{RepoFullName: bad, Number: 1, Action: ActionApprove}); !errors.Is(err, ErrInvalidRepoOrNumber) {
				t.Fatalf("%s SubmitReview(%q) expected ErrInvalidRepoOrNumber, got %v", plat, bad, err)
			}
		}
	}
	if reqHits.Load() != 0 {
		t.Fatalf("traversal repo inputs must be rejected before issuing any HTTP request, hits=%d", reqHits.Load())
	}
}

func TestLinkLocalAndMetadataBlockedWhileEnterprisePrivateLANAllowed(t *testing.T) {
	blockedURLs := []string{
		"http://169.254.169.254",
		"http://169.254.169.254/latest/meta-data",
		"http://100.100.100.200",
		"http://0.0.0.0:3000",
		"http://[::]:3000",
		"http://[fe80::1]:3000",
		"http://[fe80::1%25en0]:3000",
	}
	for _, raw := range blockedURLs {
		if _, err := NormalizeBaseURL(PlatformGitLab, raw); !errors.Is(err, ErrUnsafeTargetBlocked) {
			t.Fatalf("NormalizeBaseURL(%q) expected ErrUnsafeTargetBlocked, got %v", raw, err)
		}
	}

	allowedEnterprise := []struct {
		raw  string
		want string
	}{
		{"http://127.0.0.1:3000/gitea/", "http://127.0.0.1:3000/gitea"},
		{"https://10.10.20.30/gitlab/", "https://10.10.20.30/gitlab"},
		{"https://192.168.1.50:8443", "https://192.168.1.50:8443"},
	}
	for _, tc := range allowedEnterprise {
		got, err := NormalizeBaseURL(PlatformGitea, tc.raw)
		if err != nil || got != tc.want {
			t.Fatalf("NormalizeBaseURL(%q) = (%q, %v), want (%q, nil)", tc.raw, got, err, tc.want)
		}
	}

	if err := validateForgeDialIP(netip.MustParseAddr("::ffff:169.254.169.254")); !errors.Is(err, ErrUnsafeTargetBlocked) {
		t.Fatalf("IPv4-mapped metadata IP must be blocked, got %v", err)
	}
}

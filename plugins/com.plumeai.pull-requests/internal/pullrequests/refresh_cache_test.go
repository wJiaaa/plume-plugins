// refresh_cache_test.go 验证后台单飞刷新在 UI 卸载后继续完成、取消绝不污染快照、KV 快照冷启动秒开及错误脱敏保旧。
package pullrequests

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestBackgroundRefreshSurvivesSurfaceUnmountAndJoinsInFlight(t *testing.T) {
	const (
		pat    = "glpat-singleflight-test-1234567890"
		acctID = "acc-gl-bg"
	)

	var (
		sealCalls, unsealCalls atomic.Int32
		fetchCalls             atomic.Int32
		inFlightCanceled       atomic.Bool
		startedCnt             atomic.Int32
	)
	allThreeStarted := make(chan struct{})
	releaseFetch := make(chan struct{})

	var baseURL string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/api/v4/merge_requests") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{}`)
			return
		}
		fetchCalls.Add(1)
		if startedCnt.Add(1) == 3 {
			close(allThreeStarted)
		}
		select {
		case <-releaseFetch:
		case <-r.Context().Done():
			inFlightCanceled.Store(true)
			return
		}
		if strings.Contains(r.URL.RawQuery, "reviewer_username=") {
			_, _ = fmt.Fprintf(w,
				`[{"iid":88,"title":"Survive tab switch","state":"opened","source_branch":"feat/bg","target_branch":"main","web_url":"%s/team/app/-/merge_requests/88","references":{"full":"team/app!88"},"author":{"username":"bob"},"updated_at":"2026-12-22T10:00:00Z"}]`,
				baseURL)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	}))
	defer ts.Close()
	baseURL = ts.URL

	seededAcct := Account{
		ID:       acctID,
		Platform: PlatformGitLab,
		BaseURL:  ts.URL,
		Label:    "Corp GitLab",
		Username: "reviewer",
		Enabled:  true,
	}
	sealedVal := testCustomSealPrefix + base64.StdEncoding.EncodeToString([]byte(pat))

	srv, _ := NewServer(pluginapi.Identity{})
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
		SurfaceID: PageSidebarSlotID,
		SlotID:    PageSidebarSlotID,
		Kind:      pluginapi.UISlotPageSidebar,
		MountSeq:  1,
	}); err != nil {
		t.Fatalf("MountUI seq=1 failed: %v", err)
	}

	firstErrCh := make(chan error, 1)
	go func() {
		_, err := h.CallUIRPC(pluginapi.UIRPCRequest{
			SurfaceID: PageSidebarSlotID,
			Method:    rpcPRList,
			Args:      json.RawMessage(`{}`),
		})
		firstErrCh <- err
	}()

	select {
	case <-allThreeStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("GitLab 三组列表请求应并发启动，实际到达=%d", startedCnt.Load())
	}

	if err := h.UnmountUI(pluginapi.UIUnmountBody{
		SurfaceID: PageSidebarSlotID,
		MountSeq:  1,
		Reason:    "view_unmounted",
	}); err != nil {
		t.Fatalf("UnmountUI seq=1 failed: %v", err)
	}
	select {
	case err := <-firstErrCh:
		if err == nil {
			t.Fatal("卸载后旧 pr.list 调用应退出等待")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("等待旧 pr.list 退出超时")
	}
	if inFlightCanceled.Load() {
		t.Fatal("切离页面卸载侧栏绝不得取消正在执行的后台单飞刷新")
	}

	acctRaw, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: settingsSlotID,
		Method:    rpcAccountsList,
		Args:      json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatalf("pr.accounts.list failed: %v", err)
	}
	var acctResp accountsListResponse
	if err := json.Unmarshal(acctRaw.Result, &acctResp); err != nil {
		t.Fatalf("decode accounts list failed: %v", err)
	}
	if len(acctResp.AccountErrors) != 0 {
		t.Fatalf("切页取消绝不得污染 AccountErrors，got=%+v", acctResp.AccountErrors)
	}

	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: PageSidebarSlotID,
		SlotID:    PageSidebarSlotID,
		Kind:      pluginapi.UISlotPageSidebar,
		MountSeq:  2,
	}); err != nil {
		t.Fatalf("MountUI seq=2 failed: %v", err)
	}

	type listOut struct {
		resp pluginapi.UIRPCResponse
		err  error
	}
	secondOutCh := make(chan listOut, 1)
	go func() {
		resp, callErr := h.CallUIRPC(pluginapi.UIRPCRequest{
			SurfaceID: PageSidebarSlotID,
			Method:    rpcPRList,
			Args:      json.RawMessage(`{}`),
		})
		secondOutCh <- listOut{resp: resp, err: callErr}
	}()

	close(releaseFetch)

	var out listOut
	select {
	case out = <-secondOutCh:
	case <-time.After(3 * time.Second):
		t.Fatal("切回后 join 在途单飞刷新超时")
	}
	if out.err != nil {
		t.Fatalf("切回后 pr.list 失败: %v", out.err)
	}
	var listResp PRListResponse
	if err := json.Unmarshal(out.resp.Result, &listResp); err != nil {
		t.Fatalf("decode list failed: %v", err)
	}
	if len(listResp.Items) != 1 || listResp.Items[0].Number != 88 {
		t.Fatalf("期望返回后台单飞刷新结果 MR #88，got=%+v", listResp.Items)
	}
	if got := fetchCalls.Load(); got != 3 {
		t.Fatalf("切回重入应复用在途单飞刷新（共 3 次分组请求），实际=%d", got)
	}
}

func TestSnapshotCacheRestoresOnRestartAndPurgesOnDisable(t *testing.T) {
	const (
		pat    = "ghp_snapshot_cache_secret_1234567890"
		acctID = "acc-cache-1"
	)

	var baseURL string
	var fetch2 atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawQuery, "review-requested") {
			_, _ = fmt.Fprintf(w,
				`{"items":[{"number":77,"title":"Cached PR","state":"open","updated_at":"2026-12-20T08:00:00Z","html_url":"%s/acme/repo/pull/77","repository_url":"%s/api/v3/repos/acme/repo","user":{"login":"bob"}}]}`,
				baseURL, baseURL)
			return
		}
		_, _ = io.WriteString(w, `{"items":[]}`)
	}))
	defer ts.Close()
	baseURL = ts.URL

	seededAcct := Account{
		ID:       acctID,
		Platform: PlatformGitHub,
		BaseURL:  ts.URL,
		Label:    "Work",
		Username: "alice",
		Enabled:  true,
	}
	sealedVal := testCustomSealPrefix + base64.StdEncoding.EncodeToString([]byte(pat))

	var seal1, unseal1 atomic.Int32
	srv1, _ := NewServer(pluginapi.Identity{})
	opts1 := []plugintest.Option{
		plugintest.WithAllCapabilities(),
		plugintest.WithStore(map[string]any{
			accountsKVKey:          accountsKVDoc{Version: 1, Accounts: []Account{seededAcct}},
			SealedTokenKey(acctID): sealedVal,
		}),
	}
	opts1 = append(opts1, newTrackedSecretHandlers(&seal1, &unseal1)...)
	h1 := plugintest.New(t, srv1, opts1...)

	if _, err := h1.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: RailPageID,
		Method:    rpcPRList,
		Args:      json.RawMessage(`{"refresh":true}`),
	}); err != nil {
		t.Fatalf("initial refresh failed: %v", err)
	}
	rawSnap, ok := h1.StoreValue(snapshotCacheKVKey)
	if !ok || !strings.Contains(string(rawSnap), "Cached PR") || strings.Contains(string(rawSnap), pat) {
		t.Fatalf("KV snapshot_cache 应持久化脱敏摘要且绝不含明文 PAT，ok=%v raw=%s", ok, string(rawSnap))
	}

	var snapDoc snapshotCacheKVDoc
	if err := json.Unmarshal(rawSnap, &snapDoc); err != nil {
		t.Fatalf("decode snapshot_cache failed: %v", err)
	}

	ts2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetch2.Add(1)
		_, _ = io.WriteString(w, `{"items":[]}`)
	}))
	defer ts2.Close()

	seededAcct2 := seededAcct
	seededAcct2.BaseURL = ts2.URL
	var seal2, unseal2 atomic.Int32
	srv2, _ := NewServer(pluginapi.Identity{})
	opts2 := []plugintest.Option{
		plugintest.WithAllCapabilities(),
		plugintest.WithStore(map[string]any{
			accountsKVKey:          accountsKVDoc{Version: 1, Accounts: []Account{seededAcct2}},
			SealedTokenKey(acctID): sealedVal,
			snapshotCacheKVKey:     snapDoc,
		}),
	}
	opts2 = append(opts2, newTrackedSecretHandlers(&seal2, &unseal2)...)
	h2 := plugintest.New(t, srv2, opts2...)

	if unseal2.Load() != 0 {
		t.Fatalf("冷启动恢复快照缓存绝不得触发 secrets.unseal，实际=%d", unseal2.Load())
	}
	listRaw, err := h2.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: RailPageID,
		Method:    rpcPRList,
		Args:      json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatalf("cold start cached list failed: %v", err)
	}
	var listResp PRListResponse
	if err := json.Unmarshal(listRaw.Result, &listResp); err != nil {
		t.Fatalf("decode cold list failed: %v", err)
	}
	if len(listResp.Items) != 1 || listResp.Items[0].Number != 77 || fetch2.Load() != 0 {
		t.Fatalf("冷启动应零网络秒返缓存 PR #77，items=%+v fetches=%d", listResp.Items, fetch2.Load())
	}

	if _, err := h2.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: settingsSlotID,
		Method:    rpcAccountsSetEnabled,
		Args:      mustMarshalJSON(t, map[string]any{"id": acctID, "enabled": false}),
	}); err != nil {
		t.Fatalf("disable account failed: %v", err)
	}
	if rawAfter, stillFound := h2.StoreValue(snapshotCacheKVKey); stillFound && strings.Contains(string(rawAfter), "Cached PR") {
		t.Fatalf("停用账号后 snapshot_cache 不得保留该账号旧条目，raw=%s", string(rawAfter))
	}
}

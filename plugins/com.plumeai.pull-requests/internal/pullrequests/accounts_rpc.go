// accounts_rpc.go 实现私有账号管理 RPC（pr.accounts.list/save/set_enabled/delete 与手势导航辅助）、详情元数据 RPC 及同源校验。
package pullrequests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/url"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	rpcAccountsList         = "pr.accounts.list"
	rpcAccountsSave         = "pr.accounts.save"
	rpcAccountsSetEnabled   = "pr.accounts.set_enabled"
	rpcAccountsDelete       = "pr.accounts.delete"
	rpcAccountsOpenPage     = "pr.accounts.open_page"
	rpcAccountsOpenTokenURL = "pr.accounts.open_token_url"
	rpcOpenSettings         = "pr.open_settings"
	rpcDetailMeta           = "pr.detail_meta"

	eventAccountsChanged = "pr.accounts.changed"
)

type accountsListResponse struct {
	Accounts      []AccountView     `json:"accounts"`
	AccountErrors map[string]string `json:"accountErrors,omitempty"`
	FetchedAtUnix int64             `json:"fetchedAtUnix,omitempty"`
}

type accountSaveRequest struct {
	ID       string `json:"id,omitempty"`
	Platform string `json:"platform"`
	BaseURL  string `json:"baseUrl"`
	Label    string `json:"label"`
	Token    string `json:"token,omitempty"`
	Enabled  *bool  `json:"enabled,omitempty"`
}

type accountSetEnabledRequest struct {
	ID      string `json:"id"`
	Enabled *bool  `json:"enabled"`
}

type accountDeleteRequest struct {
	ID string `json:"id"`
}

type accountOpenPageRequest struct {
	SurfaceID    string `json:"surfaceId,omitempty"`
	GestureToken string `json:"gestureToken"`
}

type accountOpenTokenURLRequest struct {
	Platform     string `json:"platform"`
	BaseURL      string `json:"baseUrl,omitempty"`
	SurfaceID    string `json:"surfaceId,omitempty"`
	GestureToken string `json:"gestureToken"`
}

type accountOpenSettingsRequest struct {
	Section      string `json:"section,omitempty"`
	SurfaceID    string `json:"surfaceId,omitempty"`
	GestureToken string `json:"gestureToken"`
}

type prDetailMetaRequest struct {
	AccountID string `json:"accountId"`
	Owner     string `json:"owner"`
	Repo      string `json:"repo"`
	Number    int    `json:"number"`
}

type prDetailMetaReviewer struct {
	Login string `json:"login"`
	State string `json:"state"`
}

type prDetailMetaCommit struct {
	SHA           string `json:"sha"`
	Message       string `json:"message"`
	Author        string `json:"author"`
	CreatedAtUnix int64  `json:"createdAtUnix"`
}

type prDetailMetaResponse struct {
	AccountLabel        string                 `json:"accountLabel"`
	Labels              []string               `json:"labels"`
	Reviewers           []prDetailMetaReviewer `json:"reviewers"`
	Mergeable           string                 `json:"mergeable"`
	CreatedAtUnix       int64                  `json:"createdAtUnix"`
	HeadSHA             string                 `json:"headSha"`
	CommentCount        int                    `json:"commentCount"`
	Commits             []prDetailMetaCommit   `json:"commits"`
	CommentReviewStates map[string]string      `json:"commentReviewStates"`
}

// canonicalAccountOrigin 将托管平台实例地址归一化为 scheme://host:port（默认端口显式化），
// 用于编辑账号省略令牌时阻断跨源复用旧密封凭据。
func canonicalAccountOrigin(platform Platform, rawBaseURL string) (string, error) {
	norm, err := NormalizeBaseURL(platform, rawBaseURL)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(norm)
	if err != nil {
		return "", err
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if (scheme != "http" && scheme != "https") || host == "" {
		return "", ErrInvalidBaseURL
	}
	port := strings.TrimSpace(u.Port())
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return scheme + "://" + net.JoinHostPort(host, port), nil
}

func (s *pluginServer) dispatchAccountsRPC(
	ctx context.Context,
	req pluginapi.UIRPCRequest,
	host *pluginsdk.Host,
) (pluginapi.UIRPCResponse, bool, error) {
	switch strings.TrimSpace(req.Method) {
	case rpcAccountsList:
		resp, err := s.handleAccountsList(req.Args)
		return resp, true, err
	case rpcAccountsSave:
		resp, err := s.handleAccountsSave(ctx, req.Args, host)
		return resp, true, err
	case rpcAccountsSetEnabled:
		resp, err := s.handleAccountsSetEnabled(ctx, req.Args, host)
		return resp, true, err
	case rpcAccountsDelete:
		resp, err := s.handleAccountsDelete(ctx, req.Args, host)
		return resp, true, err
	case rpcAccountsOpenPage:
		resp, err := s.handleAccountsOpenPage(ctx, req.Args, host)
		return resp, true, err
	case rpcAccountsOpenTokenURL:
		resp, err := s.handleAccountsOpenTokenURL(ctx, req.Args, host)
		return resp, true, err
	case rpcOpenSettings:
		resp, err := s.handleOpenSettings(ctx, req.Args, host)
		return resp, true, err
	case rpcDetailMeta:
		resp, err := s.handlePRDetailMeta(ctx, req.Args, host)
		return resp, true, err
	default:
		return pluginapi.UIRPCResponse{}, false, nil
	}
}

func (s *pluginServer) handleAccountsList(raw json.RawMessage) (pluginapi.UIRPCResponse, error) {
	var empty struct{}
	if err := decodeStrictAccountsArgs(raw, true, &empty); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	return s.encodeAccountsListResponse(s.service.Store().List())
}

func (s *pluginServer) handleAccountsSave(
	ctx context.Context,
	raw json.RawMessage,
	host *pluginsdk.Host,
) (pluginapi.UIRPCResponse, error) {
	var in accountSaveRequest
	if err := decodeStrictAccountsArgs(raw, false, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	plat := Platform(strings.TrimSpace(in.Platform))
	loc := s.currentLocale(host)
	if !ValidPlatform(plat) {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(
			pluginapi.CodeInvalidArgument,
			localizeDomainError(loc, ErrUnsupportedPlatform),
		)
	}
	id := strings.TrimSpace(in.ID)
	tok := strings.TrimSpace(in.Token)
	if id == "" && tok == "" {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(
			pluginapi.CodeInvalidArgument,
			localizeDomainError(loc, ErrTokenRequired),
		)
	}

	s.actionMu.Lock()
	defer s.actionMu.Unlock()

	var (
		prevAcct   AccountView
		hadPrev    bool
		enabledVal = true
	)
	if id != "" {
		prevAcct, hadPrev = s.service.Store().Get(id)
		if !hadPrev {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, ErrAccountNotFound.Error())
		}
		enabledVal = prevAcct.Enabled
	}
	if in.Enabled != nil {
		enabledVal = *in.Enabled
	}

	draft := AccountDraft{
		ID:       id,
		Platform: plat,
		BaseURL:  strings.TrimSpace(in.BaseURL),
		Token:    tok,
		Label:    strings.TrimSpace(in.Label),
		Enabled:  enabledVal,
	}
	saved, err := s.service.verifyAndSaveAccount(ctx, host, draft, in.Enabled != nil)
	if err != nil {
		return pluginapi.UIRPCResponse{}, mapAccountsSaveErr(loc, err, tok)
	}
	if !saved.Enabled || (hadPrev && (prevAcct.BaseURL != saved.BaseURL || prevAcct.Username != saved.Username)) {
		s.service.InvalidateAccountCache(saved.ID)
		s.service.PersistSnapshotCache(ctx, host)
	} else if tok != "" {
		s.service.ClearAccountError(saved.ID)
	}
	if saved.Enabled {
		s.service.MarkSnapshotStale()
	}

	s.syncSurfacesAfterAccountMutation(ctx, host)
	return s.encodeAccountsListResponse(s.service.Store().List())
}

func (s *pluginServer) handleAccountsSetEnabled(
	ctx context.Context,
	raw json.RawMessage,
	host *pluginsdk.Host,
) (pluginapi.UIRPCResponse, error) {
	var in accountSetEnabledRequest
	if err := decodeStrictAccountsArgs(raw, false, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	id := strings.TrimSpace(in.ID)
	if id == "" || in.Enabled == nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "id and enabled are required")
	}

	s.actionMu.Lock()
	defer s.actionMu.Unlock()

	if _, err := s.service.Store().SetEnabled(ctx, host, id, *in.Enabled); err != nil {
		return pluginapi.UIRPCResponse{}, mapDomainErrToPluginErr(s.currentLocale(host), err)
	}
	if !*in.Enabled {
		s.service.InvalidateAccountCache(id)
		s.service.PersistSnapshotCache(ctx, host)
	} else {
		s.service.MarkSnapshotStale()
	}
	s.syncSurfacesAfterAccountMutation(ctx, host)
	return s.encodeAccountsListResponse(s.service.Store().List())
}

func (s *pluginServer) handleAccountsDelete(
	ctx context.Context,
	raw json.RawMessage,
	host *pluginsdk.Host,
) (pluginapi.UIRPCResponse, error) {
	var in accountDeleteRequest
	if err := decodeStrictAccountsArgs(raw, false, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	id := strings.TrimSpace(in.ID)
	if id == "" {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "id is required")
	}

	s.actionMu.Lock()
	defer s.actionMu.Unlock()

	if err := s.service.Store().Delete(ctx, host, id); err != nil {
		return pluginapi.UIRPCResponse{}, mapDomainErrToPluginErr(s.currentLocale(host), err)
	}
	s.service.InvalidateAccountCache(id)
	s.service.PersistSnapshotCache(ctx, host)
	s.syncSurfacesAfterAccountMutation(ctx, host)
	return s.encodeAccountsListResponse(s.service.Store().List())
}

func (s *pluginServer) handleAccountsOpenPage(
	ctx context.Context,
	raw json.RawMessage,
	host *pluginsdk.Host,
) (pluginapi.UIRPCResponse, error) {
	var in accountOpenPageRequest
	if err := decodeStrictAccountsArgs(raw, false, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	if err := s.openPullRequestsPage(ctx, host, in.GestureToken); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	return pluginapi.UIRPCResponse{Result: json.RawMessage(`{"ok":true}`)}, nil
}

func (s *pluginServer) handleAccountsOpenTokenURL(
	ctx context.Context,
	raw json.RawMessage,
	host *pluginsdk.Host,
) (pluginapi.UIRPCResponse, error) {
	var in accountOpenTokenURLRequest
	if err := decodeStrictAccountsArgs(raw, false, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	plat := Platform(strings.TrimSpace(in.Platform))
	if !ValidPlatform(plat) {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid platform")
	}
	token := strings.TrimSpace(in.GestureToken)
	if token == "" {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "open token url requires non-empty gestureToken")
	}
	if host == nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeProcessExited, "host transport is not initialized")
	}
	targetURL := TokenCreateURL(plat, in.BaseURL)
	if !pluginapi.IsSafeHTTPURL(targetURL) {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "token create url is not safe http(s)")
	}
	if err := host.HostAction(ctx, uischema.HostAction{
		Kind:         uischema.HostActionOpenExternal,
		Target:       targetURL,
		GestureToken: token,
	}); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	resBytes, err := json.Marshal(struct {
		OK  bool   `json:"ok"`
		URL string `json:"url"`
	}{OK: true, URL: targetURL})
	if err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	return pluginapi.UIRPCResponse{Result: resBytes}, nil
}

func (s *pluginServer) handleOpenSettings(
	ctx context.Context,
	raw json.RawMessage,
	host *pluginsdk.Host,
) (pluginapi.UIRPCResponse, error) {
	var in accountOpenSettingsRequest
	if err := decodeStrictAccountsArgs(raw, false, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	token := strings.TrimSpace(in.GestureToken)
	if token == "" {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(
			pluginapi.CodeInvalidArgument,
			"open settings requires non-empty gestureToken",
		)
	}
	if host == nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(
			pluginapi.CodeProcessExited,
			"host transport is not initialized",
		)
	}
	if err := host.HostAction(ctx, uischema.HostAction{
		Kind:         uischema.HostActionOpenPanel,
		Target:       settingsSlotID,
		GestureToken: token,
		Payload: map[string]any{
			"slotKind": string(pluginapi.UISlotSettings),
			"slotId":   settingsSlotID,
		},
	}); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	return pluginapi.UIRPCResponse{Result: json.RawMessage(`{"ok":true}`)}, nil
}

func (s *pluginServer) handlePRDetailMeta(
	ctx context.Context,
	raw json.RawMessage,
	host *pluginsdk.Host,
) (pluginapi.UIRPCResponse, error) {
	var in prDetailMetaRequest
	if err := decodeStrictAccountsArgs(raw, false, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	accountID := strings.TrimSpace(in.AccountID)
	repoFullName := resolveDetailMetaRepo(in.Owner, in.Repo)
	if accountID == "" || repoFullName == "" || in.Number <= 0 {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(
			pluginapi.CodeInvalidArgument,
			"accountId, repo, and positive number are required",
		)
	}

	det, _, err := s.service.LoadDetail(ctx, host, accountID, repoFullName, in.Number, LoadDetailOptions{
		IncludeDiff:     false,
		IncludeComments: true,
		ForceRefresh:    false,
	})
	if err != nil {
		return pluginapi.UIRPCResponse{}, mapDomainErrToPluginErr(s.currentLocale(host), err)
	}

	resp := s.buildPRDetailMetaResponse(accountID, det)
	resBytes, err := json.Marshal(resp)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
	}
	return pluginapi.UIRPCResponse{Result: resBytes}, nil
}

func resolveDetailMetaRepo(owner, repo string) string {
	o := strings.Trim(strings.TrimSpace(owner), "/")
	r := strings.Trim(strings.TrimSpace(repo), "/")
	if o == "" {
		return r
	}
	if r == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(r), strings.ToLower(o)+"/") {
		return r
	}
	return o + "/" + r
}

func (s *pluginServer) buildPRDetailMetaResponse(accountID string, det PRDetail) prDetailMetaResponse {
	labels := make([]string, 0, len(det.Summary.Labels))
	for _, lb := range det.Summary.Labels {
		if clean := sanitizeUILine(RedactText(lb), 128); clean != "" {
			labels = append(labels, clean)
		}
	}

	reviewers := make([]prDetailMetaReviewer, 0, len(det.Reviewers))
	for _, rv := range det.Reviewers {
		login := sanitizeUILine(RedactText(rv.Login), 128)
		if login == "" {
			continue
		}
		reviewers = append(reviewers, prDetailMetaReviewer{
			Login: login,
			State: sanitizeUILine(rv.State, 64),
		})
	}

	commits := make([]prDetailMetaCommit, 0, len(det.Commits))
	for _, cm := range det.Commits {
		sha := sanitizeUILine(cm.SHA, 64)
		msg := sanitizeUILine(RedactText(cm.Headline), 256)
		if sha == "" && msg == "" {
			continue
		}
		var createdUnix int64
		if !cm.CreatedAt.IsZero() && cm.CreatedAt.UTC().Unix() > 0 {
			createdUnix = cm.CreatedAt.UTC().Unix()
		}
		commits = append(commits, prDetailMetaCommit{
			SHA:           sha,
			Message:       msg,
			Author:        sanitizeUILine(RedactText(cm.Author), 128),
			CreatedAtUnix: createdUnix,
		})
	}

	reviewStates := make(map[string]string)
	visibleComments := 0
	for i, c := range det.Comments {
		if strings.EqualFold(strings.TrimSpace(c.Kind), "system") {
			continue
		}
		if sanitizeViewMultiline(RedactText(c.Body), maxPRTextBytes) == "" {
			continue
		}
		visibleComments++
		if st := sanitizeUILine(c.ReviewState, 64); st != "" {
			reviewStates[canonicalCommentID(c, i)] = st
		}
	}

	var createdAtUnix int64
	if !det.Summary.CreatedAt.IsZero() && det.Summary.CreatedAt.UTC().Unix() > 0 {
		createdAtUnix = det.Summary.CreatedAt.UTC().Unix()
	}
	commentCount := max(0, det.Summary.CommentCount)
	if commentCount == 0 && visibleComments > 0 {
		commentCount = visibleComments
	}

	return prDetailMetaResponse{
		AccountLabel:        sanitizeUILine(RedactText(s.resolveAccountLabel(accountID, det.Summary.AccountLabel)), 128),
		Labels:              labels,
		Reviewers:           reviewers,
		Mergeable:           sanitizeUILine(det.Summary.Mergeable, 64),
		CreatedAtUnix:       createdAtUnix,
		HeadSHA:             sanitizeUILine(det.Summary.HeadSHA, 64),
		CommentCount:        commentCount,
		Commits:             commits,
		CommentReviewStates: reviewStates,
	}
}

func (s *pluginServer) syncSurfacesAfterAccountMutation(ctx context.Context, host *pluginsdk.Host) {
	targets := s.mountedTSXSurfacesSnapshot()

	s.opMu.Lock()
	_ = s.publishAllSurfacesLocked(ctx, host)
	s.publishSurfaceEventLocked(ctx, host, targets, eventAccountsChanged, json.RawMessage(`{}`))
	s.opMu.Unlock()
	s.syncWaitingReviewBadge(ctx, host)
}

func (s *pluginServer) encodeAccountsListResponse(list []AccountView) (pluginapi.UIRPCResponse, error) {
	if list == nil {
		list = []AccountView{}
	}
	snap := s.service.Snapshot()
	var fetchedUnix int64
	if len(list) > 0 && !snap.FetchedAt.IsZero() && snap.FetchedAt.UTC().Unix() > 0 {
		fetchedUnix = snap.FetchedAt.UTC().Unix()
	}
	raw, err := json.Marshal(accountsListResponse{
		Accounts:      list,
		AccountErrors: s.formatAccountErrors(snap.AccountErrors, s.host),
		FetchedAtUnix: fetchedUnix,
	})
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
	}
	return pluginapi.UIRPCResponse{Result: raw}, nil
}

func decodeStrictAccountsArgs(raw json.RawMessage, allowEmpty bool, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		if allowEmpty {
			return nil
		}
		return pluginapi.NewError(pluginapi.CodeInvalidArgument, "missing rpc arguments")
	}
	if trimmed[0] != '{' {
		return pluginapi.NewError(pluginapi.CodeInvalidArgument, "rpc arguments must be a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid rpc arguments: "+err.Error())
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return pluginapi.NewError(pluginapi.CodeInvalidArgument, "unexpected trailing json in rpc arguments")
	}
	return nil
}

func mapAccountsSaveErr(locale string, err error, secretToken string) error {
	if err == nil {
		return nil
	}
	var perr *pluginapi.Error
	if errors.As(err, &perr) {
		return pluginapi.NewError(perr.Code, RedactText(perr.Message, secretToken))
	}
	msg := RedactText(localizeDomainError(locale, err), secretToken)
	switch {
	case errors.Is(err, ErrAccountNotFound):
		return pluginapi.NewError(pluginapi.CodeNotFound, msg)
	case errors.Is(err, ErrTokenOriginMismatch),
		errors.Is(err, ErrUnsupportedPlatform),
		errors.Is(err, ErrInvalidBaseURL),
		errors.Is(err, ErrUnsafeTargetBlocked),
		errors.Is(err, ErrTokenRequired),
		errors.Is(err, ErrSavedTokenMissing):
		return pluginapi.NewError(pluginapi.CodeInvalidArgument, msg)
	default:
		return pluginapi.NewError(pluginapi.CodeHandlerError, msg)
	}
}

// ClearAccountError 清除指定账号的最近一次快照错误（例如重新填写并验证通过新 PAT 后立即消错）。
func (s *Service) ClearAccountError(accountID string) {
	id := strings.TrimSpace(accountID)
	if id == "" {
		return
	}
	s.mu.Lock()
	delete(s.snapshot.AccountErrors, id)
	s.mu.Unlock()
}

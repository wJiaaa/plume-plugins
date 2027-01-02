// handlers.go 实现 read_pull_request 只读工具与私有 pr.{list,detail,patch,action,select} ui.rpc 处理器。
package pullrequests

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	prActionReviewAgent = "review_with_agent"
	prActionAskAgent    = "ask_agent"
	prActionApprove     = "approve"
	prActionReqChanges  = "request_changes"
	prActionComment     = "comment"
	prActionToggleRead  = "toggle_read"
	prActionMarkRead    = "mark_read"
	prActionMarkUnread  = "mark_unread"
	prActionOpenBrowser = "open_external"
)

type readPRInput struct {
	AccountID       string `json:"account_id"`
	Repo            string `json:"repo"`
	Number          int    `json:"number"`
	IncludeDiff     *bool  `json:"include_diff"`
	IncludeComments *bool  `json:"include_comments"`
}

func (s *pluginServer) handleReadPRTool(ctx context.Context, run pluginsdk.ToolRun) (pluginapi.ToolResult, error) {
	if err := s.waitReady(ctx); err != nil {
		return pluginapi.ToolResult{}, err
	}
	host := s.effectiveHost(run.Host)
	loc := s.currentLocale(host)

	var in readPRInput
	if err := json.Unmarshal(run.Call.Input, &in); err != nil {
		return pluginapi.ToolResult{
			Content:    formatToolParseArgsError(loc, err),
			IsError:    true,
			Uneventful: true,
		}, nil
	}
	repo := strings.TrimSpace(in.Repo)
	if repo == "" || in.Number <= 0 {
		return pluginapi.ToolResult{
			Content:    formatToolInvalidRepoOrNumError(loc),
			IsError:    true,
			Uneventful: true,
		}, nil
	}
	incDiff := true
	if in.IncludeDiff != nil {
		incDiff = *in.IncludeDiff
	}
	incComments := true
	if in.IncludeComments != nil {
		incComments = *in.IncludeComments
	}

	accountID, err := s.service.ResolveAccountIDForTool(in.AccountID, repo, in.Number)
	if err != nil {
		return pluginapi.ToolResult{
			Content: formatToolResolveAccountError(loc, err),
			IsError: true,
		}, nil
	}

	det, _, err := s.service.LoadDetail(ctx, host, accountID, repo, in.Number, LoadDetailOptions{
		IncludeDiff:     incDiff,
		IncludeComments: incComments,
	})
	if err != nil {
		return pluginapi.ToolResult{
			Content: formatToolReadFailedError(loc, err),
			IsError: true,
		}, nil
	}

	text := formatReadPRToolOutput(det, PRDetailOptions{
		IncludeDiff:     incDiff,
		IncludeComments: incComments,
	})
	detailsBytes, _ := json.Marshal(map[string]any{
		"account_id":    accountID,
		"platform":      det.Summary.Platform,
		"repo":          det.Summary.RepoFullName,
		"number":        det.Summary.Number,
		"changed_files": det.Diff.TotalFiles,
		"untrusted":     true,
		"read_only":     true,
	})
	return pluginapi.ToolResult{
		Content: text,
		Summary: formatToolReadSummary(loc, det.Summary.RepoFullName, det.Summary.Number, det.Diff.TotalFiles),
		Details: detailsBytes,
	}, nil
}

func (s *pluginServer) handleUIRPC(ctx context.Context, req pluginapi.UIRPCRequest, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	if err := s.waitReady(ctx); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	rpcCtx, stop := mergeCancelContext(ctx, s.mountedSurfaceCtx(req.SurfaceID))
	defer stop()

	targetHost := s.effectiveHost(host)
	if resp, handled, err := s.dispatchAccountsRPC(rpcCtx, req, targetHost); handled {
		return resp, err
	}

	switch strings.TrimSpace(req.Method) {
	case rpcPRList:
		var in PRListRequest
		if err := decodeStrictAccountsArgs(req.Args, true, &in); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		out, err := s.handlePRList(rpcCtx, in, targetHost)
		return encodeRPCResult(out, err)
	case rpcPRDetail:
		var in PRDetailRequest
		if err := decodeStrictAccountsArgs(req.Args, false, &in); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		out, err := s.handlePRDetail(rpcCtx, in, targetHost)
		return encodeRPCResult(out, err)
	case rpcPRPatch:
		var in PRPatchRequest
		if err := decodeStrictAccountsArgs(req.Args, false, &in); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		out, err := s.handlePRPatch(rpcCtx, in, targetHost)
		return encodeRPCResult(out, err)
	case rpcPRAction:
		var in PRActionRequest
		if err := decodeStrictAccountsArgs(req.Args, false, &in); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		out, err := s.handlePRAction(rpcCtx, in, targetHost)
		return encodeRPCResult(out, err)
	case rpcPRSelect:
		var in PRSelectRequest
		if err := decodeStrictAccountsArgs(req.Args, false, &in); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		itemID := strings.TrimSpace(in.ItemID)
		s.opMu.Lock()
		s.selectedItemID = itemID
		s.opMu.Unlock()
		s.broadcastEvent(rpcCtx, targetHost, eventPRSelected, map[string]string{"itemId": itemID})
		return encodeRPCResult(map[string]any{"ok": true, "itemId": itemID}, nil)
	case rpcPRAssistantEnsure:
		sid, err := s.ensureAssistantSession(rpcCtx, targetHost)
		if err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		return encodeRPCResult(map[string]any{"assistantSessionId": sid}, nil)
	default:
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, "unknown ui rpc method")
	}
}

func encodeRPCResult(v any, err error) (pluginapi.UIRPCResponse, error) {
	if err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	raw, merr := json.Marshal(v)
	if merr != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, merr.Error())
	}
	return pluginapi.UIRPCResponse{Result: raw}, nil
}

func (s *pluginServer) handlePRList(ctx context.Context, req PRListRequest, host *pluginsdk.Host) (PRListResponse, error) {
	txt := textsForLocale(s.currentLocale(host))
	snap := s.service.Snapshot()
	accounts := s.service.Store().List()
	hasEnabled := false
	for _, a := range accounts {
		if a.Enabled {
			hasEnabled = true
			break
		}
	}
	offset := max(0, req.Offset)
	if offset == 0 && strings.TrimSpace(req.Cursor) != "" {
		if parsed, err := strconv.Atoi(strings.TrimSpace(req.Cursor)); err == nil && parsed > 0 {
			offset = parsed
		}
	}
	refreshed := false
	needRemote := hasEnabled && offset == 0 && (req.Refresh || s.service.NeedsInitialRefresh())
	if needRemote {
		var err error
		snap, err = s.service.RefreshOrJoin(ctx, s.lifecycleContext(), host, RefreshOptions{
			ForceNew: req.Refresh,
			OnComplete: func(bgCtx context.Context, _ Snapshot, detached bool) {
				s.afterBackgroundRefresh(bgCtx, host, detached)
			},
		})
		if err != nil {
			return PRListResponse{}, mapDomainErrToPluginErr(s.currentLocale(host), err)
		}
		refreshed = true
	}

	s.opMu.Lock()
	cwd := s.lastCWD
	selectedID := s.selectedItemID
	s.opMu.Unlock()

	if cwd == "" && host != nil {
		if active, err := host.Sessions().Active(ctx); err == nil {
			cwd = strings.TrimSpace(active.CWD)
		}
	}

	repoHead := s.service.LastRepoHead()
	if req.Refresh || repoHead.OriginURL == "" {
		if queried, ok := s.service.QueryRepoHead(ctx, host, cwd); ok {
			repoHead = queried
		}
	}

	filter := strings.ToLower(strings.TrimSpace(req.Filter))
	stateFilter := strings.ToLower(strings.TrimSpace(req.State))
	repoFilter := strings.ToLower(strings.TrimSpace(req.Repo))
	query := strings.ToLower(strings.TrimSpace(req.Query))
	queryNum := strings.TrimPrefix(query, "#")

	filtered := make([]PRSummary, 0, len(snap.Items))
	totalUnread := 0
	for _, pr := range snap.Items {
		unread := s.service.Store().IsUnread(pr)
		if unread {
			totalUnread++
		}
		if !matchesListFilter(pr, filter, unread) || !matchesStateFilter(pr, stateFilter) {
			continue
		}
		if repoFilter != "" && !strings.Contains(strings.ToLower(pr.RepoFullName), repoFilter) {
			continue
		}
		if query != "" && !matchesPRQuery(pr, query, queryNum) {
			continue
		}
		filtered = append(filtered, pr)
	}

	sort.SliceStable(filtered, func(i, j int) bool {
		mi := repoHead.OriginURL != "" && MatchRemoteToPR(repoHead.OriginURL, filtered[i].BaseURL, filtered[i].RepoFullName)
		mj := repoHead.OriginURL != "" && MatchRemoteToPR(repoHead.OriginURL, filtered[j].BaseURL, filtered[j].RepoFullName)
		if mi != mj {
			return mi
		}
		if !filtered[i].UpdatedAt.Equal(filtered[j].UpdatedAt) {
			return filtered[i].UpdatedAt.After(filtered[j].UpdatedAt)
		}
		return filtered[i].Key() < filtered[j].Key()
	})

	limit := req.Limit
	if limit <= 0 {
		limit = defaultPRListLimit
	}
	if limit > maxPRListLimit {
		limit = maxPRListLimit
	}
	total := len(filtered)
	if offset > total {
		offset = total
	}
	end := min(offset+limit, total)
	page := filtered[offset:end]

	items := make([]PRItem, 0, len(page))
	selectedExists := false
	for _, pr := range page {
		sameRepo := repoHead.OriginURL != "" && MatchRemoteToPR(repoHead.OriginURL, pr.BaseURL, pr.RepoFullName)
		it := s.toPRItem(txt, pr, sameRepo)
		if it.ID == selectedID {
			selectedExists = true
		}
		items = append(items, it)
	}
	if !selectedExists && len(items) > 0 && selectedID == "" {
		selectedID = items[0].ID
		s.opMu.Lock()
		if s.selectedItemID == "" {
			s.selectedItemID = selectedID
		} else {
			selectedID = s.selectedItemID
		}
		s.opMu.Unlock()
	}

	hasMore := end < total
	nextCursor := ""
	if hasMore {
		nextCursor = strconv.Itoa(end)
	}
	emptyHint := ""
	if total == 0 {
		if !hasEnabled {
			emptyHint = txt.noAccountsHint
		} else {
			emptyHint = txt.noPRsHint
		}
	}

	s.opMu.Lock()
	if s.envMounted {
		_ = s.publishEnvSectionLocked(ctx, host)
	}
	_ = s.publishStartPaneLocked(ctx, host)
	s.opMu.Unlock()
	if refreshed || !hasEnabled {
		s.syncWaitingReviewBadge(ctx, host)
	}

	var fetchedUnix int64
	if !snap.FetchedAt.IsZero() && snap.FetchedAt.UTC().Unix() > 0 {
		fetchedUnix = snap.FetchedAt.UTC().Unix()
	}

	assistantSID, _ := s.ensureAssistantSession(ctx, host)

	return PRListResponse{
		Items:              items,
		Total:              total,
		Offset:             offset,
		Limit:              limit,
		HasMore:            hasMore,
		NextCursor:         nextCursor,
		Unread:             totalUnread,
		Filters:            []string{"all", string(GroupWaitingReview), string(GroupAuthored), string(GroupReviewed), "unread"},
		EmptyHint:          emptyHint,
		SelectedItemID:     selectedID,
		AssistantSessionID: assistantSID,
		AccountErrors:      s.formatAccountErrors(snap.AccountErrors, host),
		FetchedAtUnix:      fetchedUnix,
	}, nil
}

func (s *pluginServer) handlePRDetail(ctx context.Context, req PRDetailRequest, host *pluginsdk.Host) (PRDetailResponse, error) {
	itemID := strings.TrimSpace(req.ItemID)
	if itemID == "" {
		return PRDetailResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "itemId is required")
	}
	coord, ok := s.service.ResolveItemCoord(itemID)
	if !ok {
		return PRDetailResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, "pull request not found")
	}
	det, ver, err := s.service.LoadDetail(ctx, host, coord.AccountID, coord.RepoFullName, coord.Number, LoadDetailOptions{
		IncludeDiff:     true,
		IncludeComments: true,
		ForceRefresh:    req.Refresh,
	})
	if err != nil {
		return PRDetailResponse{}, mapDomainErrToPluginErr(s.currentLocale(host), err)
	}

	txt := textsForLocale(s.currentLocale(host))
	repoHead := s.service.LastRepoHead()
	sameRepo := repoHead.OriginURL != "" && MatchRemoteToPR(repoHead.OriginURL, det.Summary.BaseURL, det.Summary.RepoFullName)
	item := s.toPRItem(txt, det.Summary, sameRepo)
	item.ID = itemID

	files := buildPRFiles(det.Diff.Files, ver)
	totalFiles := max(det.Diff.TotalFiles, len(files))

	return PRDetailResponse{
		Item:           item,
		Body:           sanitizeViewMultiline(RedactText(det.Body), maxPRTextBytes),
		Untrusted:      true,
		Files:          files,
		TotalFiles:     totalFiles,
		TruncatedFiles: det.Diff.TruncatedFiles || totalFiles > len(files),
		Comments:       buildPRComments(det.Comments),
		Checks:         buildPRChecks(det.Checks),
		Actions: buildPRActions(txt, prActionState{
			Unread: item.Unread,
			HasURL: item.URL != "",
		}),
	}, nil
}

func (s *pluginServer) handlePRPatch(ctx context.Context, req PRPatchRequest, host *pluginsdk.Host) (PRPatchResponse, error) {
	itemID := strings.TrimSpace(req.ItemID)
	filePath := strings.TrimSpace(req.FilePath)
	if itemID == "" || filePath == "" {
		return PRPatchResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "itemId and filePath are required")
	}
	file, ver, _, err := s.service.LoadFilePatch(ctx, host, itemID, filePath, req.PatchRef, req.Version)
	if err != nil {
		return PRPatchResponse{}, mapDomainErrToPluginErr(s.currentLocale(host), err)
	}

	patch := sanitizeViewMultiline(RedactText(file.Patch), maxPRPatchBytes)
	oldText, newText := PatchToOldNewTexts(patch)
	truncated := file.TruncatedLines

	patch, oldText, newText, cut := enforcePatchPayloadBudget(patch, oldText, newText, maxPRPatchBytes)
	if cut {
		truncated = true
	}

	return PRPatchResponse{
		ItemID:    itemID,
		FilePath:  filePath,
		PatchRef:  req.PatchRef,
		Version:   ver,
		Patch:     patch,
		OldText:   oldText,
		NewText:   newText,
		Binary:    file.Binary,
		Truncated: truncated,
		ByteSize:  len(patch),
	}, nil
}

func (s *pluginServer) handlePRAction(ctx context.Context, req PRActionRequest, host *pluginsdk.Host) (PRActionResponse, error) {
	itemID := strings.TrimSpace(req.ItemID)
	if itemID == "" {
		return PRActionResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "itemId is required")
	}
	coord, ok := s.service.ResolveItemCoord(itemID)
	if !ok {
		return PRActionResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, "pull request not found")
	}
	txt := textsForLocale(s.currentLocale(host))

	switch strings.TrimSpace(req.ActionID) {
	case prActionToggleRead:
		nowUnread, err := s.service.Store().ToggleRead(ctx, host, coord.Summary)
		if err != nil {
			return PRActionResponse{}, err
		}
		s.opMu.Lock()
		_ = s.publishStartPaneLocked(ctx, host)
		s.opMu.Unlock()
		s.broadcastEvent(ctx, host, eventPRUpdated, map[string]any{"itemId": itemID, "unread": nowUnread})
		return PRActionResponse{OK: true, RefreshList: true, Unread: &nowUnread}, nil

	case prActionMarkRead:
		if err := s.service.Store().MarkRead(ctx, host, coord.Summary); err != nil {
			return PRActionResponse{}, err
		}
		nowUnread := false
		s.opMu.Lock()
		_ = s.publishStartPaneLocked(ctx, host)
		s.opMu.Unlock()
		s.broadcastEvent(ctx, host, eventPRUpdated, map[string]any{"itemId": itemID, "unread": nowUnread})
		return PRActionResponse{OK: true, RefreshList: true, Unread: &nowUnread}, nil

	case prActionMarkUnread:
		if err := s.service.Store().MarkUnread(ctx, host, coord.Summary); err != nil {
			return PRActionResponse{}, err
		}
		nowUnread := true
		s.opMu.Lock()
		_ = s.publishStartPaneLocked(ctx, host)
		s.opMu.Unlock()
		s.broadcastEvent(ctx, host, eventPRUpdated, map[string]any{"itemId": itemID, "unread": nowUnread})
		return PRActionResponse{OK: true, RefreshList: true, Unread: &nowUnread}, nil

	case prActionApprove, prActionReqChanges, prActionComment:
		action := ReviewAction(req.ActionID)
		if err := s.service.SubmitReview(ctx, host, ReviewSubmission{
			AccountID:    coord.AccountID,
			AccountLabel: coord.Summary.AccountLabel,
			RepoFullName: coord.RepoFullName,
			Number:       coord.Number,
			Action:       action,
			Body:         req.Body,
		}); err != nil {
			return PRActionResponse{}, mapDomainErrToPluginErr(s.currentLocale(host), err)
		}
		if action != ActionComment {
			s.broadcastEvent(ctx, host, eventPRUpdated, map[string]any{"itemId": itemID})
		}
		return PRActionResponse{
			OK:            true,
			RefreshDetail: true,
			RefreshList:   action != ActionComment,
		}, nil

	case prActionReviewAgent, prActionAskAgent:
		prompt := buildAgentHandoffPrompt(s.currentLocale(host), coord.Summary, req.ActionID == prActionAskAgent, req.Body)
		assistantSID, _ := s.ensureAssistantSession(ctx, host)
		return PRActionResponse{
			OK:                 true,
			PromptText:         prompt,
			DraftText:          prompt,
			AssistantSessionID: assistantSID,
		}, nil

	case prActionOpenBrowser:
		webURL := strings.TrimSpace(coord.Summary.WebURL)
		if !pluginapi.IsSafeHTTPURL(webURL) {
			return PRActionResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "pull request has no valid http(s) url")
		}
		return PRActionResponse{
			OK:      true,
			OpenURL: webURL,
			Message: txt.actionOpenBrowser,
		}, nil

	default:
		return PRActionResponse{}, pluginapi.NewError(pluginapi.CodeUnsupported, "unsupported pr action")
	}
}

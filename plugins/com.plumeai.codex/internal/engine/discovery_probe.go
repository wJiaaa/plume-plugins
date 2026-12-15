// discovery_probe.go 实现模型元数据懒水合、分页拉取、codex --version 探测与 401 鉴权错误分类。
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

var (
	reNonRetryableAuth = regexp.MustCompile(`(?i)token_revoked|token_invalidated|refresh_token_reused`)
	reAuthError        = regexp.MustCompile(`(?i)\b401\b|missing\s+bearer|authentication_error|authentication_failed|invalid_api_key|token_expired|token_revoked|token_invalidated|refresh_token_reused|not[ _-]?logged[ _-]?in|authentication required|auth_required`)
	re401Word          = regexp.MustCompile(`\b401\b`)
	reTokenExpired     = regexp.MustCompile(`(?i)token_expired`)
)

func (d *DiscoveryService) ensureModelMetaLoaded(ctx context.Context) {
	d.mu.Lock()
	if len(d.modelMetaByID) > 0 || d.metaHydrated || d.store == nil {
		d.mu.Unlock()
		return
	}
	if ch := d.metaLoadInflightCh; ch != nil {
		d.mu.Unlock()
		<-ch
		return
	}
	ch := make(chan struct{})
	d.metaLoadInflightCh = ch
	d.mu.Unlock()

	succeeded := false
	defer func() {
		d.mu.Lock()
		if succeeded {
			d.metaHydrated = true
		}
		d.metaLoadInflightCh = nil
		close(ch)
		d.mu.Unlock()
	}()

	raw, found, err := d.store.Get(ctx, ModelMetaStoreKey)
	if err != nil {
		if d.logger != nil {
			d.logger.Warn("Failed to lazily hydrate cached codex model metadata", "error", err.Error())
		}
		return
	}
	if found && len(raw) > 0 {
		var cached StoredModelCatalogCache
		if json.Unmarshal(raw, &cached) == nil {
			d.hydrateModelMeta(cached.ModelMeta, cached.Models, cached.ObservedWindows)
			succeeded = true
			return
		}
	}
	rawCat, foundCat, errCat := d.store.Get(ctx, ModelCacheStoreKey)
	if errCat != nil {
		if d.logger != nil {
			d.logger.Warn("Failed to lazily hydrate cached codex model catalog", "error", errCat.Error())
		}
		return
	}
	succeeded = true
	if !foundCat || len(rawCat) == 0 {
		return
	}
	var cached StoredModelCatalogCache
	if json.Unmarshal(rawCat, &cached) == nil {
		d.hydrateModelMeta(cached.ModelMeta, cached.Models, cached.ObservedWindows)
	}
}

func (d *DiscoveryService) persistModelMeta(ctx context.Context, cli CLIInfo, modelMeta map[string]CachedModelMeta) {
	if d.store == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	payload := StoredModelCatalogCache{
		Fingerprint:     cli.Fingerprint,
		Version:         cli.Version,
		CachedAtMs:      time.Now().UnixMilli(),
		ModelMeta:       modelMeta,
		ObservedWindows: d.snapshotObservedWindows(),
	}
	if err := d.store.Set(ctx, ModelMetaStoreKey, payload); err != nil && d.logger != nil {
		d.logger.Warn("Failed to persist codex model metadata", "error", err.Error())
	}
}

func (d *DiscoveryService) hydrateModelMeta(record map[string]CachedModelMeta, cachedModels []pluginapi.EngineModel, observed map[string]int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for modelID, win := range observed {
		if id := strings.TrimSpace(modelID); id != "" && win > 0 && win <= 1<<30 {
			d.observedWindows[id] = win
		}
	}
	for modelID, meta := range record {
		if modelID == "" {
			continue
		}
		entry := CachedModelMeta{
			DefaultEffort:    normalizeReasoningEffort(meta.DefaultEffort),
			SupportedEfforts: filterNormalizedEfforts(meta.SupportedEfforts),
		}
		if meta.SupportsFast != nil {
			b := *meta.SupportsFast
			entry.SupportsFast = &b
		}
		d.modelMetaByID[modelID] = entry
	}
	for _, m := range cachedModels {
		id := strings.TrimSpace(m.ModelID)
		if id == "" {
			continue
		}
		if m.ContextWindow > 0 && m.ContextWindow <= 1<<30 {
			d.observedWindows[id] = m.ContextWindow
		}
		cur := d.modelMetaByID[id]
		if len(cur.SupportedEfforts) > 0 {
			continue
		}
		var efforts []string
		for _, opt := range m.ThinkingOptions {
			if norm := normalizeReasoningEffort(opt.ID); norm != "" {
				efforts = append(efforts, norm)
				if opt.IsDefault && cur.DefaultEffort == "" {
					cur.DefaultEffort = norm
				}
			}
		}
		if len(efforts) > 0 {
			cur.SupportedEfforts = efforts
			d.modelMetaByID[id] = cur
		}
	}
	d.metaHydrated = true
}

func (d *DiscoveryService) fetchAllModels(ctx context.Context, codexVersion string) ([]map[string]any, error) {
	var collected []map[string]any
	seenCursors := make(map[string]bool)
	cursor := ""
	for page := 0; page < modelListMaxPages; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := d.host.Request(ctx, protocol.MethodModelList, params, modelListPageTimeout, codexVersion)
		if err != nil {
			return nil, err
		}
		var resp struct {
			Data       []map[string]any `json:"data"`
			NextCursor string           `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, err
		}
		collected = append(collected, resp.Data...)
		next := strings.TrimSpace(resp.NextCursor)
		if next == "" || seenCursors[next] {
			break
		}
		seenCursors[next] = true
		cursor = next
	}
	return collected, nil
}

func (d *DiscoveryService) readCLIVersion(ctx context.Context, resolvedPath, overridePath string) string {
	probeCtx, cancel := context.WithTimeout(ctx, cliVersionTimeout)
	defer cancel()

	effectiveOverride := strings.TrimSpace(overridePath)
	if effectiveOverride == "" {
		effectiveOverride = strings.TrimSpace(resolvedPath)
	}
	proc, err := d.spawnProcess(probeCtx, enginekit.ProcessSpec{
		Binary:       "codex",
		OverridePath: effectiveOverride,
		SearchHints:  protocol.CodexBinarySearchHints(),
		Args:         []string{"--version"},
		CWD:          "",
	})
	if err != nil || proc == nil {
		return ""
	}
	_ = proc.CloseStdin()

	var (
		outMu  sync.Mutex
		outBuf strings.Builder
		wg     sync.WaitGroup
	)
	readPipe := func(r io.ReadCloser) {
		if r == nil {
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { _ = r.Close() }()
			data, _ := io.ReadAll(io.LimitReader(r, 64*1024))
			if len(data) > 0 {
				outMu.Lock()
				outBuf.Write(data)
				outMu.Unlock()
			}
		}()
	}
	readPipe(proc.Stdout())
	readPipe(proc.Stderr())

	waitCh := make(chan struct{})
	go func() {
		_ = proc.Wait()
		wg.Wait()
		close(waitCh)
	}()

	select {
	case <-waitCh:
	case <-probeCtx.Done():
		if kerr := proc.Kill(); kerr != nil && d.logger != nil {
			d.logger.Warn("Failed to kill timed out or cancelled codex --version probe", "pid", proc.PID(), "error", kerr.Error())
		}
		<-waitCh
	}

	outMu.Lock()
	rawOut := outBuf.String()
	outMu.Unlock()
	return ParseCodexVersion(rawOut)
}

// IsAuthError 判定错误是否为明确的 401 / 令牌失效 / 未登录鉴权错误。
func IsAuthError(err error) bool {
	if err == nil {
		return false
	}
	var rpcErr *protocol.RPCError
	if errors.As(err, &rpcErr) {
		if rpcErr.Code == 401 {
			return true
		}
		if rec, ok := rpcErr.Data.(map[string]any); ok {
			if protocol.CodexErrorInfoTag(rec["codexErrorInfo"]) == "unauthorized" {
				return true
			}
		}
	}
	return reAuthError.MatchString(collectErrorCorpus(err))
}

func isRetryableTokenExpiredError(err error) bool {
	text := collectErrorCorpus(err)
	if reNonRetryableAuth.MatchString(text) {
		return false
	}
	has401 := re401Word.MatchString(text)
	var rpcErr *protocol.RPCError
	if errors.As(err, &rpcErr) && rpcErr.Code == 401 {
		has401 = true
	}
	return has401 && reTokenExpired.MatchString(text)
}

func collectErrorCorpus(err error) string {
	if err == nil {
		return ""
	}
	var parts []string
	var rpcErr *protocol.RPCError
	if errors.As(err, &rpcErr) {
		parts = append(parts, fmt.Sprintf("%d", rpcErr.Code))
		if rpcErr.Message != "" {
			parts = append(parts, rpcErr.Message)
		}
		if rpcErr.Data != nil {
			if b, jerr := json.Marshal(rpcErr.Data); jerr == nil {
				parts = append(parts, string(b))
			} else {
				parts = append(parts, fmt.Sprint(rpcErr.Data))
			}
		}
	} else {
		parts = append(parts, err.Error())
	}
	return strings.Join(parts, " ")
}

func extractRawRateLimitEntry(raw map[string]any) map[string]any {
	entry, _ := protocol.SelectRateLimitEntry(raw, false)
	return entry
}

type hostConfigReader interface {
	ReadEffectiveConfig(ctx context.Context, cwd, codexVersion string) (protocol.EffectiveConfigSummary, error)
}

func (d *DiscoveryService) readEffectiveConfig(ctx context.Context, codexVersion string) (protocol.EffectiveConfigSummary, bool) {
	if cr, ok := d.host.(hostConfigReader); ok {
		cfg, err := cr.ReadEffectiveConfig(ctx, "", codexVersion)
		return cfg, err == nil
	}
	raw, err := d.host.Request(ctx, protocol.MethodConfigRead, map[string]any{"includeLayers": false}, 5*time.Second, codexVersion)
	if err != nil {
		return protocol.EffectiveConfigSummary{}, false
	}
	var parsed struct {
		Config map[string]any `json:"config"`
	}
	if json.Unmarshal(raw, &parsed) != nil || parsed.Config == nil {
		return protocol.EffectiveConfigSummary{}, false
	}
	return protocol.EffectiveConfigSummary{
		ModelProvider:    strings.TrimSpace(strVal(parsed.Config["model_provider"])),
		ReasoningSummary: strings.TrimSpace(strVal(parsed.Config["model_reasoning_summary"])),
		ServiceTier:      strings.TrimSpace(strVal(parsed.Config["service_tier"])),
		OpenAIBaseURL:    strings.TrimSpace(strVal(parsed.Config["openai_base_url"])),
	}, true
}

func (d *DiscoveryService) isAPIKeyAccount(ctx context.Context, codexVersion string) bool {
	actx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	raw, err := d.host.Request(actx, protocol.MethodAccountRead, map[string]any{"refreshToken": false}, 3*time.Second, codexVersion)
	if err != nil {
		return false
	}
	var parsed struct {
		Account struct {
			Type string `json:"type"`
		} `json:"account"`
	}
	if json.Unmarshal(raw, &parsed) != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(parsed.Account.Type), "apiKey")
}

func filterNormalizedEfforts(in []string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, s := range in {
		if norm := normalizeReasoningEffort(s); norm != "" && !seen[norm] {
			seen[norm] = true
			out = append(out, norm)
		}
	}
	return out
}

func strPtrOrNil(s string) *string {
	if s == "" {
		return nil
	}
	cp := s
	return &cp
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

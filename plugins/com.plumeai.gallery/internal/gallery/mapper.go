// mapper.go 承载 com.plumeai.gallery 媒体资产分页拉取、会话元数据拼装、扩展 JSON 字段提取与分类基线聚合。
package gallery

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func fetchMediaAssets(
	ctx context.Context,
	host *pluginsdk.Host,
	baseReq pluginapi.MediaAssetQueryRequest,
	fetchAllPages bool,
) ([]pluginapi.MediaAssetItem, int, bool, error) {
	if !fetchAllPages {
		resp, err := host.Media().QueryAssets(ctx, baseReq)
		if err != nil {
			return nil, 0, false, err
		}
		return resp.Items, resp.Total, resp.HasMore, nil
	}

	var all []pluginapi.MediaAssetItem
	offset := 0
	total := 0
	hasMore := false
	for len(all) < maxGalleryFetchTotal {
		req := baseReq
		req.Offset = offset
		req.Limit = pluginapi.MaxViewListLimit
		resp, err := host.Media().QueryAssets(ctx, req)
		if err != nil {
			return nil, 0, false, err
		}
		total = resp.Total
		all = append(all, resp.Items...)
		hasMore = resp.HasMore
		if !resp.HasMore || len(resp.Items) == 0 {
			break
		}
		offset += len(resp.Items)
	}
	if len(all) > maxGalleryFetchTotal {
		all = all[:maxGalleryFetchTotal]
		hasMore = true
	}
	return all, total, hasMore, nil
}

func lookupMediaRefByObjectID(ctx context.Context, host *pluginsdk.Host, objectID string) (string, error) {
	items, _, _, err := fetchMediaAssets(ctx, host, pluginapi.MediaAssetQueryRequest{}, true)
	if err != nil {
		return "", err
	}
	for _, it := range items {
		if strings.TrimSpace(it.ObjectID) == objectID {
			return it.MediaRef, nil
		}
	}
	return "", pluginapi.NewError(pluginapi.CodeNotFound, "gallery item not found")
}

func loadSessionSummaryMap(ctx context.Context, host *pluginsdk.Host) map[string]pluginsdk.SessionSummary {
	if host == nil {
		return nil
	}
	list, err := host.Sessions().List(ctx)
	if err != nil || len(list) == 0 {
		return nil
	}
	out := make(map[string]pluginsdk.SessionSummary, len(list))
	for _, sess := range list {
		if id := strings.TrimSpace(sess.ID); id != "" {
			out[id] = sess
		}
	}
	return out
}

func computeBatchCounts(items []pluginapi.MediaAssetItem) map[string]int {
	counts := make(map[string]int)
	for _, it := range items {
		callID := strings.TrimSpace(it.CallID)
		if callID == "" {
			continue
		}
		key := strings.TrimSpace(it.SessionID) + "\x00" + callID
		counts[key]++
	}
	return counts
}

func mapAssetItem(
	raw pluginapi.MediaAssetItem,
	sessions map[string]pluginsdk.SessionSummary,
	familySizes map[string]int,
	batchCounts map[string]int,
) GalleryItem {
	id := strings.TrimSpace(raw.ObjectID)
	kind := normalizeItemKind(raw.Kind)
	extraMeta := extractKnownExtraFields(raw.Extra)

	sessTitle := strings.TrimSpace(raw.SessionTitle)
	projName := extraMeta.ProjectName
	if sid := strings.TrimSpace(raw.SessionID); sid != "" && sessions != nil {
		if sess, ok := sessions[sid]; ok {
			if sessTitle == "" {
				sessTitle = strings.TrimSpace(sess.Title)
			}
			if projName == "" {
				projName = strings.TrimSpace(sess.ProjectName)
			}
		}
	}

	famSize := raw.FamilySize
	if famSize <= 0 && familySizes != nil {
		famSize = familySizes[id]
	}
	if famSize <= 0 {
		famSize = 1
	}

	batchCount := extraMeta.BatchCount
	if batchCount <= 1 && strings.TrimSpace(raw.CallID) != "" && batchCounts != nil {
		key := strings.TrimSpace(raw.SessionID) + "\x00" + strings.TrimSpace(raw.CallID)
		if c := batchCounts[key]; c > 1 {
			batchCount = c
		}
	}
	if batchCount > 0 && raw.BatchIndex >= batchCount {
		batchCount = raw.BatchIndex + 1
	}

	var rawExtra json.RawMessage
	if trimmed := bytes.TrimSpace(raw.Extra); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		rawExtra = append(json.RawMessage(nil), trimmed...)
	}

	thumbRef := strings.TrimSpace(raw.ThumbRef)
	if thumbRef == "" {
		thumbRef = raw.MediaRef
	}

	return GalleryItem{
		ID:            id,
		ObjectID:      id,
		MediaRef:      raw.MediaRef,
		ThumbRef:      thumbRef,
		Scope:         raw.Scope,
		Kind:          kind,
		Source:        raw.Source,
		MIME:          raw.MIME,
		Title:         raw.Title,
		Prompt:        raw.Prompt,
		Model:         raw.Model,
		ModelName:     extraMeta.ModelName,
		AspectRatio:   raw.AspectRatio,
		SessionID:     raw.SessionID,
		SessionTitle:  sessTitle,
		ProjectName:   projName,
		CallID:        raw.CallID,
		Width:         raw.Width,
		Height:        raw.Height,
		Size:          raw.Size,
		BatchIndex:    raw.BatchIndex,
		BatchCount:    batchCount,
		RevisedPrompt: extraMeta.RevisedPrompt,
		Quality:       extraMeta.Quality,
		DurationMs:    extraMeta.DurationMs,
		FamilySize:    famSize,
		CreatedAtUnix: raw.CreatedAtUnix,
		UpdatedAtUnix: raw.UpdatedAtUnix,
		ParentIDs:     append([]string(nil), raw.ParentIDs...),
		ChildIDs:      append([]string(nil), raw.ChildIDs...),
		Extra:         rawExtra,
	}
}

type knownExtraFields struct {
	RevisedPrompt string
	Quality       string
	DurationMs    int64
	BatchCount    int
	ModelName     string
	ProjectName   string
}

func extractKnownExtraFields(raw json.RawMessage) knownExtraFields {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return knownExtraFields{}
	}
	var obj struct {
		RevisedPrompt string  `json:"revisedPrompt"`
		Quality       string  `json:"quality"`
		DurationMs    float64 `json:"durationMs"`
		BatchCount    float64 `json:"batchCount"`
		ModelName     string  `json:"modelName"`
		ProjectName   string  `json:"projectName"`
	}
	if json.Unmarshal(trimmed, &obj) != nil {
		return knownExtraFields{}
	}
	var dur int64
	if obj.DurationMs > 0 {
		dur = int64(obj.DurationMs)
	}
	var batch int
	if obj.BatchCount > 0 {
		batch = int(obj.BatchCount)
	}
	return knownExtraFields{
		RevisedPrompt: strings.TrimSpace(obj.RevisedPrompt),
		Quality:       strings.TrimSpace(obj.Quality),
		DurationMs:    dur,
		BatchCount:    batch,
		ModelName:     strings.TrimSpace(obj.ModelName),
		ProjectName:   strings.TrimSpace(obj.ProjectName),
	}
}

func normalizeKindFilter(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", KindAll:
		return ""
	case KindGenerated:
		return KindGenerated
	case KindAnnotated:
		return KindAnnotated
	case KindScreenshot:
		return KindScreenshot
	case KindReference:
		return KindReference
	default:
		return strings.TrimSpace(raw)
	}
}

func normalizeItemKind(raw string) string {
	low := strings.ToLower(strings.TrimSpace(raw))
	if low == "" {
		return KindGenerated
	}
	return low
}

func summarizeAlbumBaseline(items []GalleryItem) (map[string]int, []SessionOption) {
	counts := map[string]int{
		KindAll:        0,
		KindGenerated:  0,
		KindAnnotated:  0,
		KindScreenshot: 0,
	}
	sessBuckets := make(map[string]*SessionOption)
	for _, item := range items {
		if item.Kind == KindReference {
			continue
		}
		counts[KindAll]++
		switch item.Kind {
		case KindGenerated:
			counts[KindGenerated]++
		case KindAnnotated:
			counts[KindAnnotated]++
		case KindScreenshot:
			counts[KindScreenshot]++
		}
		if sid := strings.TrimSpace(item.SessionID); sid != "" {
			opt := sessBuckets[sid]
			if opt == nil {
				opt = &SessionOption{
					ID:          sid,
					Title:       item.SessionTitle,
					ProjectName: item.ProjectName,
				}
				sessBuckets[sid] = opt
			} else if opt.Title == "" && item.SessionTitle != "" {
				opt.Title = item.SessionTitle
			}
			opt.Count++
		}
	}
	sessions := make([]SessionOption, 0, len(sessBuckets))
	for _, opt := range sessBuckets {
		sessions = append(sessions, *opt)
	}
	slices.SortFunc(sessions, func(a, b SessionOption) int {
		if a.Count != b.Count {
			return cmp.Compare(b.Count, a.Count)
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return counts, sessions
}

func clampListLimit(limit int) int {
	if limit <= 0 || limit > pluginapi.MaxViewListLimit {
		return defaultListPageLimit
	}
	return limit
}

func marshalRPCResult(v any) (pluginapi.UIRPCResponse, error) {
	encoded, err := json.Marshal(v)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, "failed to encode gallery rpc response")
	}
	return pluginapi.UIRPCResponse{Result: encoded}, nil
}

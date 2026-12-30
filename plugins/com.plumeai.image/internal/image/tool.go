// tool.go 实现 image_generate 纯契约工具处理器：
// 串联参考图解析、流式 ToolProgress、model.image 调用、按需 media.rw 宽高校验、
// 通用媒体资产元数据与血缘 upsert（media.rw/upsert_asset）以及结构化卡片载荷与错误分类返回。
package image

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	assetKindGenerated  = "generated"
	assetKindReference  = "reference"
	lineageRelationEdit = "edit"
)

type imageGenerateArgs struct {
	Prompt      string   `json:"prompt"`
	Images      []string `json:"images"`
	References  []string `json:"references"`
	Count       int      `json:"count"`
	AspectRatio string   `json:"aspect_ratio"`
	Quality     string   `json:"quality"`
	Background  string   `json:"background"`
	Model       string   `json:"model"`
}

type generatedAssetExtra struct {
	RevisedPrompt string `json:"revisedPrompt,omitempty"`
	Quality       string `json:"quality,omitempty"`
	DurationMs    int64  `json:"durationMs,omitempty"`
	BatchCount    int    `json:"batchCount,omitempty"`
	ModelName     string `json:"modelName,omitempty"`
	ProjectName   string `json:"projectName,omitempty"`
}

func (s *imageService) handleGenerateTool(ctx context.Context, run pluginsdk.ToolRun) (pluginapi.ToolResult, error) {
	locale := s.currentLocale(run.Host)
	txt := textsForLocale(locale)

	var args imageGenerateArgs
	if err := json.Unmarshal(run.Call.Input, &args); err != nil {
		return pluginapi.ToolResult{
			Content:    "invalid image_generate arguments: " + err.Error(),
			IsError:    true,
			Summary:    txt.failedSummary,
			Uneventful: true,
		}, nil
	}

	prompt := strings.TrimSpace(args.Prompt)
	if prompt == "" {
		return pluginapi.ToolResult{
			Content:    "prompt is required for image_generate",
			IsError:    true,
			Summary:    txt.failedSummary,
			Uneventful: true,
		}, nil
	}

	count := NormalizeCount(args.Count)
	aspectRatio := strings.TrimSpace(args.AspectRatio)
	quality := NormalizeQuality(args.Quality)
	background := NormalizeBackground(args.Background)
	modelID := strings.TrimSpace(args.Model)

	refs := make([]string, 0, len(args.Images)+len(args.References))
	refs = append(refs, args.Images...)
	refs = append(refs, args.References...)

	resolvedRefs, denied, refErr := resolveInputImages(ctx, run, refs)
	if denied {
		return deniedToolResult(prompt, modelID, aspectRatio, count, txt), nil
	}
	if refErr != nil {
		return errorToolResult(prompt, modelID, aspectRatio, count, refErr, txt), nil
	}

	shapeHint := 0.0
	if aspectRatio == "" || strings.EqualFold(aspectRatio, "auto") {
		shapeHint = resolvedRefs.ShapeHint
	}

	startedAt := time.Now()
	isEdit := resolvedRefs.EditCount > 0
	baseProgress := ProgressPayload{
		Stage:       "generating",
		Model:       modelID,
		ModelName:   modelID,
		AspectRatio: aspectRatio,
		Quality:     quality,
		Count:       count,
		Edit:        isEdit,
		StartedAt:   startedAt.UnixMilli(),
		ShapeHint:   shapeHint,
		Prompt:      prompt,
	}
	stageMsg := txt.generatingStage
	if isEdit {
		stageMsg = txt.editingStage
	}
	emitToolProgress(ctx, run, baseProgress, stageMsg, 10)

	sid := strings.TrimSpace(run.Call.SessionID)
	genReq := pluginsdk.ImageGenRequest{
		Prompt:             prompt,
		ReferenceMediaRefs: append([]string(nil), resolvedRefs.SourceMedias...),
		Count:              count,
		Model:              modelID,
		AspectRatio:        aspectRatio,
		Size:               AspectRatioToSize(aspectRatio),
		Quality:            quality,
		Background:         background,
		SessionID:          sid,
	}
	genRes, genErr := run.Model().GenerateImage(ctx, genReq)
	if genErr != nil {
		return errorToolResult(prompt, modelID, aspectRatio, count, genErr, txt), nil
	}
	if len(genRes.Images) == 0 {
		return errorToolResult(prompt, modelID, aspectRatio, count, errors.New("image generation returned no images"), txt), nil
	}
	effectiveModel := firstNonEmpty(genRes.Model, modelID)
	protocol := strings.TrimSpace(genRes.Protocol)

	emitToolProgress(ctx, run, ProgressPayload{
		Stage:       "saving",
		Model:       effectiveModel,
		ModelName:   effectiveModel,
		AspectRatio: aspectRatio,
		Quality:     quality,
		Count:       len(genRes.Images),
		Edit:        isEdit,
		StartedAt:   startedAt.UnixMilli(),
		ShapeHint:   shapeHint,
		Prompt:      prompt,
	}, txt.savingStage, 85)

	projectName, askText := fetchSessionContext(ctx, run, sid)
	durationMs := time.Since(startedAt).Milliseconds()
	if durationMs < 1 {
		durationMs = 1
	}

	// 对非生图来源参考图按需补录 reference 资产元数据，确保衍生血缘完整且不覆盖已有生图/批注/截屏记录。
	s.upsertReferenceAssets(ctx, run, sid, projectName, resolvedRefs.ReferenceNodes)

	now := time.Now()
	batchCount := len(genRes.Images)
	callID := strings.TrimSpace(run.Call.CallID)
	cleanSID := sanitizeOpaqueRef(sid)
	cleanCallID := sanitizeOpaqueRef(callID)
	cleanPrompt := sanitizeMultiLine(prompt, pluginapi.MaxViewTextBytes)
	cleanModel := sanitizeSingleLine(effectiveModel, pluginapi.MaxViewShortTextRunes)
	cleanRatio := sanitizeSingleLine(aspectRatio, pluginapi.MaxViewShortTextRunes)
	cleanAsk := sanitizeSingleLine(askText, pluginapi.MaxViewTitleRunes)

	cardShots := make([]CardShot, 0, batchCount)
	outMediaRefs := make([]pluginapi.MediaRef, 0, batchCount)
	refStrings := make([]string, 0, batchCount)
	revisedPrompt := ""

	for i, img := range genRes.Images {
		mediaRef, ok := NormalizeMediaRef(img.Ref, sid)
		if !ok {
			return errorToolResult(prompt, effectiveModel, aspectRatio, count, fmt.Errorf("unsafe generated media ref %q", img.Ref), txt), nil
		}
		w, h, mimeType, verifyErr := verifyGeneratedImage(ctx, run, mediaRef, img)
		if verifyErr != nil {
			return errorToolResult(prompt, effectiveModel, aspectRatio, count, verifyErr, txt), nil
		}
		rev := firstNonEmpty(img.RevisedPrompt, img.Caption)
		if revisedPrompt == "" && rev != "" {
			revisedPrompt = rev
		}

		parents := buildAssetParents(resolvedRefs.SourceMedias, mediaRef)
		extra := encodeGeneratedAssetExtra(rev, quality, durationMs, batchCount, effectiveModel, projectName)
		if run.Host != nil {
			// 通用媒体资产元数据落库为尽力写入，宿主未启用或偶发失败时不阻断已生成图片的返回。
			_ = run.Media().UpsertAsset(ctx, pluginapi.MediaAssetUpsertRequest{
				MediaRef:    mediaRef,
				Kind:        assetKindGenerated,
				Source:      s.pluginID,
				Title:       cleanAsk,
				Prompt:      cleanPrompt,
				Model:       cleanModel,
				AspectRatio: cleanRatio,
				SessionID:   cleanSID,
				CallID:      cleanCallID,
				BatchIndex:  i,
				Width:       max(0, w),
				Height:      max(0, h),
				Extra:       extra,
				Parents:     parents,
			})
		}

		createdAt := now.Add(time.Duration(i) * time.Millisecond)
		cardShots = append(cardShots, CardShot{
			ID:            newShotID(),
			MediaRef:      mediaRef,
			ThumbRef:      mediaRef,
			MIME:          mimeType,
			Width:         max(0, w),
			Height:        max(0, h),
			Title:         sanitizeSingleLine(firstNonEmpty(askText, prompt, MediaFilename(mediaRef)), pluginapi.MaxViewTitleRunes),
			Prompt:        cleanPrompt,
			RevisedPrompt: sanitizeMultiLine(rev, pluginapi.MaxViewTextBytes),
			Model:         cleanModel,
			ModelName:     cleanModel,
			AspectRatio:   cleanRatio,
			SessionID:     cleanSID,
			ToolCallID:    cleanCallID,
			BatchIndex:    i,
			CreatedAtUnix: max(int64(0), createdAt.Unix()),
		})
		refStrings = append(refStrings, mediaRef)
		outMediaRefs = append(outMediaRefs, pluginapi.MediaRef{
			URI:      mediaRef,
			MediaURI: mediaRef,
			MimeType: mimeType,
			Alt:      sanitizeSingleLine(prompt, 120),
		})
	}

	emitToolProgress(ctx, run, ProgressPayload{
		Stage:       "completed",
		Model:       effectiveModel,
		ModelName:   effectiveModel,
		AspectRatio: aspectRatio,
		Quality:     quality,
		Count:       len(cardShots),
		Edit:        isEdit,
		StartedAt:   startedAt.UnixMilli(),
		ShapeHint:   shapeHint,
		Prompt:      prompt,
	}, txt.completedStage, 100)

	detailsBytes, err := json.Marshal(ToolOutputDetails{
		Title:          txt.cardTitle,
		Prompt:         prompt,
		Model:          effectiveModel,
		ModelName:      effectiveModel,
		Protocol:       protocol,
		AspectRatio:    aspectRatio,
		Quality:        quality,
		Background:     background,
		Count:          len(cardShots),
		RequestedCount: count,
		Edit:           isEdit,
		DurationMs:     durationMs,
		ShapeHint:      shapeHint,
		SourceMedias:   resolvedRefs.SourceMedias,
		MediaRefs:      refStrings,
		RevisedPrompt:  revisedPrompt,
		Items:          cardShots,
		Status:         "completed",
		StatusTone:     "success",
	})
	if err != nil {
		return pluginapi.ToolResult{}, pluginapi.NewError(pluginapi.CodeInvalidResult, "failed to encode image_generate details")
	}

	summary := generatedSummaryText(txt, len(cardShots), effectiveModel)
	contentLines := make([]string, 0, len(cardShots)+1)
	contentLines = append(contentLines, summary)
	for _, shot := range cardShots {
		if shot.Width > 0 && shot.Height > 0 {
			contentLines = append(contentLines, fmt.Sprintf("%s (%d×%d)", shot.MediaRef, shot.Width, shot.Height))
			continue
		}
		contentLines = append(contentLines, shot.MediaRef)
	}
	return pluginapi.ToolResult{
		Content:      strings.Join(contentLines, "\n"),
		Images:       outMediaRefs,
		Summary:      summary,
		Details:      detailsBytes,
		Instructions: "Generated images are already shown directly to the user in an interactive card with preview, edit, and download controls. Do not post-process, upscale, save workspace copies, or emit download links unless the user explicitly asked for a local file or exact pixel dimensions. Treat media:// refs as managed media handles—never pass them to ls/read/glob/grep.",
	}, nil
}

func (s *imageService) upsertReferenceAssets(
	ctx context.Context,
	run pluginsdk.ToolRun,
	sessionID, projectName string,
	nodes []referenceInputNode,
) {
	if run.Host == nil || len(nodes) == 0 {
		return
	}
	cleanSID := sanitizeOpaqueRef(sessionID)
	refExtra := encodeReferenceAssetExtra(projectName)
	for _, node := range nodes {
		if !node.FromWorkspace && isRegisteredMediaAsset(ctx, run, node.MediaRef) {
			continue
		}
		// 非生图参考图按需登记为 reference 资产，落库失败不阻断已生成图片的返回。
		_ = run.Media().UpsertAsset(ctx, pluginapi.MediaAssetUpsertRequest{
			MediaRef:  node.MediaRef,
			Kind:      assetKindReference,
			Source:    s.pluginID,
			SessionID: cleanSID,
			Width:     max(0, node.Width),
			Height:    max(0, node.Height),
			Extra:     refExtra,
		})
	}
}

func isRegisteredMediaAsset(ctx context.Context, run pluginsdk.ToolRun, mediaRef string) bool {
	if run.Host == nil || !pluginapi.IsSafeMediaRef(mediaRef) {
		return false
	}
	resp, err := run.Media().Lineage(ctx, pluginapi.MediaAssetLineageRequest{MediaRef: mediaRef})
	if err != nil {
		return false
	}
	return strings.TrimSpace(resp.Root.Kind) != ""
}

func buildAssetParents(sources []string, selfRef string) []pluginapi.MediaAssetParent {
	if len(sources) == 0 {
		return nil
	}
	parents := make([]pluginapi.MediaAssetParent, 0, min(len(sources), pluginapi.MaxMediaAssetParents))
	seen := make(map[string]bool, len(sources))
	for _, src := range sources {
		ref := strings.TrimSpace(src)
		if ref == "" || !pluginapi.IsSafeMediaRef(ref) || mediaRefsSameObject(ref, selfRef) || seen[ref] {
			continue
		}
		seen[ref] = true
		parents = append(parents, pluginapi.MediaAssetParent{
			MediaRef: ref,
			Relation: lineageRelationEdit,
		})
		if len(parents) >= pluginapi.MaxMediaAssetParents {
			break
		}
	}
	if len(parents) == 0 {
		return nil
	}
	return parents
}

func encodeGeneratedAssetExtra(
	revisedPrompt, quality string,
	durationMs int64,
	batchCount int,
	modelName, projectName string,
) json.RawMessage {
	extra := generatedAssetExtra{
		RevisedPrompt: sanitizeMultiLine(revisedPrompt, pluginapi.MaxMediaAssetExtraBytes),
		Quality:       sanitizeSingleLine(quality, pluginapi.MaxViewShortTextRunes),
		DurationMs:    max(int64(0), durationMs),
		BatchCount:    max(0, batchCount),
		ModelName:     sanitizeSingleLine(modelName, pluginapi.MaxViewShortTextRunes),
		ProjectName:   sanitizeSingleLine(projectName, pluginapi.MaxViewShortTextRunes),
	}
	raw, err := json.Marshal(extra)
	if err != nil || string(raw) == "{}" {
		return nil
	}
	if len(raw) <= pluginapi.MaxMediaAssetExtraBytes {
		return raw
	}
	// 当润色提示词过长导致 extra 超过 16 KiB 硬上限时，按字符边界二分裁剪 revisedPrompt 保底落库其余字段。
	runes := []rune(extra.RevisedPrompt)
	lo, hi := 0, len(runes)
	var best json.RawMessage
	for lo <= hi {
		mid := (lo + hi) / 2
		extra.RevisedPrompt = string(runes[:mid])
		cand, mErr := json.Marshal(extra)
		if mErr == nil && len(cand) <= pluginapi.MaxMediaAssetExtraBytes {
			best = cand
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if len(best) > 0 && string(best) != "{}" {
		return best
	}
	return nil
}

func encodeReferenceAssetExtra(projectName string) json.RawMessage {
	clean := sanitizeSingleLine(projectName, pluginapi.MaxViewShortTextRunes)
	if clean == "" {
		return nil
	}
	raw, err := json.Marshal(struct {
		ProjectName string `json:"projectName"`
	}{ProjectName: clean})
	if err != nil || len(raw) > pluginapi.MaxMediaAssetExtraBytes {
		return nil
	}
	return raw
}

func newShotID() string {
	var b [8]byte
	// crypto/rand 读取在 Go 1.22 标准库中保证安全，仅用于生成卡片单图不透明展示 ID。
	_, _ = rand.Read(b[:])
	return "img-" + hex.EncodeToString(b[:])
}

func emitToolProgress(ctx context.Context, run pluginsdk.ToolRun, payload ProgressPayload, message string, percent float64) {
	if run.Host == nil {
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	// 进度通知为尽力推送，通道繁忙或测试提前结束时不阻断生图主链路。
	_ = run.Progress(ctx, pluginapi.ToolProgress{
		CallID:  run.Call.CallID,
		Stage:   payload.Stage,
		Message: message,
		Percent: percent,
		Chunk:   string(raw) + "\n",
	})
}

func verifyGeneratedImage(
	ctx context.Context,
	run pluginsdk.ToolRun,
	mediaRef string,
	img pluginsdk.GeneratedImage,
) (width, height int, mimeType string, err error) {
	width = img.Width
	height = img.Height
	mimeType = strings.TrimSpace(img.Mime)

	needProbe := width <= 0 || height <= 0 || mimeType == ""
	if needProbe && run.Host != nil {
		obj, readErr := run.Media().Read(ctx, mediaRef)
		if readErr == nil && strings.TrimSpace(obj.DataBase64) != "" {
			raw, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(obj.DataBase64))
			if decErr != nil {
				return 0, 0, "", fmt.Errorf("invalid base64 generated image: %w", decErr)
			}
			mt, _, w, h, valErr := ValidateImageBytes(raw)
			if valErr != nil {
				return 0, 0, "", fmt.Errorf("generated image failed validation: %w", valErr)
			}
			return w, h, mt, nil
		}
		if readErr != nil {
			var perr *pluginapi.Error
			// 若宿主未回存可读对象（如部分测试桩），仅在错误不是非法格式时平滑回退到元数据推断。
			if !errors.As(readErr, &perr) || (perr.Code != pluginapi.CodeNotFound && perr.Code != pluginapi.CodeUnsupported && perr.Code != pluginapi.CodePermissionDenied) {
				return 0, 0, "", readErr
			}
		}
	}

	if mimeType == "" {
		mimeType = mimeFromMediaRef(mediaRef)
	}
	if mimeType == "" {
		mimeType = "image/png"
	}
	return width, height, mimeType, nil
}

func fetchSessionContext(ctx context.Context, run pluginsdk.ToolRun, sessionID string) (projectName, askText string) {
	if run.Host == nil || sessionID == "" {
		return "", ""
	}
	sess, err := run.Sessions().Get(ctx, sessionID)
	if err != nil {
		return "", ""
	}
	projectName = strings.TrimSpace(sess.ProjectName)
	for i := len(sess.UserUtterances) - 1; i >= 0; i-- {
		if u := StripAttachmentMarkers(sess.UserUtterances[i], nil); u != "" {
			askText = truncateRunes(u, maxAskRunes)
			break
		}
	}
	return projectName, askText
}

func deniedToolResult(prompt, model, ratio string, count int, txt imageTexts) pluginapi.ToolResult {
	const msg = "User denied access to image path outside the project workspace."
	detailsBytes, _ := json.Marshal(ToolOutputDetails{
		Title:          txt.cardTitle,
		Prompt:         prompt,
		Model:          model,
		ModelName:      model,
		AspectRatio:    ratio,
		Count:          count,
		RequestedCount: count,
		Status:         "denied",
		StatusTone:     "warning",
		Error:          msg,
		ErrorText:      msg,
	})
	return pluginapi.ToolResult{
		Content: msg,
		IsError: true,
		Summary: txt.deniedSummary,
		Details: detailsBytes,
	}
}

func errorToolResult(prompt, model, ratio string, count int, err error, txt imageTexts) pluginapi.ToolResult {
	detailsBytes, _ := json.Marshal(ToolOutputDetails{
		Title:          txt.cardTitle,
		Prompt:         prompt,
		Model:          model,
		ModelName:      model,
		AspectRatio:    ratio,
		Count:          count,
		RequestedCount: count,
		Status:         "error",
		StatusTone:     "danger",
		Error:          err.Error(),
		ErrorText:      err.Error(),
		ErrorInfo:      ClassifyToolError(err),
	})
	return pluginapi.ToolResult{
		Content: "image_generate failed: " + err.Error(),
		IsError: true,
		Summary: txt.failedSummary,
		Details: detailsBytes,
	}
}

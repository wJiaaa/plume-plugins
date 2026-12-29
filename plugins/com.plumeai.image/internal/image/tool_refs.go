// tool_refs.go 负责 image_generate 纯契约参考图输入解析：
// 直接基于 media.rw/list_meta 由新到旧确定性解析 #1/#2 会话历史图（涵盖生图/上传/截屏/批注），
// 支持 media:// 引用、工作区路径读取与严格魔数校验，以及工作区外/敏感路径经 approval.request 的显式用户审批拦截。
package image

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	maxRefImageBytes     = 16 * 1024 * 1024
	maxAskRunes          = 600
	maxListMetaPages     = 5
	approveActionExtRead = "read_external_image"
)

var hashRefRe = regexp.MustCompile(`^#(\d+)$`)

type referenceInputNode struct {
	MediaRef      string
	MediaType     string
	Width         int
	Height        int
	FromWorkspace bool
}

type resolvedInputImages struct {
	SourceMedias   []string
	ShapeHint      float64
	ReferenceNodes []referenceInputNode
	EditCount      int
}

type sessionImageCandidate struct {
	MediaRef  string
	MediaType string
	Width     int
	Height    int
	At        time.Time
	ListOrder int
}

// collectSessionHistoryImages 通过宿主 media.rw/list_meta 聚合当前会话图片（涵盖生图、用户上传、截屏与批注），
// 按更新时间由新到旧确定性排序，确保 #1 恒为当前会话最新一张图片。
func collectSessionHistoryImages(ctx context.Context, run pluginsdk.ToolRun) []sessionImageCandidate {
	sid := strings.TrimSpace(run.Call.SessionID)
	if sid == "" || run.Host == nil {
		return nil
	}

	byKey := make(map[string]*sessionImageCandidate)
	orderKeys := make([]string, 0, 16)
	baseToKey := make(map[string]string)

	upsert := func(cand sessionImageCandidate) {
		normRef, ok := NormalizeMediaRef(cand.MediaRef, sid)
		if !ok {
			return
		}
		cand.MediaRef = normRef
		base := MediaFilename(normRef)
		if existing, exists := byKey[normRef]; exists {
			mergeCandidate(existing, cand)
			return
		}
		if base != "" {
			if prevKey, exists := baseToKey[base]; exists {
				if existing, ok := byKey[prevKey]; ok {
					mergeCandidate(existing, cand)
					return
				}
			}
		}
		cp := cand
		byKey[normRef] = &cp
		orderKeys = append(orderKeys, normRef)
		if base != "" {
			baseToKey[base] = normRef
		}
	}

	metaItems := fetchSessionMediaMeta(ctx, run.Media(), sid)
	for idx, item := range metaItems {
		if item.MIME != "" && !isSupportedImageMIME(item.MIME) {
			continue
		}
		var at time.Time
		if item.UpdatedAtUnix > 0 {
			at = time.Unix(item.UpdatedAtUnix, 0)
		}
		upsert(sessionImageCandidate{
			MediaRef:  item.MediaRef,
			MediaType: item.MIME,
			Width:     item.Width,
			Height:    item.Height,
			At:        at,
			ListOrder: idx,
		})
	}

	out := make([]sessionImageCandidate, 0, len(orderKeys))
	for _, k := range orderKeys {
		out = append(out, *byKey[k])
	}
	sort.SliceStable(out, func(i, j int) bool {
		return compareSessionCandidateNewestFirst(out[i], out[j]) < 0
	})
	return out
}

func mergeCandidate(dst *sessionImageCandidate, src sessionImageCandidate) {
	if dst.MediaType == "" && src.MediaType != "" {
		dst.MediaType = src.MediaType
	}
	if dst.Width <= 0 && src.Width > 0 {
		dst.Width = src.Width
	}
	if dst.Height <= 0 && src.Height > 0 {
		dst.Height = src.Height
	}
	if dst.ListOrder < 0 && src.ListOrder >= 0 {
		dst.ListOrder = src.ListOrder
	}
	if dst.At.IsZero() && !src.At.IsZero() {
		dst.At = src.At
	} else if !dst.At.IsZero() && !src.At.IsZero() && src.At.After(dst.At) {
		dst.At = src.At
	}
}

func compareSessionCandidateNewestFirst(a, b sessionImageCandidate) int {
	if !a.At.Equal(b.At) {
		if a.At.After(b.At) {
			return -1
		}
		return 1
	}
	// 同时间戳时保留 list_meta 原始同消息先后顺序（如 upload-A 在 upload-B 之前），其次按引用字典序。
	if a.ListOrder >= 0 && b.ListOrder >= 0 && a.ListOrder != b.ListOrder {
		if a.ListOrder < b.ListOrder {
			return -1
		}
		return 1
	}
	return strings.Compare(a.MediaRef, b.MediaRef)
}

func fetchSessionMediaMeta(ctx context.Context, media *pluginsdk.MediaClient, sessionID string) []pluginapi.MediaMetaItem {
	if media == nil || sessionID == "" {
		return nil
	}
	var all []pluginapi.MediaMetaItem
	offset := 0
	for page := 0; page < maxListMetaPages; page++ {
		resp, err := media.ListMeta(ctx, pluginapi.MediaListMetaRequest{
			SessionID: sessionID,
			Offset:    offset,
			Limit:     pluginapi.MaxViewListLimit,
		})
		if err != nil {
			// 宿主未提供 list_meta 或测试未开启该动作时返回已收集部分，由调用方按空历史报错。
			return all
		}
		all = append(all, resp.Items...)
		if !resp.HasMore || len(resp.Items) == 0 {
			break
		}
		offset += len(resp.Items)
	}
	return all
}

func isSupportedImageMIME(mt string) bool {
	low := strings.ToLower(strings.TrimSpace(mt))
	if semi := strings.IndexByte(low, ';'); semi >= 0 {
		low = strings.TrimSpace(low[:semi])
	}
	switch low {
	case "image/png", "image/jpeg", "image/jpg", "image/gif", "image/webp":
		return true
	default:
		return false
	}
}

func resolveInputImages(ctx context.Context, run pluginsdk.ToolRun, refs []string) (resolvedInputImages, bool, error) {
	var res resolvedInputImages
	if len(refs) == 0 {
		return res, false, nil
	}

	sid := strings.TrimSpace(run.Call.SessionID)
	var history []sessionImageCandidate
	historyLoaded := false
	seenSource := make(map[string]bool)

	recordSource := func(mediaRef, mediaType string, w, h int, fromWorkspace bool) {
		if w > 0 && h > 0 && res.ShapeHint <= 0 {
			res.ShapeHint = float64(w) / float64(h)
		}
		normRef, ok := NormalizeMediaRef(mediaRef, sid)
		if !ok {
			return
		}
		if !seenSource[normRef] {
			seenSource[normRef] = true
			res.SourceMedias = append(res.SourceMedias, normRef)
			res.ReferenceNodes = append(res.ReferenceNodes, referenceInputNode{
				MediaRef:      normRef,
				MediaType:     mediaType,
				Width:         w,
				Height:        h,
				FromWorkspace: fromWorkspace,
			})
		}
	}

	for _, rawRef := range refs {
		ref := strings.TrimSpace(rawRef)
		if ref == "" {
			continue
		}

		// 1. #N 会话历史图索引（由新到旧，#1 为最新一张）。
		if m := hashRefRe.FindStringSubmatch(ref); len(m) == 2 {
			if !historyLoaded {
				history = collectSessionHistoryImages(ctx, run)
				historyLoaded = true
			}
			idx, _ := strconv.Atoi(m[1])
			if idx < 1 || idx > len(history) {
				return resolvedInputImages{}, false, fmt.Errorf("reference %s out of range (session has %d image(s))", ref, len(history))
			}
			cand := history[idx-1]
			mt, w, h, err := probeMediaRef(ctx, run, cand.MediaRef, cand.MediaType, cand.Width, cand.Height)
			if err != nil {
				return resolvedInputImages{}, false, fmt.Errorf("read %s: %w", ref, err)
			}
			recordSource(cand.MediaRef, mt, w, h, false)
			res.EditCount++
			continue
		}

		// 2. 直接 media:// 媒体引用。
		if strings.HasPrefix(ref, mediaRefPrefix) {
			if !pluginapi.IsSafeMediaRef(ref) {
				return resolvedInputImages{}, false, fmt.Errorf("unsafe media reference %q", ref)
			}
			mt, w, h, err := probeMediaRef(ctx, run, ref, mimeFromMediaRef(ref), 0, 0)
			if err != nil {
				return resolvedInputImages{}, false, fmt.Errorf("reference %q: %w", ref, err)
			}
			recordSource(ref, mt, w, h, false)
			res.EditCount++
			continue
		}

		// 3. 文件路径引用：区分工作区内相对路径 vs 越界/绝对/敏感路径。
		pathInfo, pathErr := classifyPathReference(ref, run.Call.CWD)
		if pathErr != nil {
			return resolvedInputImages{}, false, fmt.Errorf("invalid image path %q: %w", ref, pathErr)
		}
		if pathInfo.OutsideWorkspace || pathInfo.Sensitive {
			allowed, appErr := requestExternalImageApproval(ctx, run, ref, pathInfo)
			if appErr != nil || !allowed {
				return resolvedInputImages{}, true, nil
			}
		}

		fileRes, readErr := run.Workspace().Read(ctx, pathInfo.ReadPath)
		if readErr != nil {
			return resolvedInputImages{}, false, fmt.Errorf("read image file %q: %w", ref, readErr)
		}
		raw, mt, w, h, valErr := decodeWorkspaceImageContent(fileRes.Content)
		if valErr != nil {
			return resolvedInputImages{}, false, fmt.Errorf("reference %q is not a valid image: %w", ref, valErr)
		}

		savedRef := saveReferenceToMedia(ctx, run, MediaFilename(pathInfo.ReadPath), mt, raw)
		if savedRef != "" {
			recordSource(savedRef, mt, w, h, true)
		} else if w > 0 && h > 0 && res.ShapeHint <= 0 {
			res.ShapeHint = float64(w) / float64(h)
		}
		res.EditCount++
	}

	return res, false, nil
}

// decodeWorkspaceImageContent 解析经 workspace.read 返回的图片内容：
// 因为 workspace.read 走 UTF-8 JSON 字符串通道，所以先校验原始字节，
// 再兼容 data:image/*;base64, 与标准 Base64 编码载荷，无论哪种形式均须通过 ValidateImageBytes 严格魔数与尺寸校验。
func decodeWorkspaceImageContent(content string) (raw []byte, mediaType string, width, height int, err error) {
	if len(content) == 0 {
		return nil, "", 0, 0, errors.New("empty image file")
	}
	direct := []byte(content)
	if len(direct) <= maxRefImageBytes {
		if mt, _, w, h, vErr := ValidateImageBytes(direct); vErr == nil {
			return direct, mt, w, h, nil
		}
	}

	trimmed := strings.TrimSpace(content)
	b64Body := trimmed
	if strings.HasPrefix(strings.ToLower(trimmed), "data:image/") {
		if idx := strings.Index(trimmed, ";base64,"); idx > 0 {
			b64Body = strings.TrimSpace(trimmed[idx+len(";base64,"):])
		}
	}
	if len(b64Body) >= 16 && len(b64Body) <= ((maxRefImageBytes+2)/3)*4+64 {
		if decoded, decErr := base64.StdEncoding.DecodeString(b64Body); decErr == nil && len(decoded) > 0 && len(decoded) <= maxRefImageBytes {
			if mt, _, w, h, vErr := ValidateImageBytes(decoded); vErr == nil {
				return decoded, mt, w, h, nil
			} else {
				return nil, "", 0, 0, vErr
			}
		}
	}
	if len(direct) > maxRefImageBytes {
		return nil, "", 0, 0, fmt.Errorf("image file size out of bounds (max %d bytes)", maxRefImageBytes)
	}
	_, _, _, _, vErr := ValidateImageBytes(direct)
	return nil, "", 0, 0, vErr
}

func probeMediaRef(
	ctx context.Context,
	run pluginsdk.ToolRun,
	mediaRef, hintMIME string,
	hintW, hintH int,
) (mediaType string, width, height int, err error) {
	if run.Host != nil {
		obj, readErr := run.Media().Read(ctx, mediaRef)
		if readErr == nil && strings.TrimSpace(obj.DataBase64) != "" {
			raw, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(obj.DataBase64))
			if decErr != nil {
				return "", 0, 0, fmt.Errorf("invalid base64 media content: %w", decErr)
			}
			mt, _, w, h, valErr := ValidateImageBytes(raw)
			if valErr != nil {
				return "", 0, 0, valErr
			}
			return mt, w, h, nil
		}
		if readErr != nil {
			var perr *pluginapi.Error
			isNotFound := errors.As(readErr, &perr) && (perr.Code == pluginapi.CodeNotFound || perr.Code == pluginapi.CodeUnsupported)
			if !isNotFound || hintW <= 0 || hintH <= 0 {
				return "", 0, 0, readErr
			}
		}
	}
	mt := strings.TrimSpace(hintMIME)
	if mt == "" {
		mt = mimeFromMediaRef(mediaRef)
	}
	if mt == "" {
		mt = "image/png"
	}
	return mt, hintW, hintH, nil
}

func saveReferenceToMedia(ctx context.Context, run pluginsdk.ToolRun, name, mimeType string, raw []byte) string {
	if run.Host == nil || len(raw) == 0 {
		return ""
	}
	obj, err := run.Media().Save(ctx, pluginsdk.MediaSaveRequest{
		Name:       name,
		MimeType:   mimeType,
		DataBase64: base64.StdEncoding.EncodeToString(raw),
	})
	if err != nil {
		return ""
	}
	ref, ok := NormalizeMediaRef(obj.URI, run.Call.SessionID)
	if !ok {
		return ""
	}
	return ref
}

type pathRefClassification struct {
	ReadPath         string
	OutsideWorkspace bool
	Sensitive        bool
	Reason           string
}

func classifyPathReference(rawRef, cwd string) (pathRefClassification, error) {
	ref := strings.TrimSpace(rawRef)
	if ref == "" || strings.ContainsRune(ref, '\x00') {
		return pathRefClassification{}, errors.New("empty or null-byte path")
	}
	for _, r := range ref {
		if r < 0x20 || r == 0x7f {
			return pathRefClassification{}, errors.New("path contains control character")
		}
	}

	slashRef := strings.ReplaceAll(ref, `\`, "/")
	isHome := slashRef == "~" || strings.HasPrefix(slashRef, "~/")
	isWinDrive := len(slashRef) >= 2 &&
		((slashRef[0] >= 'a' && slashRef[0] <= 'z') || (slashRef[0] >= 'A' && slashRef[0] <= 'Z')) &&
		slashRef[1] == ':'
	isUNC := strings.HasPrefix(slashRef, "//")
	isAbs := strings.HasPrefix(slashRef, "/") || isWinDrive || isUNC

	info := pathRefClassification{
		ReadPath:  ref,
		Sensitive: isSensitivePath(slashRef),
	}
	switch {
	case isHome:
		info.OutsideWorkspace = true
	case isAbs:
		if rel, inside := relativeWithinCWD(slashRef, cwd); inside {
			info.ReadPath = rel
		} else {
			info.OutsideWorkspace = true
		}
	default:
		cleaned := path.Clean(slashRef)
		outside := cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/")
		if !outside && !info.Sensitive {
			info.ReadPath = cleaned
			return info, nil
		}
		info.OutsideWorkspace = outside
	}
	if info.OutsideWorkspace || info.Sensitive {
		info.Reason = buildPathApprovalReason(info)
	}
	return info, nil
}

func relativeWithinCWD(absSlash, cwd string) (string, bool) {
	normCWD := strings.TrimSpace(strings.ReplaceAll(cwd, `\`, "/"))
	if normCWD == "" {
		return "", false
	}
	cleanCWD := strings.TrimRight(path.Clean(normCWD), "/")
	cleanAbs := path.Clean(absSlash)
	if cleanCWD == "" || cleanCWD == "." {
		return "", false
	}
	prefix := cleanCWD + "/"
	if !strings.HasPrefix(cleanAbs, prefix) {
		return "", false
	}
	rel := strings.TrimPrefix(cleanAbs, prefix)
	if rel == "" || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false
	}
	return rel, true
}

func isSensitivePath(slashPath string) bool {
	lower := strings.ToLower(slashPath)
	segs := strings.Split(lower, "/")
	for _, seg := range segs {
		switch seg {
		case ".ssh", ".aws", ".gnupg", ".kube", "credentials.json", "auth.json",
			"id_rsa", "id_ed25519", "id_ecdsa", ".npmrc", ".netrc", ".env":
			return true
		}
		if strings.HasPrefix(seg, ".env.") {
			return true
		}
	}
	return false
}

func buildPathApprovalReason(info pathRefClassification) string {
	if info.Sensitive {
		return "Requested reference image points to a protected credential or secret path and requires explicit user approval."
	}
	if info.OutsideWorkspace {
		return "Requested reference image path is outside the project workspace and requires explicit user approval."
	}
	return "Requested reference image requires explicit user approval."
}

func requestExternalImageApproval(
	ctx context.Context,
	run pluginsdk.ToolRun,
	rawRef string,
	info pathRefClassification,
) (bool, error) {
	if run.Host == nil {
		return false, nil
	}
	title := "Read image outside workspace"
	if info.Sensitive {
		title = "Read protected path as reference image"
	}
	res, err := run.Approve(ctx, pluginsdk.ApproveRequest{
		Op:          pluginsdk.ApproveOpConfirm,
		ForceHuman:  info.Sensitive,
		Title:       title,
		Description: info.Reason,
		Reason:      info.Reason,
		Action:      approveActionExtRead,
		// 敏感路径严禁勾选「总是允许」，杜绝凭据目录提权。
		AllowAlways: !info.Sensitive,
		Subject:     rawRef,
	})
	if err != nil {
		return false, err
	}
	return res.IsApproved(), nil
}

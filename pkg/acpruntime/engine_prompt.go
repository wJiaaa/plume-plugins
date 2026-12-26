// engine_prompt.go 实现系统提示词三路递送、上下文/简报拼装、多模态媒体块构建
// 以及面向支持 @path 的方言的 resource_link 安全扫描（防软链越界 + 1 MiB 上限）。
package acpruntime

import (
	"context"
	"encoding/base64"
	"mime"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	MaxAttachmentImageBytes = 10 * 1024 * 1024
	MaxAttachmentTextBytes  = 1 * 1024 * 1024
	MaxTotalAttachmentBytes = 20 * 1024 * 1024
	mediaReadChunkBytes     = 180 * 1024
	maxFileMentionLinks     = 32
	minBriefingByteBudget   = 16 * 1024
	briefingReserveOverhead = 4 * 1024
)

// computeBriefingByteBudget 在存在字节预算上限时，为系统提示词与当前用户输入预留空间后计算 Briefing 字节预算，
// 防止下游 PreprocessPrompt 从尾部截断最新对话轮次。
func computeBriefingByteBudget(specBudget int, hasPreprocess bool, sysAppend, userText string) int {
	totalBudget := specBudget
	if totalBudget <= 0 && hasPreprocess {
		totalBudget = PromptBudgetBytes
	}
	if totalBudget <= 0 {
		return 0
	}
	avail := totalBudget - len(sysAppend) - len(userText) - briefingReserveOverhead
	if avail < minBriefingByteBudget {
		return min(minBriefingByteBudget, max(1024, totalBudget/2))
	}
	return avail
}

var (
	supportedRasterImageMimes = map[string]bool{
		"image/png": true, "image/jpeg": true, "image/webp": true, "image/bmp": true,
	}
	supportedAudioMimes = map[string]bool{
		"audio/aac": true, "audio/flac": true, "audio/mp3": true, "audio/mpeg": true, "audio/mp4": true,
		"audio/m4a": true, "audio/x-m4a": true, "audio/ogg": true, "audio/wav": true, "audio/x-wav": true, "audio/webm": true,
	}
	supportedTextMimes = map[string]bool{
		"application/json": true, "application/ld+json": true, "application/javascript": true, "application/typescript": true,
		"application/xml": true, "application/yaml": true, "application/x-yaml": true, "application/x-sh": true, "application/toml": true,
	}
)

// PromptAttachmentCapabilities 描述远端 ACP Agent 宣告的 promptCapabilities 媒体输入支持情况。
type PromptAttachmentCapabilities struct {
	Image           bool
	Audio           bool
	EmbeddedContext bool
	ResourceLinks   bool
}

// ResolvePromptCapabilities 从 initialize 响应解析 promptCapabilities（严格按对端声明取值）。
func ResolvePromptCapabilities(initResult *acpkit.InitializeResult) PromptAttachmentCapabilities {
	var caps PromptAttachmentCapabilities
	if initResult == nil {
		return caps
	}
	pc := initResult.Capabilities.Session.Prompt
	caps.Image = pc.Image
	caps.Audio = pc.Audio
	caps.EmbeddedContext = pc.EmbeddedContext
	if v, ok := pc.Meta["resourceLinks"].(bool); ok {
		caps.ResourceLinks = v
	} else if v, ok := pc.Meta["resource_links"].(bool); ok {
		caps.ResourceLinks = v
	}
	return caps
}

// SystemPromptDelivery 复用标准 acpkit.SystemPromptDelivery。
type SystemPromptDelivery = acpkit.SystemPromptDelivery

// ResolveSystemPromptDelivery 委托 acpkit.ResolveSystemPromptDelivery 决策系统提示词递送通道。
func ResolveSystemPromptDelivery(dialect acpkit.Dialect, initResult *acpkit.InitializeResult, appendText string) SystemPromptDelivery {
	if dialect == nil {
		dialect = acpkit.BaseDialect{}
	}
	return acpkit.ResolveSystemPromptDelivery(dialect, initResult, appendText)
}

// AssembleTurnPrompt 委托 enginekit.AssembleTurnPrompt 组装指令、动态 SystemPromptAppend 增量与简报前缀。
func AssembleTurnPrompt(
	in enginekit.PromptAssemblyInput,
	defuseFn func(text string, knownCommands []acpkit.SlashCommand) string,
	knownCommands []acpkit.SlashCommand,
) enginekit.PromptAssemblyResult {
	in.TrackSystemPromptChanges = true
	if defuseFn != nil {
		in.DefuseSlash = func(s string) string {
			return defuseFn(s, knownCommands)
		}
	}
	return enginekit.AssembleTurnPrompt(in)
}

// PromptBuildOptions 描述构造 ACP session/prompt 内容块所需的全部方言与工作区上下文。
type PromptBuildOptions struct {
	Host              *pluginsdk.Host
	UserText          string
	PrefixText        string
	Attachments       []pluginapi.MediaRef
	Caps              PromptAttachmentCapabilities
	IsUserMessage     bool
	PreprocessPrompt  func(text string, isUserMessage bool) string
	LinksFileMentions bool
	CanonicalCWD      string
	ExtraRoots        []string
}

// BuildPromptBlocksWithOptions 按远端能力与方言规则构造文本、图片、音频、内嵌资源及 @path resource_link 内容块。
func BuildPromptBlocksWithOptions(ctx context.Context, opts PromptBuildOptions) ([]acpkit.ContentBlock, error) {
	var blocks []acpkit.ContentBlock
	var fallbackNotes []string
	totalRawBytes := 0
	seenLinkPaths := make(map[string]struct{}, 8)

	allowedRoots := buildAllowedMentionRoots(opts.CanonicalCWD, opts.ExtraRoots)

	for _, att := range opts.Attachments {
		mediaURI := strings.TrimSpace(att.MediaURI)
		plainURI := strings.TrimSpace(att.URI)
		if mediaURI == "" && strings.HasPrefix(strings.ToLower(plainURI), "media://") {
			mediaURI = plainURI
		}
		if mediaURI == "" {
			if plainURI != "" && (opts.Caps.ResourceLinks || opts.LinksFileMentions) {
				if link, ok := buildSafeResourceLinkFromPath(plainURI, allowedRoots, seenLinkPaths); ok {
					blocks = append(blocks, link)
				}
			}
			continue
		}

		mimeType := normalizeAttachmentMIME(att.MimeType)
		if opts.Host == nil {
			fallbackNotes = append(fallbackNotes, msgAttachMediaUnavailable(attachmentLabel(att, mediaURI)))
			continue
		}
		if mimeType != "" && !isAnySupportedAttachmentMIME(mimeType, opts.Caps) {
			if supportedRasterImageMimes[mimeType] && !opts.Caps.Image {
				fallbackNotes = append(fallbackNotes, msgAttachImageUnsupported(attachmentLabel(att, mediaURI)))
			} else {
				fallbackNotes = append(fallbackNotes, msgAttachMimeUnsupported(attachmentLabel(att, mediaURI), mimeType))
			}
			continue
		}
		rawBytes, readMime, tooLarge, err := readMediaChunked(ctx, opts.Host, mediaURI)
		if tooLarge {
			fallbackNotes = append(fallbackNotes, msgAttachTooLarge(attachmentLabel(att, mediaURI)))
			continue
		}
		if err != nil {
			fallbackNotes = append(fallbackNotes, msgAttachReadFailed(attachmentLabel(att, mediaURI)))
			continue
		}
		actualMime := normalizeAttachmentMIME(readMime)
		if actualMime == "" {
			actualMime = mimeType
		}
		if sniffed := sniffRasterImageMIME(rawBytes); sniffed != "" {
			actualMime = sniffed
		} else if supportedRasterImageMimes[actualMime] && len(rawBytes) >= 4 && isGIFHeader(rawBytes) {
			actualMime = "image/gif"
		}
		if len(rawBytes) == 0 {
			fallbackNotes = append(fallbackNotes, msgAttachEmpty(attachmentLabel(att, mediaURI)))
			continue
		}
		if totalRawBytes+len(rawBytes) > MaxTotalAttachmentBytes {
			fallbackNotes = append(fallbackNotes, msgAttachBudgetExceeded(attachmentLabel(att, mediaURI)))
			continue
		}
		switch {
		case supportedRasterImageMimes[actualMime] && opts.Caps.Image:
			totalRawBytes += len(rawBytes)
			blocks = append(blocks, acpkit.ContentBlock{
				Type:     "image",
				MimeType: actualMime,
				Data:     base64.StdEncoding.EncodeToString(rawBytes),
			})
		case supportedAudioMimes[actualMime] && opts.Caps.Audio:
			totalRawBytes += len(rawBytes)
			blocks = append(blocks, acpkit.ContentBlock{
				Type:     "audio",
				MimeType: actualMime,
				Data:     base64.StdEncoding.EncodeToString(rawBytes),
			})
		case isSupportedTextMIME(actualMime) && opts.Caps.EmbeddedContext:
			decodedText, okText := decodeAttachmentText(rawBytes)
			if len(rawBytes) > MaxAttachmentTextBytes || !okText {
				fallbackNotes = append(fallbackNotes, msgAttachTextInvalid(attachmentLabel(att, mediaURI)))
				continue
			}
			totalRawBytes += len(rawBytes)
			blocks = append(blocks, acpkit.ContentBlock{
				Type: "resource",
				Resource: &acpkit.EmbeddedResource{
					URI:      mediaURI,
					MimeType: actualMime,
					Text:     decodedText,
				},
			})
		default:
			fallbackNotes = append(fallbackNotes, msgAttachNotWhitelisted(attachmentLabel(att, mediaURI), actualMime))
		}
	}

	if opts.LinksFileMentions && len(allowedRoots) > 0 && strings.TrimSpace(opts.UserText) != "" {
		mentionLinks := ExtractFileMentionResourceLinks(opts.UserText, opts.CanonicalCWD, opts.ExtraRoots, seenLinkPaths)
		blocks = append(blocks, mentionLinks...)
	}

	var out []acpkit.ContentBlock
	var leadParts []string
	if opts.PrefixText != "" {
		leadParts = append(leadParts, opts.PrefixText)
	}
	if len(fallbackNotes) > 0 {
		leadParts = append(leadParts, strings.Join(fallbackNotes, "\n"))
	}
	if len(leadParts) > 0 {
		leadText := strings.Join(leadParts, "\n\n")
		if opts.PreprocessPrompt != nil {
			leadText = opts.PreprocessPrompt(leadText, false)
		}
		if leadText != "" {
			out = append(out, acpkit.ContentBlock{Type: "text", Text: leadText})
		}
	}
	out = append(out, blocks...)

	userProcessed := opts.UserText
	if opts.PreprocessPrompt != nil {
		userProcessed = opts.PreprocessPrompt(userProcessed, opts.IsUserMessage)
	}
	if userProcessed != "" || len(out) == 0 {
		out = append(out, acpkit.ContentBlock{Type: "text", Text: userProcessed})
	}
	return out, nil
}

// ExtractFileMentionResourceLinks 扫描正文中的 @<path> 引用，经 EvalSymlinks 严格校验落在允许根目录内且 <= 1 MiB 后生成去重 resource_link。
func ExtractFileMentionResourceLinks(
	userText string,
	canonicalCWD string,
	extraRoots []string,
	seen map[string]struct{},
) []acpkit.ContentBlock {
	allowedRoots := buildAllowedMentionRoots(canonicalCWD, extraRoots)
	if len(allowedRoots) == 0 || strings.TrimSpace(userText) == "" {
		return nil
	}
	if seen == nil {
		seen = make(map[string]struct{}, 8)
	}
	baseCWD := allowedRoots[0]
	var out []acpkit.ContentBlock

	tokens := scanAtMentionTokens(userText)
	for _, rawTok := range tokens {
		if len(out) >= maxFileMentionLinks {
			break
		}
		candidates := []string{rawTok}
		if trimmed := trimTrailingMentionPunct(rawTok); trimmed != "" && trimmed != rawTok {
			candidates = append(candidates, trimmed)
		}
		for _, cand := range candidates {
			if cand == "" || strings.ContainsAny(cand, "\x00\r\n") {
				continue
			}
			full := cand
			if !filepath.IsAbs(full) {
				full = filepath.Join(baseCWD, filepath.FromSlash(cand))
			}
			if link, ok := buildSafeResourceLinkFromPath(full, allowedRoots, seen); ok {
				out = append(out, link)
				break
			}
		}
	}
	return out
}

func scanAtMentionTokens(text string) []string {
	var out []string
	n := len(text)
	for i := 0; i < n; i++ {
		if text[i] != '@' {
			continue
		}
		if i > 0 && !isMentionLeadBoundary(text[i-1]) {
			continue
		}
		start := i + 1
		end := start
		for end < n && !isMentionWhitespace(text[end]) {
			end++
		}
		if end > start {
			out = append(out, text[start:end])
		}
		i = end
	}
	return out
}

func isMentionLeadBoundary(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '(' || b == '[' || b == '{' || b == '"' || b == '\'' || b == ',' || b == ';'
}

func isMentionWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

func trimTrailingMentionPunct(raw string) string {
	return strings.TrimRight(raw, ".,;:!?)]}\"'*")
}

func buildAllowedMentionRoots(canonicalCWD string, extraRoots []string) []string {
	var roots []string
	addRoot := func(r string) {
		trimmed := strings.TrimSpace(r)
		if trimmed == "" {
			return
		}
		if resolved, err := filepath.EvalSymlinks(trimmed); err == nil {
			trimmed = resolved
		}
		cleaned := filepath.Clean(trimmed)
		for _, existing := range roots {
			if existing == cleaned {
				return
			}
		}
		roots = append(roots, cleaned)
	}
	addRoot(canonicalCWD)
	for _, r := range extraRoots {
		addRoot(r)
	}
	return roots
}

func buildSafeResourceLinkFromPath(rawPath string, allowedRoots []string, seen map[string]struct{}) (acpkit.ContentBlock, bool) {
	cleaned := NormalizeFileURIPath(strings.TrimSpace(rawPath))
	if cleaned == "" || !filepath.IsAbs(cleaned) || len(allowedRoots) == 0 {
		return acpkit.ContentBlock{}, false
	}
	realPath, err := filepath.EvalSymlinks(cleaned)
	if err != nil {
		return acpkit.ContentBlock{}, false
	}
	realPath = filepath.Clean(realPath)
	if !isPathWithinAnyRoot(realPath, allowedRoots) {
		return acpkit.ContentBlock{}, false
	}
	info, err := os.Stat(realPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > MaxAttachmentTextBytes {
		return acpkit.ContentBlock{}, false
	}
	if _, dup := seen[realPath]; dup {
		return acpkit.ContentBlock{}, false
	}
	seen[realPath] = struct{}{}
	return acpkit.ContentBlock{
		Type:     "resource_link",
		URI:      pathToFileURI(realPath),
		Name:     filepath.Base(realPath),
		MimeType: guessFileMIME(realPath),
	}, true
}

func isPathWithinAnyRoot(target string, roots []string) bool {
	for _, root := range roots {
		rel, err := filepath.Rel(root, target)
		if err != nil {
			continue
		}
		if rel == "." || (!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "..") {
			return true
		}
	}
	return false
}

func pathToFileURI(absPath string) string {
	slashed := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	u := url.URL{Scheme: "file", Path: slashed}
	return u.String()
}

func guessFileMIME(p string) string {
	ext := strings.ToLower(filepath.Ext(p))
	switch ext {
	case ".go", ".ts", ".tsx", ".js", ".jsx", ".py", ".rs", ".md", ".txt", ".yaml", ".yml", ".toml", ".sh", ".sql", ".css", ".html":
		return "text/plain"
	case ".json":
		return "application/json"
	}
	if m := mime.TypeByExtension(ext); m != "" {
		if idx := strings.IndexByte(m, ';'); idx >= 0 {
			m = m[:idx]
		}
		return strings.TrimSpace(m)
	}
	return "application/octet-stream"
}

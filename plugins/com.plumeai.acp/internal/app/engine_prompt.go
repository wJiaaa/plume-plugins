// engine_prompt.go 实现系统提示词三路递送决策、HTTP MCP 透传与指纹计算、
// 上下文/压缩后指令重注拆弹以及 media.rw 多模态图片读取（16 MiB 上限与安全降级）。
package app

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	MaxAttachmentImageBytes = 10 * 1024 * 1024
	MaxAttachmentTextBytes  = 1 * 1024 * 1024
	MaxTotalAttachmentBytes = 20 * 1024 * 1024
	mediaReadChunkBytes     = 180 * 1024
)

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
}

// ResolvePromptCapabilities 从 initialize 响应解析 promptCapabilities（未宣告时默认兼容 image=true）。
func ResolvePromptCapabilities(initResult *acp.InitializeResult) PromptAttachmentCapabilities {
	caps := PromptAttachmentCapabilities{Image: true}
	if initResult == nil {
		return caps
	}
	pc, ok := initResult.AgentCapabilities["promptCapabilities"].(map[string]any)
	if !ok || len(pc) == 0 {
		return caps
	}
	if v, exists := pc["image"].(bool); exists {
		caps.Image = v
	}
	if v, exists := pc["audio"].(bool); exists {
		caps.Audio = v
	}
	if v, exists := pc["embeddedContext"].(bool); exists {
		caps.EmbeddedContext = v
	}
	return caps
}

// SystemPromptDelivery 描述系统提示词追加内容采用哪条协议通道递送。
type SystemPromptDelivery struct {
	SessionMeta   map[string]any
	V2Param       *acp.SystemPromptParam
	FallbackText  string
	NeedsReinject bool
}

// ResolveSystemPromptDelivery 按优先级选择：1) _meta.antigravity.systemPrompt.append，2) ACP v2 systemPrompt，3) 回退前缀。
func ResolveSystemPromptDelivery(initResult *acp.InitializeResult, protocolVersion int, appendText string) SystemPromptDelivery {
	trimmed := strings.TrimSpace(appendText)
	if trimmed == "" {
		return SystemPromptDelivery{}
	}
	if meta := antigravity.BuildSessionMeta(initResult, trimmed); meta != nil {
		return SystemPromptDelivery{SessionMeta: meta}
	}
	if protocolVersion >= 2 && antigravity.SupportsACPv2SystemPrompt(initResult) {
		return SystemPromptDelivery{
			V2Param: &acp.SystemPromptParam{
				Mode:    "append",
				Content: []acp.ContentBlock{{Type: "text", Text: trimmed}},
			},
		}
	}
	return SystemPromptDelivery{FallbackText: trimmed, NeedsReinject: true}
}

// ToACPHTTPMCPServers 将宿主下发的 MCP 配置转换为 ACP 标准数组格式。
func ToACPHTTPMCPServers(servers []pluginapi.EngineMCPServer) []acp.HTTPMCPServer {
	if len(servers) == 0 {
		return []acp.HTTPMCPServer{}
	}
	out := make([]acp.HTTPMCPServer, 0, len(servers))
	for _, s := range servers {
		name := strings.TrimSpace(s.Name)
		u := strings.TrimSpace(s.URL)
		if name == "" || u == "" {
			continue
		}
		headers := make([]acp.HTTPMCPHeader, 0, len(s.Headers))
		if len(s.Headers) > 0 {
			keys := make([]string, 0, len(s.Headers))
			for k := range s.Headers {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				headers = append(headers, acp.HTTPMCPHeader{Name: k, Value: s.Headers[k]})
			}
		}
		out = append(out, acp.HTTPMCPServer{
			Type:    "http",
			Name:    name,
			URL:     u,
			Headers: headers,
		})
	}
	return out
}

// CollectMCPServerKeys 返回排序去重后的 MCP 服务器标识列表（仅 name\x00url，不含任何请求头/令牌）。
func CollectMCPServerKeys(servers []pluginapi.EngineMCPServer) []string {
	if len(servers) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(servers))
	entries := make([]string, 0, len(servers))
	for _, s := range servers {
		name := strings.TrimSpace(s.Name)
		u := strings.TrimSpace(s.URL)
		if name == "" || u == "" {
			continue
		}
		key := name + "\x00" + u
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		entries = append(entries, key)
	}
	if len(entries) == 0 {
		return nil
	}
	sort.Strings(entries)
	return entries
}

// ComputeMCPServersFingerprint 仅对排序后的 name + url 取 SHA-256 摘要，绝不持久化任何请求头或令牌明文。
func ComputeMCPServersFingerprint(servers []pluginapi.EngineMCPServer) string {
	entries := CollectMCPServerKeys(servers)
	if len(entries) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join(entries, "\n")))
	return hex.EncodeToString(sum[:8])
}

// BuildContextPrefixText 组装需要前置到首条文本块之前的指令/简报（对 /cmd 拆弹；用户显式 /cmd 时不加前缀以免破坏斜杠语义）。
func BuildContextPrefixText(
	userText string,
	briefing string,
	fallbackSysPrompt string,
	isFirstTurn bool,
	pendingReinject bool,
	knownCommands []acp.SlashCommand,
) (prefix string, deliveredBriefing bool, consumedReinject bool) {
	if strings.HasPrefix(strings.TrimSpace(userText), "/") {
		return "", false, false
	}
	var parts []string
	if fallbackSysPrompt != "" && (isFirstTurn || pendingReinject) {
		defused := antigravity.DefuseSlashMentions(fallbackSysPrompt, knownCommands)
		parts = append(parts, "<plume_system_instructions>\n"+defused+"\n</plume_system_instructions>")
		if pendingReinject {
			consumedReinject = true
		}
	}
	if b := strings.TrimSpace(briefing); b != "" && isFirstTurn {
		defused := antigravity.DefuseSlashMentions(b, knownCommands)
		parts = append(parts, "<plume_context_briefing>\n"+defused+"\n</plume_context_briefing>")
		deliveredBriefing = true
	}
	if len(parts) == 0 {
		return "", false, false
	}
	return strings.Join(parts, "\n\n"), deliveredBriefing, consumedReinject
}

// BuildPromptBlocks 构建发送给 ACP session/prompt 的完整内容块（文本 + 多模态图片）。
func BuildPromptBlocks(
	ctx context.Context,
	host *pluginsdk.Host,
	userText string,
	prefixText string,
	attachments []pluginapi.MediaRef,
	supportsVision bool,
	isUserMessage bool,
) ([]acp.ContentBlock, error) {
	return BuildPromptBlocksWithCaps(ctx, host, userText, prefixText, attachments, PromptAttachmentCapabilities{
		Image: supportsVision,
	}, isUserMessage)
}

// BuildPromptBlocksWithCaps 按远端 promptCapabilities 构建文本、图片、音频及内嵌文本资源块。
func BuildPromptBlocksWithCaps(
	ctx context.Context,
	host *pluginsdk.Host,
	userText string,
	prefixText string,
	attachments []pluginapi.MediaRef,
	caps PromptAttachmentCapabilities,
	isUserMessage bool,
) ([]acp.ContentBlock, error) {
	var blocks []acp.ContentBlock
	var fallbackNotes []string
	totalRawBytes := 0

	for _, att := range attachments {
		uri := strings.TrimSpace(att.MediaURI)
		if uri == "" {
			uri = strings.TrimSpace(att.URI)
		}
		if uri == "" {
			continue
		}
		mime := normalizeAttachmentMIME(att.MimeType)
		if host == nil {
			fallbackNotes = append(fallbackNotes, fmt.Sprintf("[附件 %s：媒体能力未就绪，已降级忽略]", attachmentLabel(att, uri)))
			continue
		}
		if mime != "" && !isAnySupportedAttachmentMIME(mime, caps) {
			if supportedRasterImageMimes[mime] && !caps.Image {
				fallbackNotes = append(fallbackNotes, fmt.Sprintf("[附件 %s：当前模型不支持图像输入，已降级忽略]", attachmentLabel(att, uri)))
			} else {
				fallbackNotes = append(fallbackNotes, fmt.Sprintf("[附件 %s：不支持的媒体类型 %s，已忽略]", attachmentLabel(att, uri), mime))
			}
			continue
		}
		rawBytes, readMime, tooLarge, err := readMediaChunked(ctx, host, uri)
		if tooLarge {
			fallbackNotes = append(fallbackNotes, fmt.Sprintf("[附件 %s：体积超过 10 MiB 上限，已跳过发送]", attachmentLabel(att, uri)))
			continue
		}
		if err != nil {
			fallbackNotes = append(fallbackNotes, fmt.Sprintf("[附件 %s：读取失败，已安全降级忽略]", attachmentLabel(att, uri)))
			continue
		}
		actualMime := normalizeAttachmentMIME(readMime)
		if actualMime == "" {
			actualMime = mime
		}
		if sniffed := sniffRasterImageMIME(rawBytes); sniffed != "" {
			actualMime = sniffed
		} else if supportedRasterImageMimes[actualMime] && len(rawBytes) >= 4 && isGIFHeader(rawBytes) {
			actualMime = "image/gif"
		}
		if len(rawBytes) == 0 {
			fallbackNotes = append(fallbackNotes, fmt.Sprintf("[附件 %s：内容为空，已跳过]", attachmentLabel(att, uri)))
			continue
		}
		if totalRawBytes+len(rawBytes) > MaxTotalAttachmentBytes {
			fallbackNotes = append(fallbackNotes, fmt.Sprintf("[附件 %s：总附件体积超出 20 MiB 帧预算，已跳过发送]", attachmentLabel(att, uri)))
			continue
		}
		switch {
		case supportedRasterImageMimes[actualMime] && caps.Image:
			totalRawBytes += len(rawBytes)
			blocks = append(blocks, acp.ContentBlock{
				Type:     "image",
				MimeType: actualMime,
				Data:     base64.StdEncoding.EncodeToString(rawBytes),
			})
		case supportedAudioMimes[actualMime] && caps.Audio:
			totalRawBytes += len(rawBytes)
			blocks = append(blocks, acp.ContentBlock{
				Type:     "audio",
				MimeType: actualMime,
				Data:     base64.StdEncoding.EncodeToString(rawBytes),
			})
		case isSupportedTextMIME(actualMime) && caps.EmbeddedContext:
			decodedText, okText := decodeAttachmentText(rawBytes)
			if len(rawBytes) > MaxAttachmentTextBytes || !okText {
				fallbackNotes = append(fallbackNotes, fmt.Sprintf("[附件 %s：文本超出 1 MiB 或含二进制字节，已跳过内嵌]", attachmentLabel(att, uri)))
				continue
			}
			totalRawBytes += len(rawBytes)
			blocks = append(blocks, acp.ContentBlock{
				Type: "resource",
				Resource: &acp.EmbeddedResource{
					URI:      uri,
					MimeType: actualMime,
					Text:     decodedText,
				},
			})
		default:
			fallbackNotes = append(fallbackNotes, fmt.Sprintf("[附件 %s：媒体类型 %s 不在支持白名单内，已忽略]", attachmentLabel(att, uri), actualMime))
		}
	}

	var out []acp.ContentBlock
	var leadParts []string
	if prefixText != "" {
		leadParts = append(leadParts, prefixText)
	}
	if len(fallbackNotes) > 0 {
		leadParts = append(leadParts, strings.Join(fallbackNotes, "\n"))
	}
	if len(leadParts) > 0 {
		leadProcessed, _ := antigravity.PreprocessPrompt(strings.Join(leadParts, "\n\n"), false, antigravity.PromptBudgetBytes)
		if leadProcessed != "" {
			out = append(out, acp.ContentBlock{Type: "text", Text: leadProcessed})
		}
	}
	out = append(out, blocks...)

	userProcessed, _ := antigravity.PreprocessPrompt(userText, isUserMessage, antigravity.PromptBudgetBytes)
	if userProcessed != "" || len(out) == 0 {
		out = append(out, acp.ContentBlock{Type: "text", Text: userProcessed})
	}
	return out, nil
}

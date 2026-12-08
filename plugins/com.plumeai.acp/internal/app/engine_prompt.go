// engine_prompt.go 委托 acpkit / enginekit 实现系统提示词三路递送、HTTP MCP 透传与指纹计算、
// 上下文/压缩后指令拼装拆弹以及 media.rw 多模态媒体块构建（16 MiB 上限与安全降级）。
package app

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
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
func ResolvePromptCapabilities(initResult *acpkit.InitializeResult) PromptAttachmentCapabilities {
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

// SystemPromptDelivery 复用标准 acpkit.SystemPromptDelivery。
type SystemPromptDelivery = acpkit.SystemPromptDelivery

// ResolveSystemPromptDelivery 委托 acpkit.ResolveSystemPromptDelivery 决策系统提示词递送通道。
func ResolveSystemPromptDelivery(initResult *acpkit.InitializeResult, protocolVersion int, appendText string) SystemPromptDelivery {
	return acpkit.ResolveSystemPromptDelivery(antigravity.DefaultDialect, initResult, protocolVersion, appendText)
}

// ToACPHTTPMCPServers 委托 acpkit.ToHTTPMCPServers 转换宿主 MCP 配置。
func ToACPHTTPMCPServers(servers []pluginapi.EngineMCPServer) []acpkit.HTTPMCPServer {
	return acpkit.ToHTTPMCPServers(servers)
}

// CollectMCPServerKeys 委托 acpkit.CollectMCPServerKeys 提取零凭据 MCP 标识列表。
func CollectMCPServerKeys(servers []pluginapi.EngineMCPServer) []string {
	return acpkit.CollectMCPServerKeys(servers)
}

// ComputeMCPServersFingerprint 委托 acpkit.ComputeMCPFingerprint 计算零凭据 MCP 指纹。
func ComputeMCPServersFingerprint(servers []pluginapi.EngineMCPServer) string {
	return acpkit.ComputeMCPFingerprint(servers)
}

// BuildContextPrefixText 委托 enginekit.AssembleTurnPrompt 组装指令/简报前缀（并对 /cmd 拆弹）。
func BuildContextPrefixText(
	userText string,
	briefing string,
	fallbackSysPrompt string,
	isFirstTurn bool,
	pendingReinject bool,
	knownCommands []acpkit.SlashCommand,
) (prefix string, deliveredBriefing bool, consumedReinject bool) {
	assembled := enginekit.AssembleTurnPrompt(enginekit.PromptAssemblyInput{
		UserText:                      userText,
		Briefing:                      briefing,
		SystemPromptAppend:            fallbackSysPrompt,
		IsNewSession:                  isFirstTurn,
		BriefingAlreadyDelivered:      !isFirstTurn,
		PendingSystemReinject:         pendingReinject,
		SystemPromptSupportedNatively: false,
		DefuseSlash: func(s string) string {
			return antigravity.DefuseSlashMentions(s, knownCommands)
		},
	})
	return assembled.PrefixText, assembled.DeliveredBriefing, assembled.ConsumedReinject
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
) ([]acpkit.ContentBlock, error) {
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
) ([]acpkit.ContentBlock, error) {
	var blocks []acpkit.ContentBlock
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
			blocks = append(blocks, acpkit.ContentBlock{
				Type:     "image",
				MimeType: actualMime,
				Data:     base64.StdEncoding.EncodeToString(rawBytes),
			})
		case supportedAudioMimes[actualMime] && caps.Audio:
			totalRawBytes += len(rawBytes)
			blocks = append(blocks, acpkit.ContentBlock{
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
			blocks = append(blocks, acpkit.ContentBlock{
				Type: "resource",
				Resource: &acpkit.EmbeddedResource{
					URI:      uri,
					MimeType: actualMime,
					Text:     decodedText,
				},
			})
		default:
			fallbackNotes = append(fallbackNotes, fmt.Sprintf("[附件 %s：媒体类型 %s 不在支持白名单内，已忽略]", attachmentLabel(att, uri), actualMime))
		}
	}

	var out []acpkit.ContentBlock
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
			out = append(out, acpkit.ContentBlock{Type: "text", Text: leadProcessed})
		}
	}
	out = append(out, blocks...)

	userProcessed, _ := antigravity.PreprocessPrompt(userText, isUserMessage, antigravity.PromptBudgetBytes)
	if userProcessed != "" || len(out) == 0 {
		out = append(out, acpkit.ContentBlock{Type: "text", Text: userProcessed})
	}
	return out, nil
}

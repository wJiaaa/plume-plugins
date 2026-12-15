// media.go 实现通过宿主受控 media.rw 分块读取图片附件，并转换为 Pi prompt 所需的 Base64 ImageContent 切片。
package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	mediaReadChunkBytes     = 180 * 1024
	maxAttachmentImageBytes = 16 * 1024 * 1024
)

var supportedImageMIMEs = map[string]bool{
	"image/png":  true,
	"image/jpeg": true,
	"image/jpg":  true,
	"image/gif":  true,
	"image/webp": true,
}

var imageExtToMIME = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
}

// MediaReader 抽象通过宿主 media.rw 只读读取会话附件字节的能力。
type MediaReader interface {
	ReadMedia(ctx context.Context, uri string) (data []byte, mimeType string, tooLarge bool, err error)
}

func readMediaChunkedViaHost(ctx context.Context, h *pluginsdk.Host, uri string) ([]byte, string, bool, error) {
	if h == nil || strings.TrimSpace(uri) == "" {
		return nil, "", false, nil
	}
	var (
		offset   int
		buf      []byte
		mimeType string
	)
	for {
		payload, err := json.Marshal(map[string]any{
			"mediaRef": uri,
			"uri":      uri,
			"offset":   offset,
			"maxBytes": mediaReadChunkBytes,
		})
		if err != nil {
			return nil, "", false, err
		}
		res, err := h.Capability(ctx, pluginapi.CapMediaRW, "read", "", "", payload)
		if err != nil {
			return nil, "", false, err
		}
		var chunk struct {
			MIME       string `json:"mime"`
			MimeType   string `json:"mimeType"`
			DataBase64 string `json:"dataBase64"`
			Size       int    `json:"size"`
			NextOffset int    `json:"nextOffset"`
			EOF        bool   `json:"eof"`
		}
		if err := json.Unmarshal(res.Data, &chunk); err != nil {
			return nil, "", false, err
		}
		if chunk.Size > maxAttachmentImageBytes {
			return nil, "", true, nil
		}
		if mimeType == "" {
			mimeType = strings.TrimSpace(chunk.MimeType)
			if mimeType == "" {
				mimeType = strings.TrimSpace(chunk.MIME)
			}
		}
		if chunk.DataBase64 != "" {
			decoded, derr := base64.StdEncoding.DecodeString(chunk.DataBase64)
			if derr != nil {
				return nil, "", false, derr
			}
			if len(buf)+len(decoded) > maxAttachmentImageBytes {
				return nil, "", true, nil
			}
			buf = append(buf, decoded...)
		}
		if chunk.EOF || chunk.NextOffset <= offset {
			break
		}
		offset = chunk.NextOffset
	}
	return buf, mimeType, false, nil
}

// BuildPromptInputWithMedia 读取回合图片附件转为 PiImageContent，并将无法读取或非图片附件降级为文本引用说明。
func BuildPromptInputWithMedia(ctx context.Context, text string, attachments []pluginapi.MediaRef, reader MediaReader) (string, []protocol.PiImageContent) {
	baseText := enginekit.SanitizeUTF8(text)
	if len(attachments) == 0 {
		return baseText, nil
	}

	var images []protocol.PiImageContent
	var fallbackNotes []string
	for _, att := range attachments {
		targetURI := strings.TrimSpace(att.MediaURI)
		if targetURI == "" {
			targetURI = strings.TrimSpace(att.URI)
		}
		if targetURI == "" {
			continue
		}
		normMime := normalizeMIME(att.MimeType)
		if normMime == "" {
			normMime = inferImageMIME(att.URI)
		}
		if reader != nil && strings.TrimSpace(att.MediaURI) != "" && (normMime == "" || supportedImageMIMEs[normMime]) {
			raw, readMime, tooLarge, err := reader.ReadMedia(ctx, strings.TrimSpace(att.MediaURI))
			if err == nil && !tooLarge && len(raw) > 0 {
				actualMime := normalizeMIME(readMime)
				if actualMime == "" {
					actualMime = normMime
				}
				if actualMime == "image/jpg" {
					actualMime = "image/jpeg"
				}
				if supportedImageMIMEs[actualMime] {
					images = append(images, protocol.PiImageContent{
						Type:     "image",
						Data:     base64.StdEncoding.EncodeToString(raw),
						MimeType: actualMime,
					})
					continue
				}
			}
		}
		fallbackNotes = append(fallbackNotes, formatAttachmentFallbackNote(att))
	}

	if len(fallbackNotes) == 0 {
		return baseText, images
	}
	notes := strings.Join(fallbackNotes, "\n")
	if baseText == "" {
		return notes, images
	}
	return baseText + "\n\n" + notes, images
}

func normalizeMIME(raw string) string {
	if idx := strings.IndexByte(raw, ';'); idx >= 0 {
		raw = raw[:idx]
	}
	return strings.ToLower(strings.TrimSpace(raw))
}

func inferImageMIME(rawURI string) string {
	clean := strings.TrimSpace(rawURI)
	if idx := strings.IndexAny(clean, "?#"); idx >= 0 {
		clean = clean[:idx]
	}
	clean = strings.ReplaceAll(clean, `\`, "/")
	ext := strings.ToLower(path.Ext(clean))
	return imageExtToMIME[ext]
}

func formatAttachmentFallbackNote(att pluginapi.MediaRef) string {
	uri := enginekit.SanitizeUTF8(strings.TrimSpace(att.URI))
	if uri == "" {
		uri = enginekit.SanitizeUTF8(strings.TrimSpace(att.MediaURI))
	}
	mime := enginekit.SanitizeUTF8(strings.TrimSpace(att.MimeType))
	alt := enginekit.SanitizeUTF8(strings.TrimSpace(att.Alt))
	var b strings.Builder
	fmt.Fprintf(&b, "[Attachment: %s", uri)
	if mime != "" {
		fmt.Fprintf(&b, " (%s)", mime)
	}
	if alt != "" {
		fmt.Fprintf(&b, " - %s", alt)
	}
	b.WriteByte(']')
	return b.String()
}

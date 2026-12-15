// engine_media.go 实现 media.rw 分块只读读取、工具输出光栅图安全校验与落盘（严格禁止 SVG）以及 UTF-8/UTF-16 文本解码。
package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func readMediaChunked(ctx context.Context, host *pluginsdk.Host, uri string) ([]byte, string, bool, error) {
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
		res, err := host.Capability(ctx, pluginapi.CapMediaRW, "read", "", "", payload)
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
		if chunk.Size > MaxAttachmentImageBytes {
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
			if len(buf)+len(decoded) > MaxAttachmentImageBytes {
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

// processToolOutputImage 校验工具输出中的图片块：
// 严守零协议扩张，仅放行 PNG/JPEG/WEBP/BMP 光栅图（按字节魔数核验，严禁 SVG），在 ToolOutput 输出安全文本占位提示。
func processToolOutputImage(declaredMIME, dataBase64 string) string {
	normDeclared := normalizeAttachmentMIME(declaredMIME)
	if strings.Contains(normDeclared, "svg") {
		return "[image blocked: SVG is not permitted]"
	}
	rawB64 := strings.TrimSpace(dataBase64)
	if rawB64 == "" {
		return ""
	}
	if base64.StdEncoding.DecodedLen(len(rawB64)) > MaxAttachmentImageBytes {
		return "[image omitted: exceeds 10 MiB limit]"
	}
	raw, err := base64.StdEncoding.DecodeString(rawB64)
	if err != nil || len(raw) == 0 {
		return "[image omitted: invalid base64 image payload]"
	}
	if len(raw) > MaxAttachmentImageBytes {
		return "[image omitted: exceeds 10 MiB limit]"
	}
	sniffed := sniffRasterImageMIME(raw)
	if sniffed == "" || !supportedRasterImageMimes[sniffed] {
		return "[image blocked: unsupported or non-raster image format]"
	}
	return fmt.Sprintf("[image output: %s, %d bytes]", sniffed, len(raw))
}

func normalizeAttachmentMIME(raw string) string {
	if idx := strings.IndexByte(raw, ';'); idx >= 0 {
		raw = raw[:idx]
	}
	return strings.ToLower(strings.TrimSpace(raw))
}

func isSupportedTextMIME(mime string) bool {
	return strings.HasPrefix(mime, "text/") || supportedTextMimes[mime]
}

func isAnySupportedAttachmentMIME(mime string, caps PromptAttachmentCapabilities) bool {
	if supportedRasterImageMimes[mime] && caps.Image {
		return true
	}
	if supportedAudioMimes[mime] && caps.Audio {
		return true
	}
	return isSupportedTextMIME(mime) && caps.EmbeddedContext
}

func attachmentLabel(att pluginapi.MediaRef, fallback string) string {
	if alt := strings.TrimSpace(att.Alt); alt != "" {
		return alt
	}
	return fallback
}

func sniffRasterImageMIME(data []byte) string {
	switch {
	case len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		return "image/png"
	case len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff:
		return "image/jpeg"
	case len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		return "image/webp"
	case len(data) >= 2 && data[0] == 'B' && data[1] == 'M':
		return "image/bmp"
	default:
		return ""
	}
}

func isGIFHeader(data []byte) bool {
	return len(data) >= 6 && (bytes.Equal(data[:6], []byte("GIF87a")) || bytes.Equal(data[:6], []byte("GIF89a")))
}

func decodeAttachmentText(raw []byte) (string, bool) {
	if len(raw) >= 2 && ((raw[0] == 0xff && raw[1] == 0xfe) || (raw[0] == 0xfe && raw[1] == 0xff)) {
		if len(raw)%2 != 0 {
			return "", false
		}
		le := raw[0] == 0xff
		body := raw[2:]
		u16 := make([]uint16, len(body)/2)
		for i := range u16 {
			if le {
				u16[i] = binary.LittleEndian.Uint16(body[i*2:])
			} else {
				u16[i] = binary.BigEndian.Uint16(body[i*2:])
			}
		}
		s := string(utf16.Decode(u16))
		if strings.ContainsRune(s, '\x00') {
			return "", false
		}
		return s, true
	}
	if bytes.HasPrefix(raw, []byte{0xef, 0xbb, 0xbf}) {
		raw = raw[3:]
	}
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return "", false
	}
	return string(raw), true
}

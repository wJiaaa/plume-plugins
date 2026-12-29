// media.go 提供纯 Go 1.22 标准库的图片魔数校验（PNG/JPEG/GIF/WebP）、WebP RIFF/VP8/VP8L/VP8X 尺寸头解析，
// 以及安全 media:// 引用归一化与文件名解析辅助（零第三方依赖、零直接磁盘 IO）。
package image

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"path"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	defaultMediaNamespace = "_imagegen"
	mediaRefPrefix        = "media://"
	maxWebPCanvasPixels   = uint64(1<<32) - 1
)

// ValidateImageBytes 强制校验图片魔数（PNG/JPEG/GIF/WebP）与合法非零宽高。
// PNG/JPEG/GIF 使用 Go 标准库解码头，WebP 使用纯标准库 RIFF/VP8/VP8L/VP8X 头解析；
// 非法字节、截断或伪造魔数头一律报错拒绝，严禁静默当成合法图片放行。
func ValidateImageBytes(raw []byte) (mediaType, ext string, width, height int, err error) {
	if len(raw) == 0 {
		return "", "", 0, 0, errors.New("empty image data")
	}
	var wantFormat string
	switch {
	case len(raw) >= 8 && bytes.Equal(raw[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		mediaType, ext, wantFormat = "image/png", ".png", "png"
	case len(raw) >= 3 && raw[0] == 0xFF && raw[1] == 0xD8 && raw[2] == 0xFF:
		mediaType, ext, wantFormat = "image/jpeg", ".jpg", "jpeg"
	case len(raw) >= 6 && (bytes.Equal(raw[:6], []byte("GIF87a")) || bytes.Equal(raw[:6], []byte("GIF89a"))):
		mediaType, ext, wantFormat = "image/gif", ".gif", "gif"
	case len(raw) >= 12 && bytes.Equal(raw[:4], []byte("RIFF")) && bytes.Equal(raw[8:12], []byte("WEBP")):
		w, h, webpErr := parseWebPDimensions(raw)
		if webpErr != nil {
			return "", "", 0, 0, fmt.Errorf("corrupted or invalid webp image: %w", webpErr)
		}
		return "image/webp", ".webp", w, h, nil
	default:
		return "", "", 0, 0, fmt.Errorf("unsupported or non-image file format (%s)", http.DetectContentType(raw))
	}

	cfg, format, decErr := image.DecodeConfig(bytes.NewReader(raw))
	if decErr != nil {
		return "", "", 0, 0, fmt.Errorf("corrupted or invalid %s image: %w", wantFormat, decErr)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return "", "", 0, 0, errors.New("image has non-positive dimensions")
	}
	if format != wantFormat {
		return "", "", 0, 0, fmt.Errorf("image format mismatch: magic=%s decoded=%s", wantFormat, format)
	}
	return mediaType, ext, cfg.Width, cfg.Height, nil
}

// DecodeImageDimensions 从经过魔数与头结构验证的图片字节中解析像素宽高与 MIME 类型。
func DecodeImageDimensions(raw []byte) (width, height int, mediaType string, ok bool) {
	mt, _, w, h, err := ValidateImageBytes(raw)
	if err != nil || w <= 0 || h <= 0 {
		return 0, 0, "", false
	}
	return w, h, mt, true
}

// parseWebPDimensions 按 RFC 9649 规范以纯标准库解析 RIFF/WEBP 首个 VP8/VP8L/VP8X 块中的画布宽高。
func parseWebPDimensions(raw []byte) (int, int, error) {
	if len(raw) < 20 {
		return 0, 0, errors.New("webp header too short")
	}
	if !bytes.Equal(raw[:4], []byte("RIFF")) || !bytes.Equal(raw[8:12], []byte("WEBP")) {
		return 0, 0, errors.New("missing RIFF/WEBP signature")
	}
	riffSize := binary.LittleEndian.Uint32(raw[4:8])
	if riffSize < 12 {
		return 0, 0, errors.New("invalid RIFF payload length")
	}
	riffEnd := uint64(8) + uint64(riffSize)
	if riffEnd > uint64(len(raw)) {
		return 0, 0, errors.New("truncated RIFF container")
	}

	fourCC := string(raw[12:16])
	chunkSize := binary.LittleEndian.Uint32(raw[16:20])
	dataStart := uint64(20)
	if dataStart+uint64(chunkSize) > riffEnd {
		return 0, 0, fmt.Errorf("truncated %s chunk", fourCC)
	}
	payload := raw[20 : 20+chunkSize]

	switch fourCC {
	case "VP8 ":
		return parseVP8Dimensions(payload)
	case "VP8L":
		return parseVP8LDimensions(payload)
	case "VP8X":
		return parseVP8XDimensions(payload)
	default:
		return 0, 0, fmt.Errorf("unsupported webp chunk %q", fourCC)
	}
}

func parseVP8Dimensions(p []byte) (int, int, error) {
	if len(p) < 10 {
		return 0, 0, errors.New("VP8 frame header too short")
	}
	// VP8 bit 0 必须为 0（keyframe），非关键帧不含画布宽高。
	if p[0]&0x01 != 0 {
		return 0, 0, errors.New("VP8 frame is not a keyframe")
	}
	if p[3] != 0x9d || p[4] != 0x01 || p[5] != 0x2a {
		return 0, 0, errors.New("invalid VP8 start code")
	}
	w := int(binary.LittleEndian.Uint16(p[6:8]) & 0x3FFF)
	h := int(binary.LittleEndian.Uint16(p[8:10]) & 0x3FFF)
	if w <= 0 || h <= 0 {
		return 0, 0, errors.New("VP8 has non-positive dimensions")
	}
	return w, h, nil
}

func parseVP8LDimensions(p []byte) (int, int, error) {
	if len(p) < 5 {
		return 0, 0, errors.New("VP8L header too short")
	}
	if p[0] != 0x2f {
		return 0, 0, errors.New("invalid VP8L signature byte")
	}
	bits := binary.LittleEndian.Uint32(p[1:5])
	if version := (bits >> 29) & 0x07; version != 0 {
		return 0, 0, fmt.Errorf("unsupported VP8L version %d", version)
	}
	w := int(bits&0x3FFF) + 1
	h := int((bits>>14)&0x3FFF) + 1
	if w <= 0 || h <= 0 {
		return 0, 0, errors.New("VP8L has non-positive dimensions")
	}
	return w, h, nil
}

func parseVP8XDimensions(p []byte) (int, int, error) {
	if len(p) < 10 {
		return 0, 0, errors.New("VP8X chunk too short")
	}
	// RFC 9649 规定 VP8X 标志位 bit 0 与 bits 6..7 及紧随的 3 字节保留字段必须清零。
	if p[0]&0xC1 != 0 || p[1] != 0 || p[2] != 0 || p[3] != 0 {
		return 0, 0, errors.New("invalid VP8X reserved bits")
	}
	w := int(uint32(p[4])|uint32(p[5])<<8|uint32(p[6])<<16) + 1
	h := int(uint32(p[7])|uint32(p[8])<<8|uint32(p[9])<<16) + 1
	if w <= 0 || h <= 0 || uint64(w)*uint64(h) > maxWebPCanvasPixels {
		return 0, 0, errors.New("VP8X dimensions out of bounds")
	}
	return w, h, nil
}

// NormalizeMediaRef 将媒体引用或纯相对文件名归一化为通过 pluginapi.IsSafeMediaRef 校验的标准 media:// URI。
// 拒绝路径穿越、反斜杠、控制字符或越权格式。
func NormalizeMediaRef(rawRef, defaultSessionID string) (string, bool) {
	s := strings.TrimSpace(rawRef)
	if s == "" {
		return "", false
	}
	ns := sanitizeMediaNamespace(defaultSessionID)
	if strings.HasPrefix(s, mediaRefPrefix) {
		rest := strings.TrimPrefix(s, mediaRefPrefix)
		if !pluginapi.IsSafeRelativePath(rest) {
			return "", false
		}
		if strings.Contains(rest, "/") {
			if !pluginapi.IsSafeMediaRef(s) {
				return "", false
			}
			return s, true
		}
		candidate := mediaRefPrefix + ns + "/" + rest
		if !pluginapi.IsSafeMediaRef(candidate) {
			return "", false
		}
		return candidate, true
	}

	if strings.ContainsAny(s, `/\:`) || !pluginapi.IsSafeRelativePath(s) {
		return "", false
	}
	candidate := mediaRefPrefix + ns + "/" + s
	if !pluginapi.IsSafeMediaRef(candidate) {
		return "", false
	}
	return candidate, true
}

func mediaRefsSameObject(a, b string) bool {
	na := strings.TrimSpace(a)
	nb := strings.TrimSpace(b)
	if na == "" || nb == "" {
		return false
	}
	if na == nb {
		return true
	}
	fa := MediaFilename(na)
	fb := MediaFilename(nb)
	return fa != "" && fa == fb
}

// MediaFilename 从 media:// 引用或路径中提取用于展示与回退命名的安全文件名。
func MediaFilename(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.TrimPrefix(s, mediaRefPrefix)
	s = strings.ReplaceAll(s, `\`, "/")
	base := path.Base(s)
	if base == "" || base == "." || base == "/" {
		return ""
	}
	return base
}

func sanitizeMediaNamespace(sessionID string) string {
	sid := strings.TrimSpace(sessionID)
	if sid == "" || strings.ContainsAny(sid, `/\:`) || !pluginapi.IsSafeRelativePath(sid) {
		return defaultMediaNamespace
	}
	return sid
}

func mimeFromMediaRef(ref string) string {
	switch strings.ToLower(path.Ext(MediaFilename(ref))) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	default:
		return ""
	}
}

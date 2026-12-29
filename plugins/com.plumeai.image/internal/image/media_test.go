// media_test.go 验证纯 Go 1.22 标准库的图片魔数校验与尺寸解析（PNG/JPEG/GIF/WebP VP8/VP8L/VP8X）、
// 伪造/截断图片拦截以及安全 media:// 引用归一化边界。
package image

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"
)

func makeTestPNGBytes(t *testing.T, w, h int, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: b, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func makeTestJPEGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func makeTestGIFBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	pal := color.Palette{color.Black, color.White}
	frame := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, &gif.GIF{Image: []*image.Paletted{frame}, Delay: []int{10}}); err != nil {
		t.Fatalf("encode gif: %v", err)
	}
	return buf.Bytes()
}

func makeWebPContainer(fourCC string, payload []byte) []byte {
	riffSize := uint32(4 + 8 + len(payload))
	buf := make([]byte, 12+8+len(payload))
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], riffSize)
	copy(buf[8:12], "WEBP")
	copy(buf[12:16], fourCC)
	binary.LittleEndian.PutUint32(buf[16:20], uint32(len(payload)))
	copy(buf[20:], payload)
	return buf
}

func makeTestWebPVP8Bytes(w, h uint16) []byte {
	payload := make([]byte, 10)
	// bit 0 = 0 表示关键帧
	payload[0] = 0x10
	payload[3] = 0x9d
	payload[4] = 0x01
	payload[5] = 0x2a
	binary.LittleEndian.PutUint16(payload[6:8], w&0x3FFF)
	binary.LittleEndian.PutUint16(payload[8:10], h&0x3FFF)
	return makeWebPContainer("VP8 ", payload)
}

func makeTestWebPVP8LBytes(w, h uint32) []byte {
	payload := make([]byte, 5)
	payload[0] = 0x2f
	bits := ((w - 1) & 0x3FFF) | (((h - 1) & 0x3FFF) << 14)
	binary.LittleEndian.PutUint32(payload[1:5], bits)
	return makeWebPContainer("VP8L", payload)
}

func makeTestWebPVP8XBytes(w, h uint32) []byte {
	payload := make([]byte, 10)
	payload[0] = 0x10 // alpha flag, reserved bits = 0
	wm1 := w - 1
	hm1 := h - 1
	payload[4] = byte(wm1)
	payload[5] = byte(wm1 >> 8)
	payload[6] = byte(wm1 >> 16)
	payload[7] = byte(hm1)
	payload[8] = byte(hm1 >> 8)
	payload[9] = byte(hm1 >> 16)
	return makeWebPContainer("VP8X", payload)
}

func TestValidateImageBytesSupportedFormatsAndDimensions(t *testing.T) {
	cases := []struct {
		name     string
		raw      []byte
		wantMIME string
		wantExt  string
		wantW    int
		wantH    int
	}{
		{"png", makeTestPNGBytes(t, 32, 18, 40, 120, 220), "image/png", ".png", 32, 18},
		{"jpeg", makeTestJPEGBytes(t, 48, 24), "image/jpeg", ".jpg", 48, 24},
		{"gif", makeTestGIFBytes(t, 12, 16), "image/gif", ".gif", 12, 16},
		{"webp-vp8", makeTestWebPVP8Bytes(640, 480), "image/webp", ".webp", 640, 480},
		{"webp-vp8l", makeTestWebPVP8LBytes(1280, 720), "image/webp", ".webp", 1280, 720},
		{"webp-vp8x", makeTestWebPVP8XBytes(3840, 2160), "image/webp", ".webp", 3840, 2160},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mt, ext, w, h, err := ValidateImageBytes(tc.raw)
			if err != nil {
				t.Fatalf("ValidateImageBytes(%s) failed: %v", tc.name, err)
			}
			if mt != tc.wantMIME || ext != tc.wantExt || w != tc.wantW || h != tc.wantH {
				t.Fatalf("got (%s, %s, %dx%d), want (%s, %s, %dx%d)", mt, ext, w, h, tc.wantMIME, tc.wantExt, tc.wantW, tc.wantH)
			}
		})
	}
}

func TestValidateImageBytesRejectsSpoofedTruncatedAndNonImage(t *testing.T) {
	vp8NonKeyframe := makeTestWebPVP8Bytes(100, 100)
	vp8NonKeyframe[20] |= 0x01

	vp8lBadVersion := makeTestWebPVP8LBytes(100, 100)
	vp8lBadVersion[24] |= 0x20

	vp8xBadReserved := makeTestWebPVP8XBytes(100, 100)
	vp8xBadReserved[21] = 0x01

	truncatedWebP := makeTestWebPVP8XBytes(100, 100)
	truncatedWebP = truncatedWebP[:len(truncatedWebP)-2]

	cases := []struct {
		name string
		raw  []byte
	}{
		{"empty", nil},
		{"plaintext-secret", []byte("OPENAI_API_KEY=sk-secret-value\n")},
		{"spoof-png-magic", append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, []byte("PRIVATE KEY DATA")...)},
		{"spoof-webp-magic", []byte("RIFF\x20\x00\x00\x00WEBPPRIVATE KEY DATA")},
		{"webp-unknown-chunk", makeWebPContainer("JUNK", []byte("1234567890"))},
		{"webp-vp8-non-keyframe", vp8NonKeyframe},
		{"webp-vp8l-bad-version", vp8lBadVersion},
		{"webp-vp8x-bad-reserved", vp8xBadReserved},
		{"webp-truncated", truncatedWebP},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if mt, _, w, h, err := ValidateImageBytes(tc.raw); err == nil {
				t.Fatalf("expected invalid payload %q rejected, got mime=%s %dx%d", tc.name, mt, w, h)
			}
		})
	}
}

func TestNormalizeMediaRefSafety(t *testing.T) {
	valid := []struct {
		in   string
		sid  string
		want string
	}{
		{"media://sess-1/a.png", "sess-1", "media://sess-1/a.png"},
		{"media://a.png", "sess-1", "media://sess-1/a.png"},
		{"a.png", "sess-1", "media://sess-1/a.png"},
		{"a.png", "", "media://_imagegen/a.png"},
	}
	for _, tc := range valid {
		got, ok := NormalizeMediaRef(tc.in, tc.sid)
		if !ok || got != tc.want {
			t.Fatalf("NormalizeMediaRef(%q, %q) = (%q, %v), want (%q, true)", tc.in, tc.sid, got, ok, tc.want)
		}
	}

	invalid := []string{
		"",
		"media://../escape.png",
		"media://sess-1/../../etc/passwd",
		`media://sess-1\a.png`,
		"/etc/passwd",
		"../secret.png",
		"file:///etc/passwd",
		"media://sess-1/bad\nname.png",
	}
	for _, bad := range invalid {
		if got, ok := NormalizeMediaRef(bad, "sess-1"); ok {
			t.Fatalf("expected unsafe ref %q rejected, got %q", bad, got)
		}
	}
}

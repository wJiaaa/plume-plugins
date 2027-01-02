// preview.go 把一套布景画成首页的样子，浅色在上、深色在下，让做布景的人和 AI 看得到结果。
package scene

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strconv"
	"strings"

	"github.com/wJiaaa/plume/pkg/uischema"
)

// 一扇普通大小窗口里首页的尺寸，单位为格。
const (
	homeW, homeH       = 664, 235
	homeCard           = 56
	cardX0, cardX1     = 93, 571
	foxX               = 528 // 小狐狸头顶正中
	foxTop             = 24  // 小狐狸头顶离台面多高
	previewZoom        = 2
	previewGap         = 8
	previewW, previewH = homeW * previewZoom, (2*(homeH+homeCard) + previewGap) * previewZoom
)

// foxHead 是示意用的狐狸头，只用来看帽子戴得正不正。
var foxHead = [...]string{
	"..ff..................ff..",
	".ffff................ffff.",
	".fffff..............fffff.",
	".ffffffffffffffffffffffff.",
	"ffffffffffffffffffffffffff",
	"ffffffffffffffffffffffffff",
	"ffffffffffffffffffffffffff",
	"fffffkkffffffffffffkkfffff",
	"fffffkkffffffffffffkkfffff",
	"ffffffffffffffffffffffffff",
	"wwwffffffffkkkkffffffffwww",
	"wwwwwfffffffkkfffffffwwwww",
	".wwwwwwwwwwwwwwwwwwwwwwww.",
	"...wwwwwwwwwwwwwwwwwwww...",
}

// Preview 返回一张 PNG。画面是静止的一瞬间，柔光和积雪不画。
func Preview(spec *uischema.HomeBackdropSpec) ([]byte, error) {
	c := newCanvas(spec, homeW, homeH)
	c.ledge0, c.ledge1 = cardX0+8, cardX1-8
	logo, title := box{305, 134, 359, 184}, box{225, 192, 440, 218}
	c.keep = []box{logo, title}
	c.arrange(spec)
	for _, l := range spec.Layers {
		if l.Place == "" && l.Motion != uischema.BackdropBurst {
			c.scatter(l, l.Count, box{cardX0 - 78, 0, cardX1 + 78, homeH})
		}
	}
	inks := map[byte]uischema.BackdropInk{}
	for _, ink := range spec.Inks {
		inks[ink.Key[0]] = ink
	}

	// 像素画只有几十种颜色，用调色板图存：一个点一个字节，压缩比全彩快得多。
	out := image.NewPaletted(image.Rect(0, 0, previewW, previewH), color.Palette{color.NRGBA{}})
	index := map[color.NRGBA]uint8{}
	indexOf := func(ink color.NRGBA) uint8 {
		i, ok := index[ink]
		if !ok && len(out.Palette) < 256 {
			i = uint8(len(out.Palette))
			out.Palette = append(out.Palette, ink)
			index[ink] = i
		} else if !ok {
			i = uint8(out.Palette.Index(ink))
		}
		return i
	}
	for i, dark := range []bool{false, true} {
		page, card, quiet := color.NRGBA{255, 255, 255, 255}, color.NRGBA{236, 236, 238, 255}, color.NRGBA{222, 222, 226, 255}
		if dark {
			page, card, quiet = color.NRGBA{22, 22, 22, 255}, color.NRGBA{44, 44, 44, 255}, color.NRGBA{64, 64, 66, 255}
		}
		top := i * (homeH + homeCard + previewGap)
		fill := func(b box, ink color.NRGBA) {
			z, solid := previewZoom, ink.A == 255
			var i uint8
			if solid {
				i = indexOf(ink)
			}
			r := image.Rect(b.x0*z, (top+b.y0)*z, b.x1*z, (top+b.y1)*z).Intersect(out.Rect)
			for y := r.Min.Y; y < r.Max.Y; y++ {
				row := out.Pix[out.PixOffset(r.Min.X, y):out.PixOffset(r.Max.X, y)]
				for x := range row {
					if !solid {
						i = indexOf(over(out.Palette[row[x]], ink))
					}
					row[x] = i
				}
			}
		}
		fill(box{0, 0, homeW, homeH + homeCard}, page)
		fill(box{cardX0, homeH, cardX1, homeH + 48}, card)
		fill(logo, quiet)
		fill(title, quiet)
		stamp := func(rows []string, x, y int, colors func(byte) color.NRGBA) {
			for dy, row := range rows {
				for dx := 0; dx < len(row); dx++ {
					if row[dx] != '.' {
						fill(box{x + dx, y + dy, x + dx + 1, y + dy + 1}, colors(row[dx]))
					}
				}
			}
		}
		at := func(k byte) color.NRGBA {
			if dark {
				return hexColor(inks[k].Dark)
			}
			return hexColor(inks[k].Light)
		}
		for y := range homeH {
			for x := range homeW {
				if k := c.cells[y*homeW+x]; k != 0 {
					fill(box{x, y, x + 1, y + 1}, at(k))
				}
			}
		}
		for _, s := range c.strings {
			for y := s.y0; y < s.y1; y++ {
				if c.cells[y*homeW+s.x] == 0 {
					fill(box{s.x, y, s.x + 1, y + 1}, at(s.ink))
				}
			}
		}
		stamp(foxHead[:], foxX-13, homeH-foxTop, func(k byte) color.NRGBA {
			return map[byte]color.NRGBA{'f': {242, 140, 60, 255}, 'w': {255, 246, 236, 255}, 'k': {50, 36, 30, 255}}[k]
		})
		if hat := c.sprites[spec.MascotHat]; hat != nil {
			stamp(hat, foxX-len(hat[0])/2, homeH-foxTop+4-len(hat), at)
		}
	}
	var buf bytes.Buffer
	err := png.Encode(&buf, out)
	return buf.Bytes(), err
}

// hexColor 读 #RGB、#RRGGBB 或 #RRGGBBAA；写法在校验时已经查过。
// over 把半透明的 ink 叠在 under 上，结果不透明。
func over(under color.Color, ink color.NRGBA) color.NRGBA {
	ur, ug, ub, _ := under.RGBA()
	r, g, b, a := ink.RGBA()
	mix := func(u, i uint32) uint8 { return uint8((u*(0xffff-a)/0xffff + i) >> 8) }
	return color.NRGBA{mix(ur, r), mix(ug, g), mix(ub, b), 255}
}

func hexColor(s string) color.NRGBA {
	s = strings.TrimPrefix(s, "#")
	if len(s) == 3 {
		s = string([]byte{s[0], s[0], s[1], s[1], s[2], s[2]})
	}
	if len(s) == 6 {
		s += "FF"
	}
	n, _ := strconv.ParseUint(s, 16, 32)
	return color.NRGBA{uint8(n >> 24), uint8(n >> 16), uint8(n >> 8), uint8(n)}
}

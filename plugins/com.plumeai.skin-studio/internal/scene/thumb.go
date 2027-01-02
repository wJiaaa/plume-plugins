// thumb.go 把一套布景缩成一张小卡片上的画面：顶边的花环、垂下的挂饰、台面上的东西，中间撒几个飘着的。
package scene

import (
	"math"
	"strconv"
	"strings"

	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	// ThumbW 与 ThumbH 是卡片画面的格数，一格画成一个点。
	ThumbW = 184
	ThumbH = 96
)

// ThumbInk 是卡片画面里的一种颜色和它的全部色块，色块按 "x,y,宽,高" 用空格连成一串。
type ThumbInk struct {
	Light  string `json:"light"`
	Dark   string `json:"dark"`
	Blocks string `json:"blocks"`
}

// Thumb 画出卡片画面。
func Thumb(spec *uischema.HomeBackdropSpec) []ThumbInk {
	if spec == nil {
		return nil
	}
	c := newCanvas(spec, ThumbW, ThumbH)
	c.hangDiv, c.topSlack = 3, 9
	c.arrange(spec)
	for _, l := range spec.Layers {
		if l.Place == "" && l.Motion != uischema.BackdropBurst {
			c.scatter(l, l.Count/2, box{0, 16, ThumbW, ThumbH - 6})
		}
	}
	return c.inks(spec.Inks)
}

// scatter 在 in 里撒 n 个飘着的小图。不用随机数，每次画出来都一样。
func (c *canvas) scatter(l uischema.BackdropLayer, n int, in box) {
	for i := range n {
		rows := c.sprites[l.Sprites[i%len(l.Sprites)]]
		w, h := len(rows[0]), len(rows)
		spanX, spanY := in.x1-in.x0-w, in.y1-in.y0-h
		if spanX < 1 || spanY < 1 {
			return
		}
		x := in.x0 + spread(i, 0.7548776662, l.MaxSpeed*17+11, spanX)
		y := in.y0 + spread(i, 0.5698402910, l.MaxSpeed*29, spanY)
		if c.free(box{x, y, x + w, y + h}) {
			c.draw(rows, x, y)
		}
	}
}

// spread 把第 i 个点均匀地撒到 [0, span) 里；横竖各用一个互不成比例的步长，撒出来不会排成行。
func spread(i int, step float64, offset, span int) int {
	return (int(math.Mod(float64(i)*step, 1)*float64(span)) + offset) % span
}

func (c *canvas) inks(palette []uischema.BackdropInk) []ThumbInk {
	blocks := map[byte]*strings.Builder{}
	for y := range c.h {
		for x := 0; x < c.w; x++ {
			k := c.cells[(y)*c.w+x]
			if k == 0 {
				continue
			}
			w := 1
			for x+w < c.w && c.cells[(y)*c.w+x+w] == k {
				w++
			}
			h := 1
			for y+h < c.h && c.same(x, y+h, w, k) {
				h++
			}
			for i := range w * h {
				c.cells[(y+i/w)*c.w+x+i%w] = 0
			}
			b := blocks[k]
			if b == nil {
				b = &strings.Builder{}
				blocks[k] = b
			} else {
				b.WriteByte(' ')
			}
			for i, n := range [...]int{x, y, w, h} {
				if i > 0 {
					b.WriteByte(',')
				}
				b.WriteString(strconv.Itoa(n))
			}
		}
	}
	var out []ThumbInk
	for _, ink := range palette {
		if b := blocks[ink.Key[0]]; b != nil {
			out = append(out, ThumbInk{Light: ink.Light, Dark: ink.Dark, Blocks: b.String()})
		}
	}
	return out
}

// same 判断一行里从 x 起的 w 格是不是都是颜色 k。
func (c *canvas) same(x, y, w int, k byte) bool {
	for i := range w {
		if c.cells[(y)*c.w+x+i] != k {
			return false
		}
	}
	return true
}

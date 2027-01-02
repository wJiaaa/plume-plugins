// layout.go 按 Plume 的规则把一套布景摆到格子上：台面先于顶边，先到先得，放不下或会撞上的就略去。
package scene

import (
	"strings"

	"github.com/wJiaaa/plume/pkg/uischema"
)

type box struct{ x0, y0, x1, y1 int }

func (b box) hits(o box) bool { return b.x0 < o.x1 && o.x0 < b.x1 && b.y0 < o.y1 && o.y0 < b.y1 }

// canvas 是一张按格子上色的画面，每格存颜色字符，0 是空。
type canvas struct {
	w, h           int
	cells          []byte
	sprites        map[string][]string
	ledge0, ledge1 int
	// keep 是标志和标题占着的地方，静止的小图要让开。
	keep  []box
	taken []box
	// hangDiv 把挂绳按比例收短；topSlack 是挂饰下沿可以搭到别的东西上几格。卡片比首页矮得多才用得上。
	hangDiv, topSlack int
	strings           []cord
}

// cord 是一根挂绳：在 x 这一列，从 y0 垂到 y1。
type cord struct {
	x, y0, y1 int
	ink       byte
}

// 台面上相邻的两件东西左右可以略微重叠，和 Plume 一致。
const ledgeSlack = 9

func newCanvas(spec *uischema.HomeBackdropSpec, w, h int) *canvas {
	c := &canvas{w: w, h: h, cells: make([]byte, w*h), ledge1: w, hangDiv: 1, sprites: map[string][]string{}}
	for _, sp := range spec.Sprites {
		c.sprites[sp.ID] = sp.Rows
	}
	return c
}

// arrange 画出全部静止的小图。
func (c *canvas) arrange(spec *uischema.HomeBackdropSpec) {
	for _, l := range spec.Layers {
		if l.Repeat {
			rows := c.sprites[l.Sprites[0]]
			n := len(rows[0])
			// 正中一段居中，两头自然露出半段。
			for x := (c.w-n)/2 - c.w/n*n - n; x < c.w; x += n {
				c.draw(rows, x, 0)
			}
		}
	}
	for _, place := range []uischema.BackdropPlace{uischema.BackdropLedge, uischema.BackdropTop} {
		for _, l := range spec.Layers {
			if l.Place == place && !l.Repeat {
				for i, a := range l.Anchors {
					c.stand(c.sprites[l.Sprites[i%len(l.Sprites)]], place, a)
				}
			}
		}
	}
}

func (c *canvas) stand(rows []string, place uischema.BackdropPlace, a uischema.BackdropAnchor) {
	w, h, left, right := len(rows[0]), len(rows), 0, c.w
	if place == uischema.BackdropLedge {
		left, right = c.ledge0, c.ledge1
	}
	x := left + a.X - w/2
	switch a.From {
	case uischema.BackdropCenter:
		x = (left+right)/2 + a.X - w/2
	case uischema.BackdropRight:
		x = right - a.X + w/2 - w
	}
	y := c.h - h - a.Y
	if place == uischema.BackdropTop {
		y = a.Y / c.hangDiv
	}
	b := box{x, y, x + w, y + h}
	if x < left || x+w > right || y < 0 || y+h > c.h {
		return
	}
	for _, k := range c.keep {
		if b.hits(k) {
			return
		}
	}
	probe := b
	if place == uischema.BackdropLedge {
		probe.x0 += ledgeSlack
	} else {
		probe.y1 -= c.topSlack
	}
	for _, t := range c.taken {
		if place == uischema.BackdropLedge {
			t.x0 += ledgeSlack
		}
		if probe.hits(t) {
			return
		}
	}
	c.taken = append(c.taken, b)
	if place == uischema.BackdropTop {
		if i := strings.IndexFunc(rows[0], func(r rune) bool { return r != '.' }); i >= 0 {
			c.strings = append(c.strings, cord{x + w/2, 0, y, rows[0][i]})
		}
	}
	c.draw(rows, x, y)
}

func (c *canvas) free(b box) bool {
	for _, t := range c.taken {
		if b.hits(t) {
			return false
		}
	}
	return true
}

func (c *canvas) draw(rows []string, x, y int) {
	for dy, row := range rows {
		for dx := 0; dx < len(row); dx++ {
			if px, py := x+dx, y+dy; row[dx] != '.' && px >= 0 && px < c.w && py >= 0 && py < c.h {
				c.cells[py*c.w+px] = row[dx]
			}
		}
	}
}

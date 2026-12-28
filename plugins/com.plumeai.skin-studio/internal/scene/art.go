// art.go 把像素小图拼成三个节日的场景：顶边挂一圈装饰，输入框上沿搭一小片布景，中间飘着应景的东西，狐狸戴一顶小帽。
// 标题四周留白，用色和像素小狐狸同一套，偏暖、偏淡。
package scene

import (
	"strconv"
	"time"

	"github.com/wJiaaa/plume/pkg/uischema"
)

func backdropFor(s season, now time.Time) *uischema.HomeBackdropSpec {
	switch s {
	case seasonWinter:
		return winterBackdrop()
	case seasonNewYear:
		return newYearBackdrop(comingYear(now))
	case seasonSpring:
		return springBackdrop()
	default:
		return nil
	}
}

// comingYear 返回新年挂饰上的年份：12 月写明年，1 月写今年。
func comingYear(now time.Time) int {
	if now.Month() == time.December {
		return now.Year() + 1
	}
	return now.Year()
}

func left(x, y int) uischema.BackdropAnchor {
	return uischema.BackdropAnchor{From: uischema.BackdropLeft, X: x, Y: y}
}

func center(x, y int) uischema.BackdropAnchor {
	return uischema.BackdropAnchor{From: uischema.BackdropCenter, X: x, Y: y}
}

func right(x, y int) uischema.BackdropAnchor {
	return uischema.BackdropAnchor{From: uischema.BackdropRight, X: x, Y: y}
}

// trim 沿顶边铺满一圈装饰。
func trim(sprite string) uischema.BackdropLayer {
	return uischema.BackdropLayer{Motion: uischema.BackdropStill, Place: uischema.BackdropTop, Sprites: []string{sprite}, Repeat: true}
}

// hang 从顶边垂下一组轻轻摇的挂饰，stand 在输入框上沿摆一组布景；两者都是一张小图配一个位置，要紧的放前面。
func hang(sway int, sprites []string, anchors ...uischema.BackdropAnchor) uischema.BackdropLayer {
	return uischema.BackdropLayer{Motion: uischema.BackdropStill, Place: uischema.BackdropTop, Sprites: sprites, Sway: sway, Anchors: anchors}
}

func stand(sprites []string, anchors ...uischema.BackdropAnchor) uischema.BackdropLayer {
	return uischema.BackdropLayer{Motion: uischema.BackdropStill, Place: uischema.BackdropLedge, Sprites: sprites, Anchors: anchors}
}

// winterBackdrop 是挂着彩灯的松枝和雪中小屋：三层远近不同的雪，越近越大、越快，地上铺着薄雪。
func winterBackdrop() *uischema.HomeBackdropSpec {
	return &uischema.HomeBackdropSpec{
		Inks: []uischema.BackdropInk{
			{Key: "s", Light: "#DCE6F5", Dark: "#F1F5FC"},
			{Key: "t", Light: "#A9BCDC", Dark: "#B4C3DE"},
			{Key: "W", Light: "#FFFFFF", Dark: "#FFFFFF"},
			{Key: "h", Light: "#7DB58D", Dark: "#5C9E78"},
			{Key: "G", Light: "#559472", Dark: "#3D7C60"},
			{Key: "g", Light: "#3B7459", Dark: "#2A5A49"},
			{Key: "w", Light: "#F7E0BD", Dark: "#EBCB9F"},
			{Key: "v", Light: "#E6C294", Dark: "#CBA374"},
			{Key: "b", Light: "#A2673F", Dark: "#87552F"},
			{Key: "d", Light: "#734630", Dark: "#5B3725"},
			{Key: "e", Light: "#4A3430", Dark: "#6A5650"},
			{Key: "y", Light: "#FFCB62", Dark: "#FFD983"},
			{Key: "c", Light: "#FFF3D2", Dark: "#FFF6DC"},
			{Key: "r", Light: "#E2584D", Dark: "#E25B50"},
			{Key: "q", Light: "#BA423D", Dark: "#A83A37"},
			{Key: "o", Light: "#F79B3E", Dark: "#FFAE58"},
			{Key: "u", Light: "#74A9EA", Dark: "#8EC0FF"},
			{Key: "1", Light: "#E2584D", Dark: "#F0695C", Twinkle: true},
			{Key: "2", Light: "#F79B3E", Dark: "#FFAE58", Twinkle: true},
			{Key: "3", Light: "#74A9EA", Dark: "#8EC0FF", Twinkle: true},
			{Key: "4", Light: "#FFC34E", Dark: "#FFD983", Twinkle: true},
			{Key: "f", Light: "#A9BCDC", Dark: "#EAF0FB"},
			{Key: "F", Light: "#C3D0E6", Dark: "#A7B4CCC0"},
		},
		Sprites: []uischema.BackdropSprite{
			{ID: "garland", Rows: garlandArt},
			{ID: "star", Rows: starArt, Glow: "2"},
			{ID: "red-ball", Rows: redBallArt},
			{ID: "blue-ball", Rows: blueBallArt},
			{ID: "cottage", Rows: cottageArt, Glow: "2"},
			{ID: "lamp", Rows: lampArt, Glow: "4"},
			{ID: "pine", Rows: pineArt},
			{ID: "small-pine", Rows: smallPineArt},
			{ID: "snowman", Rows: snowmanArt},
			{ID: "xmas-tree", Rows: xmasTreeArt, Glow: "2"},
			{ID: "red-gift", Rows: redGiftArt},
			{ID: "green-gift", Rows: greenGiftArt},
			{ID: "santa-hat", Rows: santaHatArt},
			{ID: "crystal", Rows: []string{
				"..f..",
				"f.f.f",
				".fff.",
				"fffff",
				".fff.",
				"f.f.f",
				"..f..",
			}},
			{ID: "flake", Rows: []string{".f.", "fff", ".f."}},
			{ID: "puff", Rows: []string{"ff", "ff"}},
			{ID: "dot", Rows: []string{"F"}},
			{ID: "dash", Rows: []string{"F", "F"}},
		},
		Layers: []uischema.BackdropLayer{
			trim("garland"),
			hang(2, []string{"star", "red-ball", "red-ball", "star", "blue-ball", "blue-ball", "red-ball", "star"},
				left(52, 48), right(52, 48), left(100, 32), right(100, 36), left(150, 60), right(150, 62), center(-95, 42), center(95, 34)),
			stand([]string{"cottage", "xmas-tree", "red-gift", "green-gift", "lamp", "pine", "small-pine", "snowman"},
				left(18, 0), right(99, 0), right(13, 0), right(3, 0), left(43, 0), left(60, 0), left(78, 0), left(98, 0)),
			{Motion: uischema.BackdropFall, Sprites: []string{"dot", "dash"}, Count: 26, MinSpeed: 8, MaxSpeed: 12, Sway: 4},
			{Motion: uischema.BackdropFall, Sprites: []string{"flake", "puff"}, Count: 24, MinSpeed: 12, MaxSpeed: 17, Sway: 6, SettleInk: "s"},
			{Motion: uischema.BackdropFall, Sprites: []string{"crystal"}, Count: 11, MinSpeed: 16, MaxSpeed: 21, Sway: 8},
		},
		MascotHat: "santa-hat",
	}
}

// newYearBackdrop 是跨年夜的城市：彩旗下挂着金色年份，亮灯的楼群后面接连升起烟花，纸屑慢慢飘落。
func newYearBackdrop(year int) *uischema.HomeBackdropSpec {
	spec := &uischema.HomeBackdropSpec{
		Inks: []uischema.BackdropInk{
			{Key: "a", Light: "#C9CBE8", Dark: "#343A5E"},
			{Key: "A", Light: "#B4B7DD", Dark: "#40476F"},
			{Key: "k", Light: "#9FA3D0", Dark: "#4E5685"},
			{Key: "s", Light: "#B9BDD6", Dark: "#8C92B8"},
			{Key: "g", Light: "#EDA42C", Dark: "#F6C257"},
			{Key: "G", Light: "#C47A1C", Dark: "#D7963A"},
			{Key: "l", Light: "#FFE3A0", Dark: "#FFE9B0"},
			{Key: "c", Light: "#FFF8E6", Dark: "#FFF8E6"},
			{Key: "y", Light: "#FFD27A", Dark: "#FFD27A"},
			{Key: "r", Light: "#EE7A63", Dark: "#F08A74"},
			{Key: "R", Light: "#D55F4B", Dark: "#D26A57"},
			{Key: "o", Light: "#F79B3E", Dark: "#FFAE58"},
			{Key: "O", Light: "#DD7F27", Dark: "#DF8C38"},
			{Key: "v", Light: "#9A8BE0", Dark: "#A99CEB"},
			{Key: "V", Light: "#7E6FCB", Dark: "#8578D0"},
			{Key: "t", Light: "#7FC4B8", Dark: "#7CC9BC"},
			{Key: "4", Light: "#FFC860", Dark: "#FFD27A", Twinkle: true},
			{Key: "5", Light: "#FFF0C4", Dark: "#FFF1C9", Twinkle: true},
		},
		Sprites: []uischema.BackdropSprite{
			{ID: "bunting", Rows: buntingArt},
			{ID: "clock-tower", Rows: clockTowerArt},
			{ID: "skyline", Rows: skylineArt},
			{ID: "near-towers", Rows: nearTowersArt},
			{ID: "far-towers", Rows: farTowersArt},
			{ID: "balloons", Rows: balloonsArt},
			{ID: "party-hat", Rows: partyHatArt},
			{ID: "amber", Rows: []string{"oo", "oo"}},
			{ID: "gold", Rows: []string{"gg", "gg"}},
			{ID: "rose", Rows: []string{"rr", "rr"}},
			{ID: "violet", Rows: []string{"vv", "vv"}},
			{ID: "gold-strip", Rows: []string{"gg"}},
			{ID: "rose-strip", Rows: []string{"r", "r"}},
			{ID: "violet-twist", Rows: []string{"v.", ".v"}},
			{ID: "teal-strip", Rows: []string{"tt"}},
			{ID: "amber-twist", Rows: []string{".o", "o."}},
		},
		Layers: []uischema.BackdropLayer{
			trim("bunting"),
			{Motion: uischema.BackdropBurst, Sprites: []string{"amber", "gold", "rose", "violet"}, Count: 2, MinGapMs: 1200, MaxGapMs: 2600},
			stand([]string{"clock-tower", "near-towers", "skyline", "far-towers"}, left(25, 0), right(59, 0), left(62, 0), right(100, 0)),
			{
				Motion: uischema.BackdropStill, Place: uischema.BackdropLedge, Sprites: []string{"balloons"}, Sway: 2,
				Anchors: []uischema.BackdropAnchor{left(91, 0)},
			},
			{
				Motion: uischema.BackdropFall, Sprites: []string{"gold-strip", "rose-strip", "violet-twist", "teal-strip", "amber-twist", "rose"},
				Count: 30, MinSpeed: 9, MaxSpeed: 15, Sway: 9,
			},
		},
		MascotHat: "party-hat",
	}
	digits := hang(2, nil)
	for i, d := range strconv.Itoa(year) {
		id := "digit-" + string(d)
		if !hasSprite(spec.Sprites, id) {
			spec.Sprites = append(spec.Sprites, uischema.BackdropSprite{ID: id, Rows: digitArt[d-'0'], Glow: "o"})
		}
		digits.Sprites = append(digits.Sprites, id)
		// 四个数字一高一低，像挂得随意的气球。
		digits.Anchors = append(digits.Anchors, center(25*i-37, 36+5*(i%2)+i))
	}
	spec.Layers = append(spec.Layers, digits)
	return spec
}

func hasSprite(sprites []uischema.BackdropSprite, id string) bool {
	for _, sp := range sprites {
		if sp.ID == id {
			return true
		}
	}
	return false
}

// springBackdrop 是贴着春联的院门：红绸下挂着灯笼和福字，梅花飘瓣，远处升起孔明灯，偶尔一朵烟花。
func springBackdrop() *uischema.HomeBackdropSpec {
	return &uischema.HomeBackdropSpec{
		Inks: []uischema.BackdropInk{
			{Key: "r", Light: "#E0574A", Dark: "#DD5B4B"},
			{Key: "R", Light: "#BC3F38", Dark: "#B2403A"},
			{Key: "l", Light: "#F08A70", Dark: "#EF8B70"},
			{Key: "g", Light: "#F2B445", Dark: "#F3BC55"},
			{Key: "G", Light: "#CF8A2B", Dark: "#C98A35"},
			{Key: "y", Light: "#FFDD8E", Dark: "#FFE09A"},
			{Key: "w", Light: "#FFF4D8", Dark: "#FFF6DE"},
			{Key: "o", Light: "#F79B3E", Dark: "#FFAE58"},
			{Key: "k", Light: "#6F7C95", Dark: "#5C6783"},
			{Key: "K", Light: "#525D76", Dark: "#434C66"},
			{Key: "h", Light: "#98A4BB", Dark: "#7F8BA6"},
			{Key: "c", Light: "#FBE9CF", Dark: "#EBD3B0"},
			{Key: "C", Light: "#E8CDA6", Dark: "#CDAF88"},
			{Key: "b", Light: "#8A5A45", Dark: "#7A4F3D"},
			{Key: "B", Light: "#6A4234", Dark: "#5A392D"},
			{Key: "p", Light: "#F7A8B4", Dark: "#F5A9B8"},
			{Key: "P", Light: "#E97C93", Dark: "#E2809A"},
			{Key: "q", Light: "#FFDCE1", Dark: "#FFE0E6"},
			{Key: "n", Light: "#5E9C74", Dark: "#4D8A66"},
			{Key: "N", Light: "#417A58", Dark: "#36694C"},
		},
		Sprites: []uischema.BackdropSprite{
			{ID: "swag", Rows: swagArt},
			{ID: "lantern", Rows: lanternArt, Glow: "o"},
			{ID: "small-lantern", Rows: smallLanternArt, Glow: "o"},
			{ID: "fu", Rows: fuArt},
			{ID: "gate", Rows: gateArt, Glow: "o"},
			{ID: "plum", Rows: plumArt},
			{ID: "kumquat", Rows: kumquatArt},
			{ID: "ingot", Rows: ingotArt},
			{ID: "envelope", Rows: envelopeArt},
			{ID: "silk-cap", Rows: silkCapArt},
			{ID: "sky-lantern", Rows: skyLanternArt, Glow: "o"},
			{ID: "petal", Rows: []string{"pp", ".P"}},
			{ID: "petal-left", Rows: []string{"p.", "pP"}},
			{ID: "petal-pale", Rows: []string{"pq", "Pp"}},
			{ID: "bud", Rows: []string{"P"}},
			{ID: "gold-fleck", Rows: []string{"gy"}},
			{ID: "gold", Rows: []string{"gg", "gg"}},
			{ID: "rose", Rows: []string{"ll", "ll"}},
		},
		Layers: []uischema.BackdropLayer{
			trim("swag"),
			{Motion: uischema.BackdropBurst, Sprites: []string{"gold", "rose"}, Count: 1, MinGapMs: 5000, MaxGapMs: 9000},
			{Motion: uischema.BackdropRise, Sprites: []string{"sky-lantern"}, Count: 4, MinSpeed: 6, MaxSpeed: 9, Sway: 7},
			hang(3, []string{"lantern", "lantern", "fu", "lantern", "lantern", "small-lantern", "small-lantern", "small-lantern", "small-lantern"},
				left(46, 40), right(46, 62), center(0, 40), left(92, 66), right(92, 38), left(136, 34), right(136, 56), center(-110, 58), center(110, 36)),
			stand([]string{"gate", "kumquat", "ingot", "envelope", "plum"}, left(30, 0), right(91, 0), right(14, 0), right(3, 0), left(84, 0)),
			{Motion: uischema.BackdropFall, Sprites: []string{"petal", "petal-left", "petal-pale", "bud"}, Count: 26, MinSpeed: 8, MaxSpeed: 14, Sway: 10},
			{Motion: uischema.BackdropFall, Sprites: []string{"gold-fleck"}, Count: 8, MinSpeed: 10, MaxSpeed: 16, Sway: 8},
		},
		MascotHat: "silk-cap",
	}
}

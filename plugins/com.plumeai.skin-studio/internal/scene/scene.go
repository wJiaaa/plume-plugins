// Package scene 收着首页布景：节日套装、自带的几套，以及用户自己做的。
// 布景只是一份声明（像素小图加怎么动），逐帧绘制全由 Plume 完成。
package scene

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	// Auto 跟着日子走：到了节日换上那一套，平常什么都不画。
	Auto = "auto"
	// Off 表示首页不要布景。
	Off = "off"

	maxNameRunes = 40
	// MaxFileBytes 是一份布景文件的大小上限。
	MaxFileBytes = 128 * 1024
)

// Scene 是一套布景。
type Scene struct {
	ID       string                    `json:"id"`
	Name     string                    `json:"name"`
	Backdrop uischema.HomeBackdropSpec `json:"backdrop"`
}

//go:embed scenes/*.json
var files embed.FS

// drawn 是只有一份固定画面的自带布景，画在 scenes 目录的同名文件里。
var drawn = [...]string{"autumn", "sea", "camp", "space"}

// BuiltinIDs 按展示顺序列出自带的布景。
var BuiltinIDs = []string{"winter", "newyear", "spring", "autumn", "sea", "camp", "space"}

var festivals = map[season]string{seasonWinter: "winter", seasonNewYear: "newyear", seasonSpring: "spring"}

// Builtin 返回一套自带布景；新年那套会挂上 now 对应的年份。
func Builtin(id string, now time.Time) *uischema.HomeBackdropSpec {
	for s, name := range festivals {
		if name == id {
			return backdropFor(s, now)
		}
	}
	for _, name := range drawn {
		if name == id {
			raw, err := files.ReadFile("scenes/" + name + ".json")
			if err != nil {
				return nil
			}
			spec, err := decode(raw)
			if err != nil {
				return nil
			}
			return spec
		}
	}
	return nil
}

// Today 返回 now 那一天该换上的节日布景的 ID，平常日子为空。
func Today(now time.Time) string { return festivals[seasonOn(now)] }

// Next 返回 now 当天或之后最近一个节日的布景 ID，用来给“跟随节日”画封面。
func Next(now time.Time) string {
	for range 366 {
		if id := Today(now); id != "" {
			return id
		}
		now = now.AddDate(0, 0, 1)
	}
	return ""
}

// Parse 读一份布景文件：{"name": "…", "backdrop": {inks, sprites, layers, mascotHat}}，外面包着代码块围栏也认。
func Parse(raw string) (Scene, error) {
	text := strings.TrimSpace(raw)
	if strings.HasPrefix(text, "```") {
		if i := strings.IndexByte(text, '\n'); i >= 0 {
			text = text[i+1:]
		}
		text = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text), "```"))
	}
	if len(text) > MaxFileBytes {
		return Scene{}, fmt.Errorf("scene file is larger than %d KB", MaxFileBytes/1024)
	}
	var in struct {
		Name     string          `json:"name"`
		Backdrop json.RawMessage `json:"backdrop"`
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(text)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return Scene{}, fmt.Errorf("not a scene file: %w", err)
	}
	return New(in.Name, in.Backdrop)
}

// New 校验名字和画面，拼成一套还没有 ID 的布景。
func New(name string, backdrop json.RawMessage) (Scene, error) {
	name = strings.TrimSpace(name)
	if n := len([]rune(name)); n < 1 || n > maxNameRunes {
		return Scene{}, fmt.Errorf("name must be 1 to %d characters", maxNameRunes)
	}
	if len(backdrop) == 0 {
		return Scene{}, errors.New("backdrop is missing")
	}
	spec, err := decode(backdrop)
	if err != nil {
		return Scene{}, err
	}
	return Scene{Name: name, Backdrop: *spec}, nil
}

// LooksLikeScene 判断一段文本是布景文件还是配色文件：两者走同一个导入框。
func LooksLikeScene(raw string) bool {
	return strings.Contains(raw, `"sprites"`) && strings.Contains(raw, `"backdrop"`)
}

// decode 借一份完整文档走契约的严格解码，写错的字段和越界的数值都会被指出来。
func decode(backdrop json.RawMessage) (*uischema.HomeBackdropSpec, error) {
	raw, err := json.Marshal(map[string]any{
		"schemaVersion": uischema.SchemaVersion, "slot": uischema.SlotHomeBackdrop, "id": "scene", "homeBackdrop": backdrop,
	})
	if err != nil {
		return nil, fmt.Errorf("backdrop: %w", err)
	}
	doc, err := uischema.DecodeDocument(raw)
	if err != nil {
		return nil, err
	}
	return doc.HomeBackdrop, nil
}

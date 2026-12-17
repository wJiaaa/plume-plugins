// store.go 维护换肤工坊的内置预设 + 持久化自定义皮肤库（经 host.Store() KV 读写，零本地直写文件）。
package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.skin-studio/internal/skin"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const customSkinsKVKey = "custom_skins_v1"

// Library 统一管理 12 套内置预设与持久化到宿主 KV 的自定义皮肤作品（并发安全）。
type Library struct {
	mu      sync.Mutex
	loaded  bool
	seq     uint64
	clock   func() time.Time
	customs []skin.StudioSkin
}

// NewLibrary 构造皮肤库实例（可注入测试时钟）。
func NewLibrary(clock func() time.Time) *Library {
	if clock == nil {
		clock = time.Now
	}
	return &Library{clock: clock}
}

// EnsureLoaded 从宿主 KV 惰性加载自定义皮肤列表（幂等）。
func (l *Library) EnsureLoaded(ctx context.Context, h *pluginsdk.Host) {
	if h == nil {
		return
	}
	l.mu.Lock()
	already := l.loaded
	l.mu.Unlock()
	if already {
		return
	}
	raw, found, err := h.Store().Get(ctx, customSkinsKVKey)
	if err != nil {
		return
	}
	var parsed []skin.StudioSkin
	if found && len(raw) > 0 {
		var disk []skin.StudioSkin
		if json.Unmarshal(raw, &disk) == nil {
			for _, item := range disk {
				if item.ID == "" || skin.IsBuiltinID(item.ID) {
					continue
				}
				validated, verr := skin.ValidateSkin(item.ToSkin())
				if verr != nil {
					continue
				}
				parsed = append(parsed, skin.StudioSkin{
					ID:       item.ID,
					Builtin:  false,
					Name:     validated.Name,
					Base:     validated.Base,
					Colors:   validated.Colors,
					Backdrop: validated.Backdrop,
					Tokens:   validated.Tokens,
					Markdown: validated.Markdown.Clone(),
				})
			}
		}
	}
	l.mu.Lock()
	if !l.loaded {
		l.customs = parsed
		l.loaded = true
	}
	l.mu.Unlock()
}

// All 返回 12 套内置预设与全部自定义皮肤的深拷贝合并切片。
func (l *Library) All() []skin.StudioSkin {
	builtins := skin.BuiltinPresets()
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]skin.StudioSkin, 0, len(builtins)+len(l.customs))
	out = append(out, builtins...)
	for _, c := range l.customs {
		out = append(out, c.Clone())
	}
	return out
}

// FindByID 按皮肤 ID 查找内置预设或自定义作品。
func (l *Library) FindByID(id string) (skin.StudioSkin, bool) {
	target := strings.TrimSpace(id)
	if target == "" {
		return skin.StudioSkin{}, false
	}
	for _, b := range skin.BuiltinPresets() {
		if b.ID == target {
			return b, true
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range l.customs {
		if c.ID == target {
			return c.Clone(), true
		}
	}
	return skin.StudioSkin{}, false
}

// Add 校验并将新自定义皮肤持久化至宿主 KV，返回落库后的 StudioSkin 副本。
func (l *Library) Add(ctx context.Context, h *pluginsdk.Host, in skin.Skin) (skin.StudioSkin, error) {
	valid, err := skin.ValidateSkin(in)
	if err != nil {
		return skin.StudioSkin{}, err
	}
	l.mu.Lock()
	l.seq++
	id := fmt.Sprintf("custom-%d-%d", l.clock().UnixMilli(), l.seq)
	created := skin.StudioSkin{
		ID:       id,
		Builtin:  false,
		Name:     valid.Name,
		Base:     valid.Base,
		Colors:   valid.Colors,
		Backdrop: valid.Backdrop,
		Tokens:   valid.Tokens,
		Markdown: valid.Markdown.Clone(),
	}
	next := make([]skin.StudioSkin, len(l.customs)+1)
	copy(next, l.customs)
	next[len(l.customs)] = created
	l.mu.Unlock()

	if h != nil {
		if err := h.Store().Set(ctx, customSkinsKVKey, next); err != nil {
			return skin.StudioSkin{}, err
		}
	}
	l.mu.Lock()
	l.customs = next
	l.loaded = true
	l.mu.Unlock()
	return created.Clone(), nil
}

// Remove 删除指定 ID 的自定义皮肤并持久化至宿主 KV（拒绝删除内置预设）。
func (l *Library) Remove(ctx context.Context, h *pluginsdk.Host, id string) error {
	target := strings.TrimSpace(id)
	if skin.IsBuiltinID(target) {
		return skin.ErrorFromCode(skin.ErrBuiltinSkin)
	}
	l.mu.Lock()
	idx := -1
	for i, c := range l.customs {
		if c.ID == target {
			idx = i
			break
		}
	}
	if idx < 0 {
		l.mu.Unlock()
		return skin.ErrorFromCode(skin.ErrMissingSkin)
	}
	next := make([]skin.StudioSkin, 0, len(l.customs)-1)
	next = append(next, l.customs[:idx]...)
	next = append(next, l.customs[idx+1:]...)
	l.mu.Unlock()

	if h != nil {
		if err := h.Store().Set(ctx, customSkinsKVKey, next); err != nil {
			return err
		}
	}
	l.mu.Lock()
	l.customs = next
	l.mu.Unlock()
	return nil
}

// SetCustomsForTest 仅用于单测预置大量自定义皮肤，验证分页与字节预算上限。
func (l *Library) SetCustomsForTest(items []skin.StudioSkin) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.customs = make([]skin.StudioSkin, len(items))
	for i, it := range items {
		l.customs[i] = it.Clone()
	}
	l.loaded = true
}

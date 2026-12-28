// scenes.go 管首页布景：记住用户选的那一套和自己做的作品，把当天该显示的画面发布到首页背景槽位。
package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.skin-studio/internal/scene"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	// SceneSlotID 是清单声明的 home_backdrop 槽位 ID。
	SceneSlotID = "scene"

	sceneChoiceKVKey  = "scene_choice_v1"
	customScenesKVKey = "custom_scenes_v1"
	maxCustomScenes   = 24
)

var (
	errSceneMissing  = errors.New("scene not found")
	errSceneBuiltin  = errors.New("built-in scenes cannot be deleted")
	errSceneFile     = errors.New("file must be the absolute path of a readable scene JSON file")
	errTooManyScenes = fmt.Errorf("at most %d custom scenes can be kept", maxCustomScenes)
)

// 电脑睡眠时计时器会停走，所以按小时复查日期，而不是一次睡到零点。
const sceneRecheckEvery = time.Hour

// Scenes 保存选择与自制布景，并记着首页现在显示的是哪一套。
type Scenes struct {
	clock func() time.Time

	mu       sync.Mutex
	loaded   bool
	choice   string
	customs  []scene.Scene
	seq      int
	surface  string // 首页背景挂载在哪；还没挂载时为空，也就不发布
	revision uint64
	shown    string
	sent     bool
}

func newScenes(clock func() time.Time) *Scenes {
	if clock == nil {
		clock = time.Now
	}
	return &Scenes{clock: clock, choice: scene.Auto}
}

// ensureLoaded 从插件存储读一次选择和自制布景；读失败下次再试。
func (s *Scenes) ensureLoaded(ctx context.Context, h *pluginsdk.Host) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loaded || h == nil {
		return
	}
	choice, customs := scene.Auto, []scene.Scene(nil)
	raw, found, err := h.Store().Get(ctx, sceneChoiceKVKey)
	if err != nil {
		return
	}
	if found {
		_ = json.Unmarshal(raw, &choice)
	}
	if raw, found, err = h.Store().Get(ctx, customScenesKVKey); err != nil {
		return
	}
	if found {
		var disk []scene.Scene
		_ = json.Unmarshal(raw, &disk)
		for _, c := range disk {
			if c.ID != "" && c.Backdrop.Validate() == nil {
				customs = append(customs, c)
			}
		}
	}
	s.choice, s.customs, s.loaded = choice, customs, true
}

// find 返回一套布景的画面；没有这一套时为空。
func (s *Scenes) find(id string) *uischema.HomeBackdropSpec {
	if spec := scene.Builtin(id, s.clock()); spec != nil {
		return spec
	}
	for i := range s.customs {
		if s.customs[i].ID == id {
			return &s.customs[i].Backdrop
		}
	}
	return nil
}

// choose 换成 id 指的那一套，auto 跟着节日走，off 什么都不画。
func (s *Scenes) choose(ctx context.Context, h *pluginsdk.Host, id string) error {
	id = strings.TrimSpace(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if id != scene.Auto && id != scene.Off && s.find(id) == nil {
		return errSceneMissing
	}
	if err := h.Store().Set(ctx, sceneChoiceKVKey, id); err != nil {
		return err
	}
	s.choice = id
	return s.publishLocked(ctx, h)
}

// add 收下一套自制布景并马上用上；同名的直接替换，方便反复改同一套。
func (s *Scenes) add(ctx context.Context, h *pluginsdk.Host, in scene.Scene) (string, error) {
	s.mu.Lock()
	next := append([]scene.Scene(nil), s.customs...)
	at := -1
	for i := range next {
		if next[i].Name == in.Name {
			at = i
		}
	}
	if at < 0 {
		if len(next) >= maxCustomScenes {
			s.mu.Unlock()
			return "", errTooManyScenes
		}
		s.seq++
		in.ID = fmt.Sprintf("scene-%d-%d", s.clock().UnixMilli(), s.seq)
		next = append(next, in)
	} else {
		in.ID = next[at].ID
		next[at] = in
		if s.shown == in.ID {
			s.sent = false // 画面换了，编号没换，要重新发布
		}
	}
	if err := h.Store().Set(ctx, customScenesKVKey, next); err != nil {
		s.mu.Unlock()
		return "", err
	}
	s.customs = next
	s.mu.Unlock()
	return in.ID, s.choose(ctx, h, in.ID)
}

// remove 删掉一套自制布景；正在用它时首页回到跟着节日走。
func (s *Scenes) remove(ctx context.Context, h *pluginsdk.Host, id string) error {
	id = strings.TrimSpace(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if scene.Builtin(id, s.clock()) != nil {
		return errSceneBuiltin
	}
	next := make([]scene.Scene, 0, len(s.customs))
	for _, c := range s.customs {
		if c.ID != id {
			next = append(next, c)
		}
	}
	if len(next) == len(s.customs) {
		return errSceneMissing
	}
	if err := h.Store().Set(ctx, customScenesKVKey, next); err != nil {
		return err
	}
	s.customs = next
	if s.choice != id {
		return nil
	}
	if err := h.Store().Set(ctx, sceneChoiceKVKey, scene.Auto); err != nil {
		return err
	}
	s.choice = scene.Auto
	return s.publishLocked(ctx, h)
}

// mount 记下首页背景的位置，并把现在该显示的布景发过去。
func (s *Scenes) mount(ctx context.Context, h *pluginsdk.Host, surface string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.surface, s.sent = surface, false
	return s.publishLocked(ctx, h)
}

// publish 发布现在该显示的布景；和已经发布的是同一套时什么都不做。
func (s *Scenes) publish(ctx context.Context, h *pluginsdk.Host) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.publishLocked(ctx, h)
}

func (s *Scenes) publishLocked(ctx context.Context, h *pluginsdk.Host) error {
	id := s.choice
	switch id {
	case scene.Auto:
		id = scene.Today(s.clock())
	case scene.Off:
		id = ""
	}
	if s.surface == "" || s.sent && id == s.shown {
		return nil
	}
	spec := s.find(id)
	msg := MessagesFor(h.Locale())
	s.revision++
	// 换布景多半是从工坊弹窗里点的，要指明发到首页，否则会发回弹窗自己的位置。
	if err := h.PublishDocumentForSurface(ctx, s.surface, SceneSlotID, s.revision, uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotHomeBackdrop,
		ID:            SceneSlotID,
		Title:         msg.SceneSection,
		Disabled:      spec == nil,
		HomeBackdrop:  spec,
	}); err != nil {
		return err
	}
	s.shown, s.sent = id, true
	return nil
}

// run 按小时复查日期，跨进或走出节日时换画面。发布失败多半是宿主正在关闭；没关的话下次复查会再试。
func (s *Scenes) run(ctx context.Context, h *pluginsdk.Host, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			s.ensureLoaded(ctx, h)
			_ = s.publish(ctx, h)
		}
	}
}

// StudioSceneCard 是工坊弹窗里一张布景卡片。
type StudioSceneCard struct {
	ID      string           `json:"id"`
	Name    string           `json:"name"`
	Builtin bool             `json:"builtin"`
	Active  bool             `json:"active"`
	Thumb   []scene.ThumbInk `json:"thumb,omitempty"`
}

// cards 按“跟随节日、自带、自制”的顺序列出全部布景；一张都没有选中时就是不用布景。
func (s *Scenes) cards(msg Messages) []StudioSceneCard {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock()
	out := []StudioSceneCard{{ID: scene.Auto, Name: msg.SceneAuto, Builtin: true, Thumb: scene.Thumb(scene.Builtin(scene.Next(now), now))}}
	for _, id := range scene.BuiltinIDs {
		out = append(out, StudioSceneCard{ID: id, Name: msg.SceneNames[id], Builtin: true, Thumb: scene.Thumb(scene.Builtin(id, now))})
	}
	for i := range s.customs {
		out = append(out, StudioSceneCard{ID: s.customs[i].ID, Name: s.customs[i].Name, Thumb: scene.Thumb(&s.customs[i].Backdrop)})
	}
	for i := range out {
		out[i].Active = out[i].ID == s.choice
	}
	return out
}

// export 返回一套布景的文件内容，可以改完再导入，也可以发给别人。
func (s *Scenes) export(id string, msg Messages) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	spec := s.find(id)
	if spec == nil {
		return "", errSceneMissing
	}
	name := msg.SceneNames[id]
	for _, c := range s.customs {
		if c.ID == id {
			name = c.Name
		}
	}
	raw, err := json.MarshalIndent(struct {
		Name     string                     `json:"name"`
		Backdrop *uischema.HomeBackdropSpec `json:"backdrop"`
	}{name, spec}, "", " ")
	return string(raw), err
}

func (p *Plugin) handleSceneRPC(ctx context.Context, method string, req pluginapi.UIRPCRequest, h *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var args skinIDArgs
	if err := decodeRPCArgs(req.Args, &args); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	msg := MessagesFor(h.Locale())
	id := strings.TrimSpace(args.ID)
	var err error
	switch method {
	case "studio.setScene":
		err = p.scenes.choose(ctx, h, id)
	case "studio.deleteScene":
		if err = p.scenes.remove(ctx, h, id); err == nil {
			p.notifyToast(ctx, h, msg.ToastSceneDeleted, "success")
		}
	case "studio.copyScene":
		var text string
		if text, err = p.scenes.export(id, msg); err == nil {
			err = h.Clipboard().WriteText(ctx, text)
		}
		if err == nil {
			p.notifyToast(ctx, h, msg.ToastCopied, "success")
		}
	}
	if err != nil {
		return pluginapi.UIRPCResponse{}, errors.New(msg.SceneErrorText(err))
	}
	return p.currentSnapshotResponse(h)
}

func (p *Plugin) currentSnapshotResponse(h *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	p.mu.Lock()
	st := p.lastState
	p.mu.Unlock()
	return p.marshalSnapshotResponse(h.Locale(), st)
}

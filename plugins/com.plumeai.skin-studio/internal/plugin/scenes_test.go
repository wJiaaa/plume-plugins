package plugin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.skin-studio/internal/scene"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	sceneSurf = "ext:" + PluginID + ":" + SceneSlotID
	modalSurf = "ext:" + PluginID + ":" + ModalSlotID
)

// sceneHarness 起一份时间可拨的插件，并挂上首页背景槽位。
func sceneHarness(t *testing.T, now *time.Time) (*Plugin, *plugintest.Harness, *fakeAppearanceBackend) {
	t.Helper()
	t.Setenv(pluginapi.EnvPluginLocale, pluginapi.LocaleZhHans)
	p, err := New(Options{Clock: func() time.Time { return *now }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	fake := newFakeAppearanceBackend()
	h := plugintest.New(t, p.Server(), plugintest.WithAllCapabilities(),
		plugintest.WithCapabilityHandler(pluginapi.CapAppearanceRead, fake.handleRead),
		plugintest.WithCapabilityHandler(pluginapi.CapAppearanceWrite, fake.handleWrite),
		plugintest.WithCapabilityHandler(pluginapi.CapClipboardWrite, fake.handleClipboard))
	if err := h.MountUI(pluginapi.UIMountRequest{SurfaceID: sceneSurf, SlotID: SceneSlotID, Kind: pluginapi.UISlotHomeBackdrop, MountSeq: 1}); err != nil {
		t.Fatal(err)
	}
	return p, h, fake
}

// onHome 返回首页上正显示的画面，没有布景时为空。
func onHome(t *testing.T, h *plugintest.Harness) *uischema.HomeBackdropSpec {
	t.Helper()
	doc, _, _ := latestPublishedDoc(t, h, SceneSlotID)
	if doc.Disabled != (doc.HomeBackdrop == nil) {
		t.Fatalf("disabled=%v but backdrop=%v", doc.Disabled, doc.HomeBackdrop != nil)
	}
	return doc.HomeBackdrop
}

func activeScene(snap StudioSnapshot) string {
	for _, c := range snap.Scenes {
		if c.Active {
			return c.ID
		}
	}
	return ""
}

func sceneFile(t *testing.T, name, from string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"name": name, "backdrop": scene.Builtin(from, time.Now())})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestHomeSceneFollowsTheHolidaysUntilOneIsChosen(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
	p, h, _ := sceneHarness(t, &now)
	if onHome(t, h) != nil {
		t.Fatal("an ordinary day shows a scene")
	}
	for _, c := range []struct {
		day  int
		want string
	}{{18, "winter"}, {31, "newyear"}} {
		day, want := c.day, c.want
		now = time.Date(2026, 12, day, 0, 30, 0, 0, time.Local)
		before := len(h.PublishedUIs())
		if err := p.scenes.publish(context.Background(), p.host); err != nil {
			t.Fatal(err)
		}
		// 不经请求直接发布时，夹具要稍后才收到。
		for end := time.Now().Add(3 * time.Second); len(h.PublishedUIs()) == before && time.Now().Before(end); {
			time.Sleep(time.Millisecond)
		}
		if got := onHome(t, h); !reflect.DeepEqual(got, scene.Builtin(want, now)) {
			t.Errorf("December %d does not show %s", day, want)
		}
	}
	sent := len(h.PublishedUIs())
	if err := p.scenes.publish(context.Background(), p.host); err != nil || len(h.PublishedUIs()) != sent {
		t.Errorf("the same scene was published again (err=%v)", err)
	}

	if got := activeScene(callStudioRPC(t, h, modalSurf, "studio.setScene", map[string]any{"id": "sea"})); got != "sea" {
		t.Errorf("active scene = %q", got)
	}
	if !reflect.DeepEqual(onHome(t, h), scene.Builtin("sea", now)) {
		t.Error("choosing a scene did not change the home page")
	}
	if got := activeScene(callStudioRPC(t, h, modalSurf, "studio.setScene", map[string]any{"id": scene.Off})); got != "" || onHome(t, h) != nil {
		t.Errorf("turning scenes off left %q", got)
	}
}

func TestImportedSceneIsKeptReplacedExportedAndDeleted(t *testing.T) {
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.Local)
	p, h, fake := sceneHarness(t, &now)
	snap := callStudioRPC(t, h, modalSurf, "studio.importJson", map[string]any{"rawJson": sceneFile(t, "我的海", "sea")})
	id := activeScene(snap)
	mine := snap.Scenes[len(snap.Scenes)-1]
	if mine.ID != id || mine.Name != "我的海" || mine.Builtin || len(mine.Thumb) == 0 || onHome(t, h) == nil {
		t.Fatalf("imported scene is not in use: active=%q last=%q", id, mine.ID)
	}

	// 同名再导入是改同一套，首页立刻换成新画面。
	snap = callStudioRPC(t, h, modalSurf, "studio.importJson", map[string]any{"rawJson": sceneFile(t, "我的海", "camp")})
	if activeScene(snap) != id || len(snap.Scenes) != 1+len(scene.BuiltinIDs)+1 || !reflect.DeepEqual(onHome(t, h), scene.Builtin("camp", now)) {
		t.Error("importing the same name again did not replace the scene")
	}

	// 重启后还在，还是选中的。
	again := newScenes(func() time.Time { return now })
	again.ensureLoaded(context.Background(), p.host)
	if again.choice != id || len(again.customs) != 1 {
		t.Errorf("after a restart: choice=%q customs=%d", again.choice, len(again.customs))
	}

	callStudioRPC(t, h, modalSurf, "studio.copyScene", map[string]any{"id": id})
	if got, err := scene.Parse(fake.copiedText); err != nil || got.Name != "我的海" {
		t.Errorf("the copied scene cannot be imported again: %v", err)
	}

	snap = callStudioRPC(t, h, modalSurf, "studio.deleteScene", map[string]any{"id": id})
	if activeScene(snap) != scene.Auto || onHome(t, h) != nil {
		t.Error("deleting the scene in use should fall back to following the holidays")
	}
	raw, _ := json.Marshal(map[string]any{"id": "sea"})
	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{SurfaceID: modalSurf, Method: "studio.deleteScene", Args: raw}); err == nil {
		t.Error("a built-in scene was deleted")
	}
}

func TestSceneToolSavesAFileAndReportsMistakes(t *testing.T) {
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.Local)
	_, h, _ := sceneHarness(t, &now)
	call := func(args map[string]any) (string, bool) {
		t.Helper()
		res, err := h.CallTool(SceneToolName, args)
		if err != nil {
			t.Fatal(err)
		}
		return res.Result.Content, res.Result.IsError
	}
	file := filepath.Join(t.TempDir(), "scene.json")
	if err := os.WriteFile(file, []byte(sceneFile(t, "Deep blue", "sea")), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, bad := call(map[string]any{"action": "preview", "file": file}); bad || onHome(t, h) != nil {
		t.Fatalf("preview should only draw a picture: %s", out)
	}
	if info, err := os.Stat(strings.TrimSuffix(file, ".json") + "-preview.png"); err != nil || info.Size() < 1000 {
		t.Fatalf("preview picture: %v", err)
	}
	out, bad := call(map[string]any{"action": "save", "file": file})
	if bad || !strings.Contains(out, `"name":"Deep blue"`) || strings.Contains(out, "thumb") || onHome(t, h) == nil {
		t.Fatalf("save: %s", out)
	}
	if out, bad = call(map[string]any{"action": "export", "id": "camp"}); bad || !scene.LooksLikeScene(out) {
		t.Errorf("export: %.80s", out)
	}
	for _, args := range []map[string]any{
		{"action": "save", "file": "scene.json"}, {"action": "save", "file": file + ".missing"},
		{"action": "apply", "id": "nope"}, {"action": "remove", "id": "winter"}, {"action": "export", "id": "nope"},
	} {
		if out, bad := call(args); !bad {
			t.Errorf("%v was accepted: %.80s", args, out)
		}
	}
}

func TestManifestDeclaresTheSceneSlotAndTool(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := pluginapi.ParseManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	slot := false
	for _, s := range m.UISlots {
		slot = slot || s.Kind == pluginapi.UISlotHomeBackdrop && s.ID == SceneSlotID
	}
	if !slot {
		t.Error("the home_backdrop slot is not declared")
	}
	for _, tool := range m.Tools {
		if tool.Name != SceneToolName {
			continue
		}
		var want, got any
		_ = json.Unmarshal(sceneToolSchema(), &want)
		_ = json.Unmarshal(tool.InputSchema, &got)
		if !reflect.DeepEqual(got, want) {
			t.Error("the manifest and the server describe the scene tool differently")
		}
		return
	}
	t.Error("the scene tool is not declared")
}

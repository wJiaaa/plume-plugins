// scene_tool.go 实现 skin_studio_scene 工具：让 AI 列出、换上、预览、收下和删除首页布景。
package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.skin-studio/internal/scene"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// SceneToolName 是暴露给 Agent 的布景工具名。
const SceneToolName = "skin_studio_scene"

func sceneToolSchema() json.RawMessage {
	raw, _ := json.Marshal(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": []string{"list", "apply", "save", "preview", "remove", "export"}},
			"id":     map[string]any{"type": "string", "description": "For apply, remove and export: an id returned by list. apply also takes \"auto\" (follow the holidays) and \"off\"."},
			"file":   map[string]any{"type": "string", "description": "For preview and save: absolute path of a scene JSON file {\"name\", \"backdrop\": {\"inks\", \"sprites\", \"layers\", \"mascotHat\"}}. preview writes a PNG next to it, light on top and dark below. save keeps the scene and applies it right away, replacing any scene with the same name."},
		},
		"required":             []string{"action"},
		"additionalProperties": false,
	})
	return raw
}

func (p *Plugin) handleSceneTool(ctx context.Context, run pluginsdk.ToolRun) (pluginapi.ToolResult, error) {
	h := run.Host
	p.bindHost(h)
	p.scenes.ensureLoaded(ctx, h)
	var args struct {
		Action string `json:"action"`
		ID     string `json:"id"`
		File   string `json:"file"`
	}
	if err := json.Unmarshal(run.Call.Input, &args); err != nil {
		return toolErrorResult("Invalid JSON arguments."), nil
	}
	msg := MessagesFor(pluginapi.LocaleEn)
	var err error
	switch args.Action {
	case "list":
	case "apply":
		err = p.scenes.choose(ctx, h, args.ID)
	case "save":
		var in scene.Scene
		if in, err = readSceneFile(args.File); err == nil {
			_, err = p.scenes.add(ctx, h, in)
		}
	case "preview":
		png, perr := previewSceneFile(args.File)
		if perr != nil {
			return toolErrorResult(perr.Error()), nil
		}
		return pluginapi.ToolResult{Content: "Preview written to " + png + ". Open it to check the drawing."}, nil
	case "remove":
		err = p.scenes.remove(ctx, h, args.ID)
	case "export":
		text, xerr := p.scenes.export(strings.TrimSpace(args.ID), msg)
		if xerr != nil {
			return toolErrorResult(xerr.Error()), nil
		}
		return pluginapi.ToolResult{Content: text}, nil
	default:
		return toolErrorResult("Unknown action. Use list, apply, preview, save, remove or export."), nil
	}
	if err != nil {
		return toolErrorResult(err.Error()), nil
	}
	if args.Action != "list" {
		p.refreshAllMounted(ctx, h)
	}
	cards := p.scenes.cards(msg)
	for i := range cards {
		cards[i].Thumb = nil
	}
	raw, err := json.Marshal(map[string]any{"scenes": cards})
	if err != nil {
		return toolErrorResult(err.Error()), nil
	}
	return pluginapi.ToolResult{Content: string(raw)}, nil
}

// previewSceneFile 把布景文件画成图，存在它旁边，返回图的路径。
func previewSceneFile(path string) (string, error) {
	in, err := readSceneFile(path)
	if err != nil {
		return "", err
	}
	raw, err := scene.Preview(&in.Backdrop)
	if err != nil {
		return "", err
	}
	path = strings.TrimSpace(path)
	out := strings.TrimSuffix(path, filepath.Ext(path)) + "-preview.png"
	if err := os.WriteFile(out, raw, 0o644); err != nil {
		return "", errors.New("the preview could not be written next to the scene file")
	}
	return out, nil
}

// readSceneFile 读一份布景文件；出错时只说哪里不对，不把文件内容带回去。
func readSceneFile(path string) (scene.Scene, error) {
	path = strings.TrimSpace(path)
	if !filepath.IsAbs(path) {
		return scene.Scene{}, errSceneFile
	}
	f, err := os.Open(path)
	if err != nil {
		return scene.Scene{}, errSceneFile
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, scene.MaxFileBytes+1))
	if err != nil {
		return scene.Scene{}, errSceneFile
	}
	return scene.Parse(string(raw))
}

// tool.go 实现 skin_studio_theme Agent 工具（list/apply/save/remove/reset），
// 在工具执行修改皮肤或恢复默认后同步刷新已挂载的侧栏浮层与居中模态窗。
package plugin

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.skin-studio/internal/skin"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func skinStudioToolSchema() json.RawMessage {
	colorProps := make(map[string]any, len(skin.ColorKeys))
	for _, key := range skin.ColorKeys {
		colorProps[key] = map[string]any{
			"type":        "string",
			"description": "#RRGGBB hex color",
		}
	}
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type": "string",
				"enum": []string{"list", "apply", "save", "remove", "reset"},
			},
			"id": map[string]any{
				"type":        "string",
				"description": "An id returned by list, for apply or remove.",
			},
			"name": map[string]any{
				"type":        "string",
				"description": "Name for the new skin, in the user's language; at most 80 characters.",
			},
			"base": map[string]any{
				"type": "string",
				"enum": []string{"light", "dark"},
			},
			"colors": map[string]any{
				"type":                 "object",
				"properties":           colorProps,
				"required":             skin.ColorKeys,
				"additionalProperties": false,
			},
			"tokens": map[string]any{
				"type":                 "object",
				"additionalProperties": map[string]any{"type": "string"},
			},
			"backdrop": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"from": map[string]any{"type": "string", "description": "#RRGGBB hex color"},
					"to":   map[string]any{"type": "string", "description": "#RRGGBB hex color"},
				},
				"required":             []string{"from", "to"},
				"additionalProperties": false,
			},
			"markdown": map[string]any{
				"type":        "object",
				"description": "Optional recommended reading typography suggestion (applied only when user enables follow-skin).",
				"properties": map[string]any{
					"preset":        map[string]any{"type": "string", "enum": []string{"airy", "codex", "minimal", "compact"}},
					"inlineStyle":   map[string]any{"type": "string", "enum": []string{"none", "tint", "pill", "outline"}},
					"inlineTintPct": map[string]any{"type": "integer", "minimum": 0, "maximum": 14},
					"codeStyle":     map[string]any{"type": "string", "enum": []string{"card", "floating", "borderless", "terminal"}},
					"lineHeightPct": map[string]any{"type": "integer", "minimum": 145, "maximum": 195},
				},
				"required":             []string{"preset"},
				"additionalProperties": false,
			},
		},
		"required":             []string{"action"},
		"additionalProperties": false,
	}
	raw, _ := json.Marshal(schema)
	return raw
}

type toolLibraryView struct {
	Skins       []skin.StudioSkin                       `json:"skins"`
	StaticSkins []pluginapi.AppearanceStaticSkinSummary `json:"staticSkins,omitempty"`
	ActiveID    *string                                 `json:"activeId"`
}

func (p *Plugin) handleThemeTool(ctx context.Context, run pluginsdk.ToolRun) (pluginapi.ToolResult, error) {
	h := run.Host
	p.bindHost(h)
	p.lib.EnsureLoaded(ctx, h)

	var args map[string]any
	if err := json.Unmarshal(run.Call.Input, &args); err != nil || args == nil {
		return toolErrorResult("Invalid JSON arguments."), nil
	}
	action, _ := args["action"].(string)

	var (
		st  pluginapi.AppearanceStateResponse
		err error
	)
	switch action {
	case "list":
		st, err = h.Appearance().State(ctx)

	case "reset":
		st, err = h.Appearance().ClearOverride(ctx, pluginapi.AppearanceClearOverrideRequest{})
		if err == nil {
			p.setStateAndRefresh(ctx, h, st)
		}

	case "apply":
		_, hasID := args["id"]
		hasFields := hasAnyArg(args, "colors", "name", "base", "tokens", "backdrop", "markdown")
		if hasID && hasFields {
			return toolErrorResult("Use either id or name/base/colors/tokens/backdrop/markdown, not both."), nil
		}
		if id, ok := args["id"].(string); ok {
			id = strings.TrimSpace(id)
			if target, found := p.lib.FindByID(id); found {
				st, err = h.Appearance().ApplyOverride(ctx, pluginapi.AppearanceOverrideRequest{
					Skin: skin.ToAppearanceResolvedSkin(target),
				})
			} else {
				st, err = h.Appearance().SelectStaticSkin(ctx, pluginapi.AppearanceSelectStaticSkinRequest{
					SkinID: id,
				})
			}
			if err == nil {
				p.setStateAndRefresh(ctx, h, st)
			}
		} else {
			parsed, perr := skin.ParseSkinMap(args)
			if perr != nil {
				return toolErrorResult(MessagesFor(pluginapi.LocaleEn).ErrorText(perr)), nil
			}
			saved, aerr := p.lib.Add(ctx, h, parsed)
			if aerr != nil {
				return toolErrorResult(MessagesFor(pluginapi.LocaleEn).ErrorText(aerr)), nil
			}
			st, err = h.Appearance().ApplyOverride(ctx, pluginapi.AppearanceOverrideRequest{
				Skin: skin.ToAppearanceResolvedSkin(saved),
			})
			if err == nil {
				p.setStateAndRefresh(ctx, h, st)
			}
		}

	case "save":
		if _, hasColors := args["colors"]; !hasColors {
			name, _ := args["name"].(string)
			curSt, serr := h.Appearance().State(ctx)
			if serr != nil {
				return toolErrorResult(serr.Error()), nil
			}
			if curSt.ActiveSkin == nil || curSt.Source == "none" || curSt.Source == "" {
				return toolErrorResult(MessagesFor(pluginapi.LocaleEn).ErrNoCurrent), nil
			}
			var candidate skin.Skin
			if cur, found := p.lib.FindByID(curSt.ActiveSkin.ID); found {
				candidate = cur.ToSkin()
				candidate.Name = strings.TrimSpace(name)
			} else {
				candidate = skinFromResolved(strings.TrimSpace(name), *curSt.ActiveSkin)
			}
			if _, aerr := p.lib.Add(ctx, h, candidate); aerr != nil {
				return toolErrorResult(MessagesFor(pluginapi.LocaleEn).ErrorText(aerr)), nil
			}
			st = curSt
			p.setStateAndRefresh(ctx, h, st)
		} else {
			parsed, perr := skin.ParseSkinMap(args)
			if perr != nil {
				return toolErrorResult(MessagesFor(pluginapi.LocaleEn).ErrorText(perr)), nil
			}
			if _, aerr := p.lib.Add(ctx, h, parsed); aerr != nil {
				return toolErrorResult(MessagesFor(pluginapi.LocaleEn).ErrorText(aerr)), nil
			}
			st, err = h.Appearance().State(ctx)
			if err == nil {
				p.setStateAndRefresh(ctx, h, st)
			}
		}

	case "remove":
		id, ok := args["id"].(string)
		if !ok || strings.TrimSpace(id) == "" {
			return toolErrorResult("remove requires id."), nil
		}
		if rerr := p.lib.Remove(ctx, h, id); rerr != nil {
			return toolErrorResult(MessagesFor(pluginapi.LocaleEn).ErrorText(rerr)), nil
		}
		st, err = h.Appearance().State(ctx)
		if err == nil && st.ActiveSkin != nil && st.ActiveSkin.ID == strings.TrimSpace(id) {
			if cleared, cerr := h.Appearance().ClearOverride(ctx, pluginapi.AppearanceClearOverrideRequest{}); cerr == nil {
				st = cleared
			}
		}
		if err == nil {
			p.setStateAndRefresh(ctx, h, st)
		}

	default:
		return toolErrorResult("Unknown action. Use list, apply, save, remove or reset."), nil
	}

	if err != nil {
		return toolErrorResult(err.Error()), nil
	}
	var activePtr *string
	if id := activeSkinIDFromState(st); id != "" {
		activePtr = &id
	}
	payload, marshalErr := json.Marshal(toolLibraryView{
		Skins:       p.lib.All(),
		StaticSkins: st.StaticSkins,
		ActiveID:    activePtr,
	})
	if marshalErr != nil {
		return toolErrorResult(marshalErr.Error()), nil
	}
	return pluginapi.ToolResult{
		Content: string(payload),
	}, nil
}

func toolErrorResult(msg string) pluginapi.ToolResult {
	return pluginapi.ToolResult{
		Content: msg,
		IsError: true,
	}
}

func hasAnyArg(m map[string]any, keys ...string) bool {
	for _, k := range keys {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}

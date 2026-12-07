// discovery_commands.go 通过 Codex app-server 的 skills/list 探测可用斜杠技能，并转换为 EngineSlashCommand 列表。
package engine

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	skillsStartTimeout = 8 * time.Second
	skillsListTimeout  = 2500 * time.Millisecond
	skillsCacheTTL     = 60 * time.Second
	maxCommandDescRune = 240
)

// ListCommands 查询 Codex 已启用的技能列表并映射为 Plume 斜杠命令。
// 若 CLI 不可用或旧版 Codex 不支持 skills/list，安全降级返回空列表而不阻断模型目录刷新。
func (d *DiscoveryService) ListCommands(ctx context.Context) []pluginapi.EngineSlashCommand {
	if ctx == nil {
		ctx = context.Background()
	}
	d.mu.Lock()
	if d.commandsCached && time.Since(d.commandsCachedAt) < skillsCacheTTL {
		cached := append([]pluginapi.EngineSlashCommand(nil), d.cachedCommands...)
		d.mu.Unlock()
		return cached
	}
	d.mu.Unlock()

	cli, err := d.ProbeCLI(ctx, false)
	if err != nil || !cli.Found {
		return nil
	}
	ver := derefStr(cli.Version)
	// 冷启动 app-server 单独享有启动预算，避免握手耗时挤占 skills/list 请求超时。
	startCtx, startCancel := context.WithTimeout(ctx, skillsStartTimeout)
	_, startErr := d.host.EnsureStarted(startCtx, ver)
	startCancel()
	if startErr != nil {
		return nil
	}
	reqCtx, reqCancel := context.WithTimeout(ctx, skillsListTimeout)
	defer reqCancel()
	raw, err := d.host.Request(reqCtx, protocol.MethodSkillsList, map[string]any{}, skillsListTimeout, ver)
	if err != nil {
		return nil
	}
	cmds := parseCodexSkillsToCommands(raw)
	d.mu.Lock()
	d.cachedCommands = append([]pluginapi.EngineSlashCommand(nil), cmds...)
	d.commandsCachedAt = time.Now()
	d.commandsCached = true
	d.mu.Unlock()
	return cmds
}

func parseCodexSkillsToCommands(raw json.RawMessage) []pluginapi.EngineSlashCommand {
	var resp struct {
		Data []struct {
			Skills []struct {
				Name             string `json:"name"`
				Description      string `json:"description"`
				ShortDescription string `json:"shortDescription"`
				Enabled          bool   `json:"enabled"`
				Interface        *struct {
					ShortDescription string `json:"shortDescription"`
				} `json:"interface"`
			} `json:"skills"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil
	}
	seen := make(map[string]bool)
	out := make([]pluginapi.EngineSlashCommand, 0)
	for _, entry := range resp.Data {
		for _, sk := range entry.Skills {
			if !sk.Enabled {
				continue
			}
			name := normalizeSlashCommandName(sk.Name)
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			desc := ""
			if sk.Interface != nil {
				desc = strings.TrimSpace(sk.Interface.ShortDescription)
			}
			if desc == "" {
				desc = strings.TrimSpace(sk.ShortDescription)
			}
			if desc == "" {
				desc = strings.TrimSpace(sk.Description)
			}
			out = append(out, pluginapi.EngineSlashCommand{
				EngineID:    "codex",
				Name:        name,
				Description: truncateCommandDesc(desc),
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	if len(out) > pluginapi.MaxEngineSlashCommands {
		out = out[:pluginapi.MaxEngineSlashCommands]
	}
	return out
}

func normalizeSlashCommandName(raw string) string {
	name := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "/"))
	if name == "" || len(name) > 64 {
		return ""
	}
	for _, r := range name {
		isAlphaNum := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		if !isAlphaNum && r != '-' && r != '_' && r != ':' && r != '.' {
			return ""
		}
	}
	return name
}

func truncateCommandDesc(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= maxCommandDescRune {
		return s
	}
	return string(r[:maxCommandDescRune])
}

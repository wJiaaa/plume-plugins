// discovery_commands.go 通过 Codex app-server 的 skills/list 探测全局与按工作目录项目级斜杠技能，并转换为 EngineSlashCommand 列表。
package engine

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	skillsStartTimeout  = 8 * time.Second
	skillsListTimeout   = 2500 * time.Millisecond
	skillsCacheTTL      = 60 * time.Second
	maxCWDSkillsBuckets = 32
	maxCommandDescRune  = 240
)

type cwdSkillsCacheEntry struct {
	cmds      []pluginapi.EngineSlashCommand
	fetchedAt time.Time
}

// InvalidateCommandsCache 在收到 skills/changed 后失效全局与全部目录分桶技能缓存，下次查询触发 forceReload。
func (d *DiscoveryService) InvalidateCommandsCache() {
	d.mu.Lock()
	d.skillsCacheGen++
	d.commandsCached = false
	clear(d.cwdCommands)
	d.forceReloadSkills = true
	d.mu.Unlock()
}

// ListCommands 查询 Codex 全局已启用的技能列表并映射为 Plume 斜杠命令。
// 若 CLI 不可用或旧版 Codex 不支持 skills/list，安全降级返回空列表而不阻断模型目录刷新。
func (d *DiscoveryService) ListCommands(ctx context.Context) []pluginapi.EngineSlashCommand {
	return d.ListCommandsForCWD(ctx, "")
}

// ListCommandsForCWD 按目标工作目录查询 Codex 项目级 + 全局已启用技能（skills/list({cwds:[cwd]})），带 60s 按目录分桶缓存。
func (d *DiscoveryService) ListCommandsForCWD(ctx context.Context, cwd string) []pluginapi.EngineSlashCommand {
	if ctx == nil {
		ctx = context.Background()
	}
	cleanCWD := strings.TrimSpace(cwd)
	if cleanCWD != "" {
		cleanCWD = filepath.Clean(cleanCWD)
	}

	d.mu.Lock()
	if cleanCWD == "" {
		if d.commandsCached && time.Since(d.commandsCachedAt) < skillsCacheTTL {
			cached := append([]pluginapi.EngineSlashCommand(nil), d.cachedCommands...)
			d.mu.Unlock()
			return cached
		}
	} else if d.cwdCommands != nil {
		if entry, ok := d.cwdCommands[cleanCWD]; ok && time.Since(entry.fetchedAt) < skillsCacheTTL {
			cached := append([]pluginapi.EngineSlashCommand(nil), entry.cmds...)
			d.mu.Unlock()
			return cached
		}
	}
	startGen := d.skillsCacheGen
	forceReload := d.forceReloadSkills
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

	params := map[string]any{}
	if cleanCWD != "" {
		params["cwds"] = []string{cleanCWD}
	}
	if forceReload {
		params["forceReload"] = true
	}
	reqCtx, reqCancel := context.WithTimeout(ctx, skillsListTimeout)
	raw, err := d.host.Request(reqCtx, protocol.MethodSkillsList, params, skillsListTimeout, ver)
	reqCancel()
	if err != nil && cleanCWD != "" && reInvalidParamsError.MatchString(collectErrorCorpus(err)) {
		// 旧版 Codex 不支持 cwds 字段时回退无 cwds 的全局 skills/list。
		fallbackParams := map[string]any{}
		if forceReload {
			fallbackParams["forceReload"] = true
		}
		fctx, fcancel := context.WithTimeout(ctx, skillsListTimeout)
		raw, err = d.host.Request(fctx, protocol.MethodSkillsList, fallbackParams, skillsListTimeout, ver)
		fcancel()
	}
	if err != nil {
		return nil
	}

	cmds := parseCodexSkillsToCommands(raw)
	now := time.Now()
	d.mu.Lock()
	if d.skillsCacheGen == startGen {
		if cleanCWD == "" {
			d.cachedCommands = append([]pluginapi.EngineSlashCommand(nil), cmds...)
			d.commandsCachedAt = now
			d.commandsCached = true
		} else {
			if d.cwdCommands == nil {
				d.cwdCommands = make(map[string]cwdSkillsCacheEntry)
			}
			evictOldestSkillsBucketLocked(d.cwdCommands, cleanCWD)
			d.cwdCommands[cleanCWD] = cwdSkillsCacheEntry{
				cmds:      append([]pluginapi.EngineSlashCommand(nil), cmds...),
				fetchedAt: now,
			}
		}
		d.forceReloadSkills = false
	}
	d.mu.Unlock()
	return cmds
}

func evictOldestSkillsBucketLocked(buckets map[string]cwdSkillsCacheEntry, keepKey string) {
	if len(buckets) < maxCWDSkillsBuckets {
		return
	}
	if _, exists := buckets[keepKey]; exists {
		return
	}
	oldestKey := ""
	var oldestAt time.Time
	for k, v := range buckets {
		if oldestKey == "" || v.fetchedAt.Before(oldestAt) {
			oldestKey, oldestAt = k, v.fetchedAt
		}
	}
	if oldestKey != "" {
		delete(buckets, oldestKey)
	}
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

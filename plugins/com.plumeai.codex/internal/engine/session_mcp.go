// session_mcp.go 实现宿主 HTTP MCP 到 Codex 点分键配置映射，含 Plume 关键协作工具的 direct 暴露拆分与旧版降级剥离。
package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strconv"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	plumeMCPServerName       = "plume"
	plumeDirectMCPServerName = "plume_direct"
)

// plumeDirectTools 覆盖历史裸名与纯契约化经 Plume ToolNameCodec 协议边界编码后的 wire 名，
// 确保新旧 Plume 宿主上的高优先级编排工具都能拆分到 plume_direct 直曝而不被折叠进 code_mode/deferred。
var plumeDirectTools = []string{
	"task",
	"stop_subagent",
	"spawn_session",
	"plume_subagents__task_516af4dc",
	"plume_subagents__stop_subagent_cfa46e14",
	"plume_spawn-session__spawn_session_69d2cc43",
}

var plumeDirectOmitSurfaces = []string{"code_mode", "deferred"}

type normalizedMCPServer struct {
	key     string
	rawURL  string
	headers map[string]string
}

// BuildCodexMCPConfig 将宿主透传的 HTTP MCP 服务器列表映射为 Codex 点分键 `mcp_servers.<name>` 覆盖对象，
// 仅增改指定服务器而不覆盖用户 ~/.codex/config.toml 中原有的其他 MCP 服务器，同时返回不含敏感头明文的指纹。
func BuildCodexMCPConfig(servers []pluginapi.EngineMCPServer) (map[string]any, string) {
	cfg, fp, _ := BuildCodexMCPConfigWithNames(servers)
	return cfg, fp
}

// BuildCodexMCPConfigWithNames 与 BuildCodexMCPConfig 相同，并额外返回排序去重后的服务器名列表。
// 当包含宿主 `plume` MCP 桥接且未显式传入 `plume_direct` 时，自动拆分为：
// - `mcp_servers.plume`：禁用高优先级协作工具，保留其余宿主工具；
// - `mcp_servers.plume_direct`：仅启用 `task`/`stop_subagent`/`spawn_session` 并从 `code_mode`/`deferred` 排除以直接暴露。
func BuildCodexMCPConfigWithNames(servers []pluginapi.EngineMCPServer) (map[string]any, string, []string) {
	if len(servers) == 0 {
		return nil, "", nil
	}
	byName := make(map[string]normalizedMCPServer, len(servers)+1)
	for _, srv := range servers {
		name := strings.TrimSpace(srv.Name)
		rawURL := strings.TrimSpace(srv.URL)
		if name == "" || rawURL == "" {
			continue
		}
		cfgKey, ok := formatMCPConfigKey(name)
		if !ok {
			continue
		}
		byName[name] = normalizedMCPServer{key: cfgKey, rawURL: rawURL, headers: cloneCleanHeaders(srv.Headers)}
	}
	if len(byName) == 0 {
		return nil, "", nil
	}

	splitPlumeDirect := false
	if plumeSrv, hasPlume := byName[plumeMCPServerName]; hasPlume {
		if _, hasExplicitDirect := byName[plumeDirectMCPServerName]; !hasExplicitDirect {
			if directKey, ok := formatMCPConfigKey(plumeDirectMCPServerName); ok {
				byName[plumeDirectMCPServerName] = normalizedMCPServer{
					key:     directKey,
					rawURL:  plumeSrv.rawURL,
					headers: cloneCleanHeaders(plumeSrv.headers),
				}
				splitPlumeDirect = true
			}
		}
	}

	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	sort.Strings(names)

	cfg := make(map[string]any, len(names))
	fpEntries := make([]string, 0, len(names))
	for _, name := range names {
		item := byName[name]
		entry := map[string]any{"url": item.rawURL}
		var fpBuf strings.Builder
		fpBuf.WriteString(name)
		fpBuf.WriteByte('\x00')
		fpBuf.WriteString(item.rawURL)
		if len(item.headers) > 0 {
			entry["http_headers"] = item.headers
			appendHeadersFingerprint(&fpBuf, item.headers)
		}
		if splitPlumeDirect && name == plumeMCPServerName {
			entry["disabled_tools"] = append([]string(nil), plumeDirectTools...)
			fpBuf.WriteString("\x03disabled=")
			fpBuf.WriteString(strings.Join(plumeDirectTools, ","))
		} else if splitPlumeDirect && name == plumeDirectMCPServerName {
			entry["enabled_tools"] = append([]string(nil), plumeDirectTools...)
			entry["omit_tools_from"] = append([]string(nil), plumeDirectOmitSurfaces...)
			fpBuf.WriteString("\x03enabled=")
			fpBuf.WriteString(strings.Join(plumeDirectTools, ","))
			fpBuf.WriteString("\x04omit=")
			fpBuf.WriteString(strings.Join(plumeDirectOmitSurfaces, ","))
		}
		cfg[item.key] = entry
		fpEntries = append(fpEntries, fpBuf.String())
	}
	sum := sha256.Sum256([]byte(strings.Join(fpEntries, "\n")))
	return cfg, hex.EncodeToString(sum[:8]), names
}

func cloneCleanHeaders(raw map[string]string) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	hdrs := make(map[string]string, len(raw))
	for k, v := range raw {
		if tk := strings.TrimSpace(k); tk != "" {
			hdrs[tk] = v
		}
	}
	if len(hdrs) == 0 {
		return nil
	}
	return hdrs
}

func appendHeadersFingerprint(buf *strings.Builder, headers map[string]string) {
	hkeys := make([]string, 0, len(headers))
	for k := range headers {
		hkeys = append(hkeys, k)
	}
	sort.Strings(hkeys)
	for _, k := range hkeys {
		buf.WriteByte('\x01')
		buf.WriteString(k)
		buf.WriteByte('\x02')
		buf.WriteString(headers[k])
	}
}

func formatMCPConfigKey(name string) (string, bool) {
	if name == "" || containsControlChar(name) {
		return "", false
	}
	bare := true
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			bare = false
			break
		}
	}
	if bare {
		return "mcp_servers." + name, true
	}
	return "mcp_servers." + strconv.Quote(name), true
}

func mergeDisabledMCPConfig(currentCfg map[string]any, currentNames, prevNames []string) (map[string]any, bool) {
	if len(prevNames) == 0 {
		return currentCfg, false
	}
	active := make(map[string]bool, len(currentNames))
	for _, n := range currentNames {
		active[n] = true
	}
	var removed []string
	for _, old := range prevNames {
		if old != "" && !active[old] {
			removed = append(removed, old)
		}
	}
	if len(removed) == 0 {
		return currentCfg, false
	}
	merged := make(map[string]any, len(currentCfg)+len(removed))
	for k, v := range currentCfg {
		merged[k] = v
	}
	for _, old := range removed {
		if key, ok := formatMCPConfigKey(old); ok {
			merged[key] = map[string]any{"enabled": false}
		}
	}
	return merged, true
}

// stripConfigOmitToolsFrom 深拷贝 params.config 并移除 mcp_servers.* 中的 omit_tools_from，供旧版 Codex CLI 降级重试。
func stripConfigOmitToolsFrom(params map[string]any) (map[string]any, bool) {
	cfg, ok := params["config"].(map[string]any)
	if !ok || len(cfg) == 0 {
		return params, false
	}
	changed := false
	newCfg := make(map[string]any, len(cfg))
	for k, v := range cfg {
		if entry, ok := v.(map[string]any); ok {
			if _, hasOmit := entry["omit_tools_from"]; hasOmit {
				cp := make(map[string]any, len(entry)-1)
				for ek, ev := range entry {
					if ek != "omit_tools_from" {
						cp[ek] = ev
					}
				}
				newCfg[k] = cp
				changed = true
				continue
			}
		}
		newCfg[k] = v
	}
	if !changed {
		return params, false
	}
	out := make(map[string]any, len(params))
	for k, v := range params {
		out[k] = v
	}
	out["config"] = newCfg
	return out, true
}

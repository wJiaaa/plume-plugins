// mcp.go 实现宿主 HTTP MCP 服务器配置向 ACP 会话的确定性透传、零凭据指纹计算与复用判定。
package acpkit

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

// ToHTTPMCPServers 将宿主下发的 EngineMCPServer 切片转换为 ACP 标准 HTTPMCPServer 数组（请求头按键排序）。
func ToHTTPMCPServers(servers []pluginapi.EngineMCPServer) []HTTPMCPServer {
	if len(servers) == 0 {
		return []HTTPMCPServer{}
	}
	out := make([]HTTPMCPServer, 0, len(servers))
	for _, s := range servers {
		name := strings.TrimSpace(s.Name)
		u := strings.TrimSpace(s.URL)
		if name == "" || u == "" {
			continue
		}
		headers := make([]HTTPMCPHeader, 0, len(s.Headers))
		if len(s.Headers) > 0 {
			keys := make([]string, 0, len(s.Headers))
			for k := range s.Headers {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				headers = append(headers, HTTPMCPHeader{Name: k, Value: s.Headers[k]})
			}
		}
		out = append(out, HTTPMCPServer{
			Type:    "http",
			Name:    name,
			URL:     u,
			Headers: headers,
		})
	}
	return out
}

// CollectMCPServerNames 提取非空去重后的 MCP 服务器名列表（常用于 TrustedMCPServers 白名单）。
func CollectMCPServerNames(servers []pluginapi.EngineMCPServer) []string {
	if len(servers) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(servers))
	out := make([]string, 0, len(servers))
	for _, s := range servers {
		name := strings.TrimSpace(s.Name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// CollectMCPServerKeys 返回排序去重后的 MCP 服务器标识列表（仅 name\x00url，绝不含任何请求头或认证令牌）。
func CollectMCPServerKeys(servers []pluginapi.EngineMCPServer) []string {
	if len(servers) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(servers))
	entries := make([]string, 0, len(servers))
	for _, s := range servers {
		name := strings.TrimSpace(s.Name)
		u := strings.TrimSpace(s.URL)
		if name == "" || u == "" {
			continue
		}
		key := name + "\x00" + u
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		entries = append(entries, key)
	}
	if len(entries) == 0 {
		return nil
	}
	sort.Strings(entries)
	return entries
}

// ComputeMCPFingerprint 仅对排序后的 name + url 取 SHA-256 前 8 字节摘要，绝不持久化任何请求头或令牌。
func ComputeMCPFingerprint(servers []pluginapi.EngineMCPServer) string {
	entries := CollectMCPServerKeys(servers)
	if len(entries) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join(entries, "\n")))
	return hex.EncodeToString(sum[:8])
}

// CanReuseMCPServers 判定既有持久化会话是否可复用当前 MCP 配置：
// 仅当先前绑定的 MCP 被移除或改 URL 时拒绝复用，纯新增 MCP 允许继续复用上下文。
func CanReuseMCPServers(prevKeys []string, prevFP string, curKeys []string, curFP string) bool {
	if len(prevKeys) > 0 {
		curSet := make(map[string]struct{}, len(curKeys))
		for _, k := range curKeys {
			curSet[k] = struct{}{}
		}
		for _, prev := range prevKeys {
			if _, ok := curSet[prev]; !ok {
				return false
			}
		}
		return true
	}
	return prevFP == "" || prevFP == curFP
}

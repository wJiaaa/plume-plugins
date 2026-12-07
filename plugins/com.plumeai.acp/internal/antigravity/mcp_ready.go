// mcp_ready.go 在新拉起的 agy 进程发出首条 prompt 前短暂等待全局 mcp_config.json 服务器就绪，
// 避免异步初始化未完成导致首轮对话缺失用户全局 MCP 工具（无配置或 0 字节时零等待立即返回）。
package antigravity

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultMCPReadyMaxWait = 5 * time.Second
	mcpReadyPollInterval   = 100 * time.Millisecond
	maxMCPConfigBytes      = 256 * 1024
	maxTrackedMCPServers   = 32
)

// WaitForGlobalMCPReady 若 <geminiDir>/config/mcp_config.json 含非空 mcpServers，
// 在 maxWait 上限内按 100ms 轮询各服务器状态标记文件 mtime >= spawnedAt，随时响应 ctx 取消。
func WaitForGlobalMCPReady(ctx context.Context, geminiDir string, spawnedAt time.Time, maxWait time.Duration) bool {
	names := loadConfiguredGlobalMCPNames(geminiDir)
	if len(names) == 0 {
		return true
	}
	if maxWait <= 0 {
		maxWait = defaultMCPReadyMaxWait
	}
	if allGlobalMCPServersReady(geminiDir, names, spawnedAt) {
		return true
	}
	deadline := time.NewTimer(maxWait)
	defer deadline.Stop()
	ticker := time.NewTicker(mcpReadyPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return false
		case <-deadline.C:
			return false
		case <-ticker.C:
			if allGlobalMCPServersReady(geminiDir, names, spawnedAt) {
				return true
			}
		}
	}
}

func loadConfiguredGlobalMCPNames(geminiDir string) []string {
	dir := strings.TrimSpace(geminiDir)
	if dir == "" {
		return nil
	}
	cfgPath := filepath.Join(dir, "config", "mcp_config.json")
	info, err := os.Lstat(cfgPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxMCPConfigBytes {
		return nil
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil || len(raw) == 0 {
		return nil
	}
	var parsed struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if json.Unmarshal(raw, &parsed) != nil || len(parsed.MCPServers) == 0 {
		return nil
	}
	names := make([]string, 0, min(len(parsed.MCPServers), maxTrackedMCPServers))
	for name := range parsed.MCPServers {
		clean := strings.TrimSpace(name)
		if clean == "" || strings.ContainsAny(clean, `/\`) || clean == "." || clean == ".." {
			continue
		}
		names = append(names, clean)
		if len(names) >= maxTrackedMCPServers {
			break
		}
	}
	return names
}

func allGlobalMCPServersReady(geminiDir string, names []string, spawnedAt time.Time) bool {
	// 放宽 1 秒文件系统时间戳粒度（HFS+/FAT 等粗粒度 mtime）。
	cutoff := spawnedAt.Add(-time.Second)
	for _, name := range names {
		ready := false
		for _, appDir := range []string{"antigravity-cli", "antigravity-acp"} {
			st, err := os.Stat(filepath.Join(geminiDir, appDir, "mcp", name))
			if err == nil && !st.ModTime().Before(cutoff) {
				ready = true
				break
			}
		}
		if !ready {
			return false
		}
	}
	return true
}

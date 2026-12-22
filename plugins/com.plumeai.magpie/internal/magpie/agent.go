// agent.go 负责写出供 Magpie 加载的 Agent 插件文件夹（<dataDir>/plume/）并预建 0600 权限的 credentials.json 与 skills/ 目录。
package magpie

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	// PluginID 是本市场插件在 Plume v2 插件生态中的唯一标识。
	PluginID = "com.plumeai.magpie"
	// PluginVersion 是当前插件发布版本（必须与 manifest.json 的 version 字段严格一致）。
	PluginVersion = "0.1.1"

	// ProviderID 是插件向 Plume 暴露的模型供应商标识及默认模型引用前缀。
	ProviderID  = "magpie"
	ModelPrefix = ProviderID + "/"
	// SourceLabel 是连接器页展示的外部托管 MCP 来源标签。
	SourceLabel = "Magpie"

	// EnvPluginDataDir 是宿主注入给外部插件子进程的数据目录环境变量名。
	EnvPluginDataDir = "PLUME_PLUGIN_DATA_DIR"

	// SettingsSurfaceID 与 manifest.json 中 native_settings 槽位 id 保持一致。
	SettingsSurfaceID = "magpie-settings"

	AgentDirName              = "plume"
	CredentialsFileName       = "credentials.json"
	DefaultModelStateFileName = "default-model.json"
	InstructionsFileName      = "AGENTS.md"
	MCPFileName               = "mcp.json"
	SkillsDirName             = "skills"
)

// AgentDir 返回应添加到 Magpie「设置 → 插件」的 Agent 插件文件夹路径。
func AgentDir(dataDir string) string {
	return filepath.Join(dataDir, AgentDirName)
}

// CredentialsPath 返回 Magpie 写入网关与默认模型的 credentials.json 路径。
func CredentialsPath(dataDir string) string {
	return filepath.Join(dataDir, CredentialsFileName)
}

// DefaultModelStatePath 返回本插件追踪默认模型接管与恢复记录的状态文件路径。
func DefaultModelStatePath(dataDir string) string {
	return filepath.Join(dataDir, DefaultModelStateFileName)
}

// InstructionsPath 返回 Magpie 分发全局指令的 AGENTS.md 路径。
func InstructionsPath(dataDir string) string {
	return filepath.Join(dataDir, InstructionsFileName)
}

// MCPConfigPath 返回 Magpie 分发 MCP 服务的 mcp.json 路径。
func MCPConfigPath(dataDir string) string {
	return filepath.Join(dataDir, MCPFileName)
}

// SkillsDir 返回 Magpie 分发技能并由 Plume 自动只读扫描的插件数据目录 skills/ 路径。
func SkillsDir(dataDir string) string {
	return filepath.Join(dataDir, SkillsDirName)
}

// SetupAgent 确保数据目录、0600 权限的 credentials.json、skills/ 目录以及最新 Agent 插件文件就绪。
// 内容未变化的 Agent 插件文件不会重写，避免惊动 Magpie 文件监听。
func SetupAgent(dataDir, home string) (string, error) {
	cleanData := strings.TrimSpace(dataDir)
	if cleanData == "" {
		return "", errors.New("plugin data dir is empty")
	}
	if err := os.MkdirAll(cleanData, 0o700); err != nil {
		return "", fmt.Errorf("create data dir: %w", err)
	}
	if err := os.MkdirAll(SkillsDir(cleanData), 0o700); err != nil {
		return "", fmt.Errorf("create skills dir: %w", err)
	}
	if err := ensureCredentialsFile(CredentialsPath(cleanData)); err != nil {
		return "", err
	}

	agentDir := AgentDir(cleanData)
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		return "", fmt.Errorf("create agent dir: %w", err)
	}

	files, err := AgentFiles(cleanData, home)
	if err != nil {
		return "", err
	}
	for name, content := range files {
		target := filepath.Join(agentDir, name)
		if existing, rerr := os.ReadFile(target); rerr == nil && bytes.Equal(existing, []byte(content)) {
			continue
		}
		if err := atomicWriteFile(target, []byte(content), 0o644); err != nil {
			return "", fmt.Errorf("write agent file %s: %w", name, err)
		}
	}
	return agentDir, nil
}

// AgentFiles 生成 Magpie Agent 插件文件夹所需的全部文件内容（文件名 -> 内容）。
func AgentFiles(dataDir, home string) (map[string]string, error) {
	dirDisplay := tildePath(dataDir, home)
	credDisplay := tildePath(CredentialsPath(dataDir), home)
	instDisplay := tildePath(InstructionsPath(dataDir), home)
	mcpDisplay := tildePath(MCPConfigPath(dataDir), home)
	skillsDisplay := tildePath(SkillsDir(dataDir), home)

	type librarySpec struct {
		Instructions string `json:"instructions"`
		MCP          string `json:"mcp"`
		MCPFormat    string `json:"mcpFormat"`
		Skills       string `json:"skills"`
	}
	type agentSpec struct {
		ID      string      `json:"id"`
		Name    string      `json:"name"`
		Icon    string      `json:"icon"`
		Dir     string      `json:"dir"`
		Config  string      `json:"config"`
		Model   string      `json:"model"`
		Prefix  string      `json:"prefix"`
		Library librarySpec `json:"library"`
		Notice  string      `json:"notice"`
	}

	spec := agentSpec{
		ID:     "plume",
		Name:   "Plume",
		Icon:   agentIcon,
		Dir:    dirDisplay,
		Config: credDisplay,
		Model:  "defaultModel",
		Prefix: ModelPrefix,
		Library: librarySpec{
			Instructions: instDisplay,
			MCP:          mcpDisplay,
			MCPFormat:    "claude",
			Skills:       skillsDisplay,
		},
		Notice: "Plume uses the new model from its next turn.",
	}
	agentJSON, err := json.MarshalIndent(spec, "", "\t")
	if err != nil {
		return nil, fmt.Errorf("marshal agent spec: %w", err)
	}

	script := strings.Join([]string{
		"// Written by the Plume plugin com.plumeai.magpie each time it starts; edits here are overwritten.",
		"// Plume as a Magpie agent: pick one of Magpie's models for it on the Agents page.",
		"",
		"export const agent = " + string(agentJSON) + ";",
		"",
		"export function connect({ gateway, models }) {",
		"\treturn {",
		"\t\t\"magpie.baseUrl\": gateway.url,",
		"\t\t\"magpie.apiKey\": gateway.key,",
		"\t\t\"magpie.models\": models,",
		"\t};",
		"}",
		"",
	}, "\n")

	type magpieEntry struct {
		Agent string `json:"agent"`
	}
	type pkgManifest struct {
		Name        string      `json:"name"`
		Version     string      `json:"version"`
		Private     bool        `json:"private"`
		Description string      `json:"description"`
		Type        string      `json:"type"`
		Files       []string    `json:"files"`
		Keywords    []string    `json:"keywords"`
		Magpie      magpieEntry `json:"magpie"`
	}
	manifestRaw, err := json.MarshalIndent(pkgManifest{
		Name:        "@magpie-community/agent-plume",
		Version:     PluginVersion,
		Private:     true,
		Description: "Plume as a magpie agent: pick one of magpie's models for it on the Agents page",
		Type:        "module",
		Files:       []string{"plume.agent.js", "README.md"},
		Keywords:    []string{"magpie", "magpie-agent", "plume"},
		Magpie:      magpieEntry{Agent: "./plume.agent.js"},
	}, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal agent package.json: %w", err)
	}

	readme := strings.Join([]string{
		"# Plume",
		"",
		"Plume as a Magpie agent: pick one of Magpie's models for Plume on the Agents page, and Plume's next turn goes through Magpie's gateway.",
		"Choose Plume in Magpie's library to hand it skills, global instructions and MCP servers.",
		"",
		"The Magpie plugin in Plume's marketplace (`com.plumeai.magpie`) writes this folder each time it starts and keeps it up to date; edits here are overwritten.",
		"Add this folder in Magpie under Settings -> Plugins.",
		"",
		"Where Magpie writes:",
		"",
		"- Gateway and default model: `" + spec.Config + "`",
		"- Global instructions: `" + spec.Library.Instructions + "`",
		"- MCP servers: `" + spec.Library.MCP + "`",
		"- Skills: `" + spec.Library.Skills + "`",
		"",
	}, "\n")

	return map[string]string{
		"package.json":   string(manifestRaw) + "\n",
		"plume.agent.js": script,
		"README.md":      readme,
	}, nil
}

func ensureCredentialsFile(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		_, werr := f.WriteString("{}\n")
		cerr := f.Close()
		if werr != nil {
			return fmt.Errorf("initialize credentials.json: %w", werr)
		}
		if cerr != nil {
			return fmt.Errorf("close credentials.json: %w", cerr)
		}
		return nil
	}
	if !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("create credentials.json: %w", err)
	}
	if runtime.GOOS != "windows" {
		if info, lerr := os.Lstat(path); lerr == nil && info.Mode().IsRegular() && info.Mode().Perm() != 0o600 {
			if cerr := os.Chmod(path, 0o600); cerr != nil {
				return fmt.Errorf("tighten credentials.json permissions: %w", cerr)
			}
		}
	}
	return nil
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".magpie-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = os.Remove(tmpPath)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		if runtime.GOOS == "windows" {
			_ = os.Remove(path)
			if rerr := os.Rename(tmpPath, path); rerr == nil {
				return nil
			}
		}
		cleanup()
		return err
	}
	return nil
}

// tildePath 将家目录前缀压缩为 ~/...，在跨平台场景下统一输出正斜杠路径。
func tildePath(target, home string) string {
	cleanTarget := filepath.Clean(target)
	if strings.TrimSpace(home) == "" {
		return filepath.ToSlash(cleanTarget)
	}
	cleanHome := filepath.Clean(home)
	if cleanTarget == cleanHome {
		return "~"
	}
	rel, err := filepath.Rel(cleanHome, cleanTarget)
	if err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "~/" + filepath.ToSlash(rel)
	}
	return filepath.ToSlash(cleanTarget)
}

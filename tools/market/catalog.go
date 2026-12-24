// catalog.go 定义源清单 catalog.json、skills/connectors 元数据读取以及发版产物 registry-v2.json 结构。
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	registryVersionV2 = 2
	protocolVersionV2 = 2
	defaultSDKVersion = "2.12.0"
	maxIconBytes      = 256 * 1024
)

var (
	allNativeTargets = []string{
		"darwin-arm64",
		"darwin-amd64",
		"linux-amd64",
		"linux-arm64",
		"windows-amd64",
		"windows-arm64",
	}
	groupDirs = map[string]string{
		"plugins":    "plugin",
		"skills":     "skill",
		"connectors": "connector",
	}
	kindToGroup = map[string]string{
		"plugin":    "plugins",
		"skill":     "skills",
		"connector": "connectors",
	}
	safeEntryIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	semverRe      = regexp.MustCompile(`^\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)
)

// SourceCatalog 对应仓库根目录的 catalog.json 收录清单。
type SourceCatalog struct {
	RegistryVersion int           `json:"registryVersion"`
	Name            string        `json:"name"`
	Description     string        `json:"description"`
	Owner           CatalogOwner  `json:"owner"`
	Entries         []SourceEntry `json:"entries"`
}

// CatalogOwner 描述市场仓库维护者元信息。
type CatalogOwner struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// SourceEntry 描述 catalog.json 中的一条收录声明与可选市场展示元数据。
type SourceEntry struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"`
	Source   string   `json:"source"`
	Author   string   `json:"author,omitempty"`
	Category string   `json:"category,omitempty"`
	Keywords []string `json:"keywords,omitempty"`
	Homepage string   `json:"homepage,omitempty"`
	License  string   `json:"license,omitempty"`
	Prompts  []string `json:"prompts,omitempty"`
}

// ContentMeta 承载 skills/ 或 connectors/ 目录下 market.json 或 package.json 的展示元数据。
type ContentMeta struct {
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Description string   `json:"description"`
	Author      string   `json:"author"`
	Homepage    string   `json:"homepage"`
	License     string   `json:"license"`
	Keywords    []string `json:"keywords"`
	Plume       struct {
		Kind          string   `json:"kind"`
		DisplayName   string   `json:"displayName"`
		Category      string   `json:"category"`
		DefaultPrompt []string `json:"defaultPrompt"`
		Prompts       []string `json:"prompts"`
		Upstream      *struct {
			Repo   string `json:"repo"`
			Commit string `json:"commit"`
			Path   string `json:"path"`
		} `json:"upstream"`
	} `json:"plume"`
}

// RegistryV2 对应发布到 GitHub Pages 的 registry-v2.json。
type RegistryV2 struct {
	RegistryVersion int               `json:"registryVersion"`
	Name            string            `json:"name,omitempty"`
	Description     string            `json:"description,omitempty"`
	Owner           *CatalogOwner     `json:"owner,omitempty"`
	Entries         []RegistryV2Entry `json:"entries"`
}

// RegistryV2Build 描述单个目标平台（或 "any"）的归档产物校验信息。
type RegistryV2Build struct {
	Path        string `json:"path"`
	SHA256      string `json:"sha256"`
	Size        int64  `json:"size"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

// RegistryV2Entry 对应 Plume internal/core/commands/market 消费的 v2 条目结构。
type RegistryV2Entry struct {
	ID              string                     `json:"id"`
	Kind            string                     `json:"kind"`
	Name            string                     `json:"name"`
	DisplayName     string                     `json:"displayName,omitempty"`
	Description     string                     `json:"description"`
	Version         string                     `json:"version"`
	Author          string                     `json:"author,omitempty"`
	Category        string                     `json:"category,omitempty"`
	Keywords        []string                   `json:"keywords,omitempty"`
	Homepage        string                     `json:"homepage,omitempty"`
	License         string                     `json:"license,omitempty"`
	Prompts         []string                   `json:"prompts,omitempty"`
	SkillsCount     int                        `json:"skillsCount,omitempty"`
	Runtime         string                     `json:"runtime,omitempty"`
	ProtocolVersion int                        `json:"protocolVersion,omitempty"`
	Permissions     []string                   `json:"permissions,omitempty"`
	Icon            string                     `json:"icon,omitempty"`
	Readme          string                     `json:"readme,omitempty"`
	Builds          map[string]RegistryV2Build `json:"builds"`
}

func loadSourceCatalog(root string) (SourceCatalog, error) {
	raw, err := os.ReadFile(filepath.Join(root, "catalog.json"))
	if err != nil {
		return SourceCatalog{}, fmt.Errorf("读取 catalog.json 失败：%w", err)
	}
	var cat SourceCatalog
	if err := json.Unmarshal(raw, &cat); err != nil {
		return SourceCatalog{}, fmt.Errorf("解析 catalog.json 失败：%w", err)
	}
	if cat.RegistryVersion != registryVersionV2 {
		return SourceCatalog{}, fmt.Errorf("catalog.json registryVersion 必须为 %d（实际 %d）", registryVersionV2, cat.RegistryVersion)
	}
	if cat.Entries == nil {
		return SourceCatalog{}, fmt.Errorf("catalog.json 缺少 entries 数组")
	}
	return cat, nil
}

func loadContentMeta(dir string) (ContentMeta, string, error) {
	for _, fname := range []string{"market.json", "package.json"} {
		p := filepath.Join(dir, fname)
		raw, err := os.ReadFile(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return ContentMeta{}, "", err
		}
		var meta ContentMeta
		if err := json.Unmarshal(raw, &meta); err != nil {
			return ContentMeta{}, fname, fmt.Errorf("解析 %s 失败：%w", fname, err)
		}
		return meta, fname, nil
	}
	return ContentMeta{}, "", fmt.Errorf("缺少 market.json 或 package.json")
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func firstNonEmptySlice(slices ...[]string) []string {
	for _, s := range slices {
		out := make([]string, 0, len(s))
		for _, item := range s {
			if t := strings.TrimSpace(item); t != "" {
				out = append(out, t)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

func countSkillDirs(entryDir string) int {
	skillsRoot := filepath.Join(entryDir, "skills")
	ents, err := os.ReadDir(skillsRoot)
	if err != nil {
		return 0
	}
	n := 0
	for _, de := range ents {
		if !de.IsDir() || strings.HasPrefix(de.Name(), ".") {
			continue
		}
		if st, err := os.Stat(filepath.Join(skillsRoot, de.Name(), "SKILL.md")); err == nil && !st.IsDir() {
			n++
		}
	}
	return n
}

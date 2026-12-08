// validate.go 校验 catalog.json、全部 v2 插件清单/依赖/i18n、技能合集、连接器与 PNG 图标规范。
package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

var pngSig = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

func cmdValidate(args []string) error {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	rootFlag := fs.String("root", "", "市场仓库根目录")
	strictI18n := fs.Bool("strict-i18n", false, "将源码中的硬编码中文视为硬失败（默认仅告警，与 plume-plugin check 一致）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	root, err := resolveRepoRoot(*rootFlag)
	if err != nil {
		return err
	}
	problems, warnings, count, err := validateRepository(root, *strictI18n)
	if err != nil {
		return err
	}
	for _, w := range warnings {
		fmt.Printf("WARN %s\n", w)
	}
	if len(problems) > 0 {
		var b strings.Builder
		fmt.Fprintf(&b, "市场校验发现 %d 处问题：\n", len(problems))
		for _, p := range problems {
			fmt.Fprintf(&b, "  - %s\n", p)
		}
		return errors.New(strings.TrimRight(b.String(), "\n"))
	}
	fmt.Printf("OK  市场校验通过（共 %d 个条目）\n", count)
	return nil
}

func validateRepository(root string, strictI18n bool) ([]string, []string, int, error) {
	cat, err := loadSourceCatalog(root)
	if err != nil {
		return nil, nil, 0, err
	}
	var problems []string
	var warnings []string
	report := func(where, msg string) {
		problems = append(problems, fmt.Sprintf("%s：%s", where, msg))
	}
	warn := func(where, msg string) {
		warnings = append(warnings, fmt.Sprintf("%s：%s", where, msg))
	}

	seenID := make(map[string]bool, len(cat.Entries))
	listed := make(map[string]bool, len(cat.Entries))

	for _, e := range cat.Entries {
		id := strings.TrimSpace(e.ID)
		kind := strings.TrimSpace(e.Kind)
		source := strings.TrimSpace(e.Source)
		if !safeEntryIDRe.MatchString(id) {
			report("catalog.json", fmt.Sprintf("非法条目 id %q", id))
			continue
		}
		if seenID[id] {
			report("catalog.json", fmt.Sprintf("条目 %q 重复登记", id))
			continue
		}
		seenID[id] = true

		grp, ok := kindToGroup[kind]
		if !ok {
			report("catalog.json", fmt.Sprintf("%s 的 kind %q 非法（仅允许 plugin/skill/connector）", id, kind))
			continue
		}
		wantSource := fmt.Sprintf("./%s/%s", grp, id)
		if source != wantSource {
			report("catalog.json", fmt.Sprintf("%s 的 source 必须为 %s（当前为 %q）", id, wantSource, source))
			continue
		}
		listed[grp+"/"+id] = true
		entryDir := filepath.Join(root, grp, id)
		st, err := os.Stat(entryDir)
		if err != nil || !st.IsDir() {
			report(grp+"/"+id, "目录不存在")
			continue
		}

		switch kind {
		case "plugin":
			validatePluginEntry(entryDir, id, strictI18n, report, warn)
		case "skill":
			validateSkillEntry(entryDir, id, report)
		case "connector":
			validateConnectorEntry(entryDir, id, report)
		}
	}

	// 检查各分组目录内是否存在未登记的目录。
	for grp := range groupDirs {
		ents, err := os.ReadDir(filepath.Join(root, grp))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, nil, 0, err
		}
		names := make([]string, 0, len(ents))
		for _, de := range ents {
			if de.IsDir() && !strings.HasPrefix(de.Name(), ".") {
				names = append(names, de.Name())
			}
		}
		sort.Strings(names)
		for _, name := range names {
			key := grp + "/" + name
			if !listed[key] {
				report(key, "目录未在 catalog.json 中登记")
			}
		}
	}

	// 校验仓库根禁止提交 go.work，且 tools/market 与 pkg 模块均不含本地 replace。
	if fileExists(filepath.Join(root, "go.work")) {
		report("go.work", "仓库禁止提交 go.work（所有 Go 命令必须显式使用 GOWORK=off）")
	}
	if marketMod := filepath.Join(root, "tools", "market", "go.mod"); fileExists(marketMod) {
		if err := checkNoLocalReplace(marketMod); err != nil {
			report("tools/market", err.Error())
		}
	}
	validateSharedPkgModule(root, strictI18n, report, warn)

	return problems, warnings, len(cat.Entries), nil
}

func validateSharedPkgModule(root string, strictI18n bool, report, warn func(where, msg string)) {
	pkgDir := filepath.Join(root, "pkg")
	pkgMod := filepath.Join(pkgDir, "go.mod")
	if !fileExists(pkgMod) {
		return
	}
	if err := checkNoLocalReplace(pkgMod); err != nil {
		report("pkg", err.Error())
	}
	if violations, err := checkPluginI18n(pkgDir); err != nil {
		report("pkg", fmt.Sprintf("i18n 扫描失败：%v", err))
	} else if len(violations) > 0 {
		emit := warn
		if strictI18n {
			emit = report
		}
		emit("pkg", fmt.Sprintf("发现 %d 处未走词表的硬编码中文（例如 %s:%d: %q；传 --strict-i18n 可设为硬门禁）",
			len(violations), violations[0].File, violations[0].Line, violations[0].Snippet))
	}
}

func validatePluginEntry(dir, expectedID string, strictI18n bool, report, warn func(where, msg string)) {
	where := "plugins/" + expectedID
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		report(where, "缺少 manifest.json")
		return
	}
	m, err := pluginapi.ParseManifest(raw)
	if err != nil {
		report(where, fmt.Sprintf("manifest.json 校验失败：%v", err))
		return
	}
	if m.ID != expectedID {
		report(where, fmt.Sprintf("manifest.id (%q) 与目录名 (%q) 不一致", m.ID, expectedID))
	}
	if !semverRe.MatchString(m.Version) {
		report(where, fmt.Sprintf("manifest.version (%q) 非有效 SemVer", m.Version))
	}
	if strings.TrimSpace(m.DisplayName) == "" {
		report(where, "manifest.displayName 不能为空")
	}
	if strings.TrimSpace(m.Description) == "" {
		report(where, "manifest.description 不能为空")
	}
	if !fileExists(filepath.Join(dir, "README.md")) {
		report(where, "缺少 README.md")
	}
	if fileExists(filepath.Join(dir, "icon.png")) {
		if err := validateSquarePNG(filepath.Join(dir, "icon.png")); err != nil {
			report(where, err.Error())
		}
	}

	switch m.Runtime {
	case pluginapi.RuntimeNativeBin:
		goModPath := filepath.Join(dir, "go.mod")
		if !fileExists(goModPath) {
			report(where, "native-bin Go 插件缺少 go.mod")
		} else if err := checkNoLocalReplace(goModPath); err != nil {
			report(where, err.Error())
		}
	case pluginapi.RuntimeNode:
		if !fileExists(filepath.Join(dir, "dist", "index.mjs")) && !fileExists(filepath.Join(dir, "package.json")) {
			report(where, "node 插件缺少 package.json 或 dist/index.mjs")
		}
	default:
		report(where, fmt.Sprintf("不支持的 runtime %q", m.Runtime))
	}

	if violations, err := checkPluginI18n(dir); err != nil {
		report(where, fmt.Sprintf("i18n 扫描失败：%v", err))
	} else if len(violations) > 0 {
		emit := warn
		if strictI18n {
			emit = report
		}
		emit(where, fmt.Sprintf("发现 %d 处未走词表的硬编码中文（例如 %s:%d: %q；传 --strict-i18n 可设为硬门禁）",
			len(violations), violations[0].File, violations[0].Line, violations[0].Snippet))
	}
}

func validateSkillEntry(dir, id string, report func(where, msg string)) {
	where := "skills/" + id
	meta, fname, err := loadContentMeta(dir)
	if err != nil {
		report(where, err.Error())
		return
	}
	validateCommonContentMeta(where, dir, "skill", meta, fname, report)
	if countSkillDirs(dir) == 0 {
		report(where, "skills/ 目录下缺少含 SKILL.md 的技能子目录")
	}
	if meta.Plume.Upstream != nil && !fileExists(filepath.Join(dir, "LICENSE")) {
		report(where, "声明了 plume.upstream 的技能合集必须附带 LICENSE")
	}
}

func validateConnectorEntry(dir, id string, report func(where, msg string)) {
	where := "connectors/" + id
	meta, fname, err := loadContentMeta(dir)
	if err != nil {
		report(where, err.Error())
		return
	}
	validateCommonContentMeta(where, dir, "connector", meta, fname, report)
	raw, err := os.ReadFile(filepath.Join(dir, ".mcp.json"))
	if err != nil {
		report(where, "缺少 .mcp.json")
		return
	}
	var doc struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc.MCPServers) == 0 {
		report(where, ".mcp.json 缺少有效的 mcpServers 定义")
	}
}

func validateCommonContentMeta(where, dir, wantKind string, meta ContentMeta, fname string, report func(where, msg string)) {
	if !semverRe.MatchString(strings.TrimSpace(meta.Version)) {
		report(where, fmt.Sprintf("%s 中 version (%q) 非有效 SemVer", fname, meta.Version))
	}
	if strings.TrimSpace(meta.Description) == "" {
		report(where, fmt.Sprintf("%s 缺少 description", fname))
	}
	if strings.TrimSpace(meta.Plume.DisplayName) == "" {
		report(where, fmt.Sprintf("%s 缺少 plume.displayName", fname))
	}
	if strings.TrimSpace(meta.Plume.Kind) != wantKind {
		report(where, fmt.Sprintf("%s 中 plume.kind 应为 %q（当前 %q）", fname, wantKind, meta.Plume.Kind))
	}
	if !fileExists(filepath.Join(dir, "README.md")) {
		report(where, "缺少 README.md")
	}
	if !fileExists(filepath.Join(dir, "icon.png")) {
		report(where, "缺少 icon.png")
	} else if err := validateSquarePNG(filepath.Join(dir, "icon.png")); err != nil {
		report(where, err.Error())
	}
	if dirExists(filepath.Join(dir, "src")) {
		report(where, "内容型条目不应包含 src/ 目录")
	}
}

func validateSquarePNG(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("读取 icon.png 失败：%w", err)
	}
	if len(raw) > maxIconBytes {
		return fmt.Errorf("icon.png 超过 %d 字节上限（实际 %d）", maxIconBytes, len(raw))
	}
	if len(raw) < 24 || !bytes.Equal(raw[:8], pngSig) || string(raw[12:16]) != "IHDR" {
		return errors.New("icon.png 不是有效的 PNG 文件")
	}
	w := binary.BigEndian.Uint32(raw[16:20])
	h := binary.BigEndian.Uint32(raw[20:24])
	if w == 0 || w != h {
		return fmt.Errorf("icon.png 必须为正方形（实际 %dx%d）", w, h)
	}
	return nil
}

func checkNoLocalReplace(goModPath string) error {
	f, err := os.Open(goModPath)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	inReplaceBlock := false
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if idx := strings.Index(line, "//"); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "replace (") || line == "replace(" {
			inReplaceBlock = true
			continue
		}
		if inReplaceBlock && line == ")" {
			inReplaceBlock = false
			continue
		}
		if strings.HasPrefix(line, "replace ") || inReplaceBlock {
			if strings.Contains(line, "=>") {
				rhs := strings.TrimSpace(strings.SplitN(line, "=>", 2)[1])
				if strings.HasPrefix(rhs, ".") || strings.HasPrefix(rhs, "/") || strings.Contains(rhs, "\\") {
					return fmt.Errorf("go.mod 禁止包含本地路径 replace：%s", line)
				}
			}
		}
	}
	return sc.Err()
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

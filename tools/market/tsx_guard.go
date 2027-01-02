// tsx_guard.go 实现外部 TSX 插件模块的静态安全扫描与 uiAssets 磁盘完整性、覆盖率及引用可达性校验，
// 与 Plume 宿主 internal/plugin/host/trust/verify_tsx.go 保持同构拦截规则。
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const maxTSXScriptFileBytes int64 = 4 * 1024 * 1024

var errForbiddenTSXAPI = errors.New("tsx module imports forbidden host API")

// forbiddenMyGoUIImports 覆盖宿主 verify_tsx.go 全部禁导原语与高危系统桥接符号，
// 防止外部 TSX 绕过 PlumeHost 能力网关直接访问宿主机原语。
var forbiddenMyGoUIImports = map[string]struct{}{
	"clipboard":          {},
	"openURL":            {},
	"openPath":           {},
	"revealInFinder":     {},
	"setTheme":           {},
	"notify":             {},
	"sendNotification":   {},
	"onShortcut":         {},
	"registerShortcut":   {},
	"unregisterShortcut": {},
	"useWindow":          {},
	"toast":              {},
	"toastAction":        {},
	"Link":               {},
	"Dialog":             {},
	"Overlay":            {},
}

// forbiddenIntrinsicJSXTags 拦截宿主 verify_tsx.go 禁用的小写内置高危标签与网页嵌入标签。
var forbiddenIntrinsicJSXTags = map[string]struct{}{
	"a":        {},
	"link":     {},
	"dialog":   {},
	"overlay":  {},
	"webview":  {},
	"iframe":   {},
	"frame":    {},
	"frameset": {},
	"object":   {},
	"embed":    {},
	"applet":   {},
	"script":   {},
	"portal":   {},
}

func isTSXScriptAsset(relPath string) bool {
	switch strings.ToLower(path.Ext(strings.TrimSpace(relPath))) {
	case ".tsx", ".ts", ".jsx", ".js", ".mjs", ".cjs":
		return true
	default:
		return false
	}
}

func isTypeScriptAsset(relPath string) bool {
	switch strings.ToLower(path.Ext(strings.TrimSpace(relPath))) {
	case ".tsx", ".ts":
		return true
	default:
		return false
	}
}

// validatePluginUIAssets 核验插件 uiAssets 磁盘存在性、真实大小与 SHA-256、TSX 静态安全规则，
// 以及 ui/ 目录下的源文件遗漏与孤立死资产。
func validatePluginUIAssets(pluginDir string, m pluginapi.Manifest) []string {
	var errs []string
	declared := make(map[string]pluginapi.AssetDigest, len(m.UIAssets))
	scriptSources := make(map[string]string)

	for _, asset := range m.UIAssets {
		declared[asset.Path] = asset
		if !pluginapi.IsSafeRelativePath(asset.Path) || !strings.HasPrefix(asset.Path, "ui/") {
			errs = append(errs, fmt.Sprintf("uiAsset 路径非法：%q", asset.Path))
			continue
		}
		fullPath := filepath.Join(pluginDir, filepath.FromSlash(asset.Path))
		info, err := os.Lstat(fullPath)
		if err != nil {
			errs = append(errs, fmt.Sprintf("uiAsset %q 在磁盘上不存在：%v", asset.Path, err))
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			errs = append(errs, fmt.Sprintf("uiAsset %q 必须是普通文件且禁止符号链接", asset.Path))
			continue
		}
		raw, err := os.ReadFile(fullPath)
		if err != nil {
			errs = append(errs, fmt.Sprintf("读取 uiAsset %q 失败：%v", asset.Path, err))
			continue
		}
		sum := sha256.Sum256(raw)
		gotSHA := hex.EncodeToString(sum[:])
		gotSize := int64(len(raw))
		if gotSize != asset.Size || gotSHA != asset.SHA256 {
			errs = append(errs, fmt.Sprintf("uiAsset %q 摘要或大小与磁盘不一致（manifest=%s/%dB，实际=%s/%dB）",
				asset.Path, asset.SHA256, asset.Size, gotSHA, gotSize))
		}
		if isTSXScriptAsset(asset.Path) {
			if gotSize > maxTSXScriptFileBytes {
				errs = append(errs, fmt.Sprintf("uiAsset %q 超过 TSX 单文件 4 MiB 上限（实际 %d 字节）", asset.Path, gotSize))
				continue
			}
			src := string(raw)
			scriptSources[asset.Path] = src
			if err := validateTSXModuleSource(asset.Path, raw); err != nil {
				errs = append(errs, err.Error())
			}
		}
	}

	uiRoot := filepath.Join(pluginDir, "ui")
	if dirExists(uiRoot) {
		var diskUndeclared []string
		walkErr := filepath.WalkDir(uiRoot, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil {
				return werr
			}
			if d.Type()&os.ModeSymlink != 0 {
				rel, _ := filepath.Rel(pluginDir, p)
				errs = append(errs, fmt.Sprintf("ui 目录禁止符号链接：%s", filepath.ToSlash(rel)))
				return nil
			}
			if d.IsDir() || d.Name() == ".DS_Store" {
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			rel, rerr := filepath.Rel(pluginDir, p)
			if rerr != nil {
				return rerr
			}
			relSlash := filepath.ToSlash(rel)
			if isTypeScriptAsset(relSlash) {
				if _, ok := declared[relSlash]; !ok {
					diskUndeclared = append(diskUndeclared, relSlash)
				}
			}
			return nil
		})
		if walkErr != nil {
			errs = append(errs, fmt.Sprintf("扫描 ui 目录失败：%v", walkErr))
		}
		sort.Strings(diskUndeclared)
		for _, rel := range diskUndeclared {
			errs = append(errs, fmt.Sprintf("ui 目录存在未在 manifest.uiAssets 中声明的源文件：%s", rel))
		}
	}

	if len(scriptSources) > 0 {
		errs = append(errs, checkScriptReachability(m, declared, scriptSources)...)
	}
	return errs
}

func checkScriptReachability(m pluginapi.Manifest, declared map[string]pluginapi.AssetDigest, scriptSources map[string]string) []string {
	hasHTMLRoot := false
	visited := make(map[string]bool, len(scriptSources))
	var queue []string
	for _, slot := range m.UISlots {
		entry := strings.TrimSpace(slot.Entry)
		if entry == "" {
			continue
		}
		if strings.HasSuffix(strings.ToLower(entry), ".html") {
			hasHTMLRoot = true
			continue
		}
		if _, ok := scriptSources[entry]; ok && !visited[entry] {
			visited[entry] = true
			queue = append(queue, entry)
		}
	}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		src := scriptSources[cur]
		for _, spec := range extractRelativeModuleImports(src) {
			if target, ok := resolveRelativeUIAsset(cur, spec, declared); ok {
				if !visited[target] {
					visited[target] = true
					if _, isScript := scriptSources[target]; isScript {
						queue = append(queue, target)
					}
				}
			}
		}
	}

	var orphans []string
	for rel := range scriptSources {
		if hasHTMLRoot && !isTypeScriptAsset(rel) {
			continue
		}
		if !visited[rel] {
			orphans = append(orphans, rel)
		}
	}
	sort.Strings(orphans)
	var errs []string
	for _, rel := range orphans {
		errs = append(errs, fmt.Sprintf("uiAsset %q 未被任何 uiSlots[].entry 直接或间接引用（孤立死资产）", rel))
	}
	return errs
}

func resolveRelativeUIAsset(fromRel, spec string, declared map[string]pluginapi.AssetDigest) (string, bool) {
	if !strings.HasPrefix(spec, "./") && !strings.HasPrefix(spec, "../") {
		return "", false
	}
	base := path.Clean(path.Join(path.Dir(fromRel), spec))
	candidates := []string{
		base,
		base + ".tsx",
		base + ".ts",
		base + ".jsx",
		base + ".js",
		base + ".mjs",
		base + ".cjs",
		base + "/index.tsx",
		base + "/index.ts",
		base + "/index.jsx",
		base + "/index.js",
	}
	for _, cand := range candidates {
		if _, ok := declared[cand]; ok {
			return cand, true
		}
	}
	return "", false
}

// extractRelativeModuleImports 扫描模块源码中所有相对路径的 import / export from / import(...) 说明符
// （含 TypeScript 的 import type / export type），用于构建 uiAssets 可达模块图。
func extractRelativeModuleImports(rawSrc string) []string {
	src := stripTSXComments(rawSrc)
	n := len(src)
	var specs []string
	for i := 0; i < n; {
		c := src[i]
		if c == '\'' || c == '"' {
			i = skipTSXPlainQuoted(src, i)
			continue
		}
		if c == '`' {
			i = skipTSXTemplateLiteral(src, i)
			continue
		}
		if !isTSXIdentStart(c) {
			i++
			continue
		}
		start := i
		for i < n && isTSXIdentPart(src[i]) {
			i++
		}
		word := src[start:i]
		if (word != "import" && word != "export") || (start > 0 && src[start-1] == '.') {
			continue
		}
		p := skipTSXSpaces(src, i)
		if p >= n {
			continue
		}
		if word == "import" && src[p] == '(' {
			argPos := skipTSXSpaces(src, p+1)
			if argPos < n && (src[argPos] == '"' || src[argPos] == '\'') {
				spec, endPos := readTSXQuotedString(src, argPos)
				if strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../") {
					specs = append(specs, spec)
				}
				i = endPos
			}
			continue
		}
		if word == "import" && (src[p] == '"' || src[p] == '\'') {
			spec, endPos := readTSXQuotedString(src, p)
			if strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../") {
				specs = append(specs, spec)
			}
			i = endPos
			continue
		}
		clauseStart := p
		if hasTSXKeywordAt(src, p, "type") {
			afterType := skipTSXSpaces(src, p+4)
			if afterType < n && (src[afterType] == '{' || src[afterType] == '*' || isTSXIdentStart(src[afterType])) && !hasTSXKeywordAt(src, afterType, "from") {
				clauseStart = afterType
			}
		}
		if word == "export" && src[clauseStart] != '{' && src[clauseStart] != '*' {
			continue
		}
		fromIdx, ok := findTSXFromClause(src, clauseStart)
		if !ok {
			continue
		}
		specPos := skipTSXSpaces(src, fromIdx+4)
		if specPos >= n || (src[specPos] != '"' && src[specPos] != '\'') {
			continue
		}
		spec, endPos := readTSXQuotedString(src, specPos)
		if strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../") {
			specs = append(specs, spec)
		}
		i = endPos
	}
	return specs
}

// validateTSXModuleSource 对单份 TSX/JS 源码执行静态安全扫描，
// 拦截 mygo/app、高危 mygo/ui 原语导入、禁用小写 JSX 标签、非法动态 import() 与内部全局符号。
func validateTSXModuleSource(relPath string, raw []byte) error {
	if strings.EqualFold(path.Ext(relPath), ".json") {
		return nil
	}
	stripped := stripTSXComments(string(raw))
	if strings.Contains(stripped, "__mygo_ui") || strings.Contains(stripped, "__mygo_app") {
		return fmt.Errorf("%w: %s references internal mygo-tsx global", errForbiddenTSXAPI, relPath)
	}
	return scanTSXSource(relPath, stripped)
}

func scanTSXSource(relPath, src string) error {
	n := len(src)
	i := 0
	for i < n {
		c := src[i]
		if c == '\'' || c == '"' {
			i = skipTSXPlainQuoted(src, i)
			continue
		}
		if c == '`' {
			nextIdx, err := scanTSXTemplateLiteral(relPath, src, i)
			if err != nil {
				return err
			}
			i = nextIdx
			continue
		}
		if c == '<' {
			nextIdx, err := inspectTSXJSXTag(relPath, src, i)
			if err != nil {
				return err
			}
			i = nextIdx
			continue
		}
		if !isTSXIdentStart(c) {
			i++
			continue
		}
		start := i
		for i < n && isTSXIdentPart(src[i]) {
			i++
		}
		word := src[start:i]
		if word != "import" && word != "export" {
			continue
		}
		if start > 0 && src[start-1] == '.' {
			continue
		}
		nextIdx, err := inspectTSXModuleDirective(relPath, src, word, i)
		if err != nil {
			return err
		}
		if nextIdx > i {
			i = nextIdx
		}
	}
	return nil
}

func scanTSXTemplateLiteral(relPath, src string, start int) (int, error) {
	n := len(src)
	i := start + 1
	for i < n {
		if src[i] == '\\' {
			i += 2
			continue
		}
		if src[i] == '`' {
			return i + 1, nil
		}
		if src[i] == '$' && i+1 < n && src[i+1] == '{' {
			exprStart := i + 2
			exprEnd := findTSXMatchingBrace(src, exprStart)
			if err := scanTSXSource(relPath, src[exprStart:exprEnd]); err != nil {
				return exprEnd, err
			}
			if exprEnd < n {
				i = exprEnd + 1
			} else {
				i = n
			}
			continue
		}
		i++
	}
	return n, nil
}

func inspectTSXJSXTag(relPath, src string, ltPos int) (int, error) {
	n := len(src)
	if ltPos+1 >= n {
		return ltPos + 1, nil
	}
	first := src[ltPos+1]
	isLower := first >= 'a' && first <= 'z'
	isUpper := first >= 'A' && first <= 'Z'
	if !isLower && !isUpper {
		return ltPos + 1, nil
	}
	endName := ltPos + 1
	for endName < n && isTSXIdentPart(src[endName]) {
		endName++
	}
	tag := src[ltPos+1 : endName]
	if endName >= n {
		return endName, nil
	}
	delim := src[endName]
	if delim != ' ' && delim != '\t' && delim != '\r' && delim != '\n' && delim != '>' && delim != '/' {
		return endName, nil
	}
	if isUpper {
		if tag != "PlumeSlot" && tag != "PlumeChatPane" {
			return endName, nil
		}
		tagEnd, selfClosing, valid := parseTSXJSXOpeningTagEnd(src, endName)
		if !valid || (!selfClosing && !hasTSXClosingJSXTag(src, tagEnd, tag)) {
			return endName, nil
		}
		if tag == "PlumeSlot" {
			return tagEnd, fmt.Errorf("%w: %s uses removed v2.15 TSX component <PlumeSlot>", errForbiddenTSXAPI, relPath)
		}
		if hasTSXJSXProp(src[endName:tagEnd], "scopeKey") {
			return tagEnd, fmt.Errorf("%w: %s uses removed <PlumeChatPane scopeKey=...> prop (use sessionId instead)", errForbiddenTSXAPI, relPath)
		}
		return endName, nil
	}
	if _, blocked := forbiddenIntrinsicJSXTags[tag]; !blocked {
		return endName, nil
	}
	tagEnd, selfClosing, valid := parseTSXJSXOpeningTagEnd(src, endName)
	if !valid {
		return endName, nil
	}
	if selfClosing || hasTSXClosingJSXTag(src, tagEnd, tag) {
		return tagEnd, fmt.Errorf("%w: %s uses forbidden built-in JSX tag <%s>", errForbiddenTSXAPI, relPath, tag)
	}
	return endName, nil
}

func hasTSXJSXProp(tagAttrs, want string) bool {
	n := len(tagAttrs)
	i := 0
	braceDepth := 0
	for i < n {
		c := tagAttrs[i]
		if c == '\'' || c == '"' {
			i = skipTSXPlainQuoted(tagAttrs, i)
			continue
		}
		if c == '`' {
			i = skipTSXTemplateLiteral(tagAttrs, i)
			continue
		}
		if braceDepth > 0 {
			switch c {
			case '{':
				braceDepth++
			case '}':
				braceDepth--
			}
			i++
			continue
		}
		if c == '{' {
			braceDepth++
			i++
			continue
		}
		if isTSXIdentStart(c) {
			start := i
			for i < n && (isTSXIdentPart(tagAttrs[i]) || tagAttrs[i] == '-' || tagAttrs[i] == ':') {
				i++
			}
			if tagAttrs[start:i] == want {
				next := skipTSXSpaces(tagAttrs, i)
				if next >= n || tagAttrs[next] == '=' || tagAttrs[next] == '>' || tagAttrs[next] == '/' || isTSXIdentStart(tagAttrs[next]) {
					return true
				}
			}
			continue
		}
		i++
	}
	return false
}

func parseTSXJSXOpeningTagEnd(src string, start int) (endPos int, selfClosing bool, valid bool) {
	n := len(src)
	i := start
	braceDepth := 0
	for i < n {
		c := src[i]
		if c == '\'' || c == '"' {
			i = skipTSXPlainQuoted(src, i)
			continue
		}
		if c == '`' {
			i = skipTSXTemplateLiteral(src, i)
			continue
		}
		if braceDepth > 0 {
			switch c {
			case '{':
				braceDepth++
			case '}':
				braceDepth--
			}
			i++
			continue
		}
		if c == '{' {
			braceDepth++
			i++
			continue
		}
		if c == '/' && i+1 < n && src[i+1] == '>' {
			return i + 2, true, true
		}
		if c == '>' {
			return i + 1, false, true
		}
		if isTSXIdentStart(c) {
			wStart := i
			for i < n && (isTSXIdentPart(src[i]) || src[i] == '-' || src[i] == ':') {
				i++
			}
			word := src[wStart:i]
			next := skipTSXSpaces(src, i)
			if word == "extends" && (next >= n || src[next] != '=') {
				return 0, false, false
			}
			continue
		}
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '=' {
			i++
			continue
		}
		return 0, false, false
	}
	return 0, false, false
}

func hasTSXClosingJSXTag(src string, start int, tag string) bool {
	n := len(src)
	i := start
	for i < n {
		c := src[i]
		if c == '\'' || c == '"' {
			i = skipTSXPlainQuoted(src, i)
			continue
		}
		if c == '`' {
			i = skipTSXTemplateLiteral(src, i)
			continue
		}
		if c == '<' && i+1 < n && src[i+1] == '/' {
			j := i + 2
			if j+len(tag) <= n && src[j:j+len(tag)] == tag {
				after := skipTSXSpaces(src, j+len(tag))
				if after < n && src[after] == '>' {
					return true
				}
			}
		}
		i++
	}
	return false
}

func inspectTSXModuleDirective(relPath, src, kw string, pos int) (int, error) {
	p := skipTSXSpaces(src, pos)
	if p >= len(src) {
		return pos, nil
	}
	if kw == "import" && src[p] == '(' {
		return inspectTSXDynamicImport(relPath, src, p)
	}
	if hasTSXKeywordAt(src, p, "type") {
		afterType := skipTSXSpaces(src, p+4)
		if afterType < len(src) && (src[afterType] == '{' || src[afterType] == '*' || isTSXIdentStart(src[afterType])) && !hasTSXKeywordAt(src, afterType, "from") {
			return afterType, nil
		}
	}
	if kw == "import" && (src[p] == '"' || src[p] == '\'') {
		spec, endPos := readTSXQuotedString(src, p)
		if err := checkTSXModuleSpecifierEscape(relPath, spec); err != nil {
			return endPos, err
		}
		if spec == "mygo/app" {
			return endPos, fmt.Errorf("%w: %s cannot import %q", errForbiddenTSXAPI, relPath, spec)
		}
		return endPos, nil
	}
	if kw == "export" && src[p] != '{' && src[p] != '*' {
		return pos, nil
	}
	fromIdx, ok := findTSXFromClause(src, p)
	if !ok {
		return pos, nil
	}
	specPos := skipTSXSpaces(src, fromIdx+4)
	if specPos >= len(src) || (src[specPos] != '"' && src[specPos] != '\'') {
		return pos, nil
	}
	spec, endPos := readTSXQuotedString(src, specPos)
	if err := checkTSXModuleSpecifierEscape(relPath, spec); err != nil {
		return endPos, err
	}
	clause := strings.TrimSpace(src[p:fromIdx])
	if err := validateTSXModuleSpecAndClause(relPath, spec, clause); err != nil {
		return endPos, err
	}
	return endPos, nil
}

func inspectTSXDynamicImport(relPath, src string, parenPos int) (int, error) {
	argPos := skipTSXSpaces(src, parenPos+1)
	if argPos >= len(src) || (src[argPos] != '"' && src[argPos] != '\'') {
		return parenPos + 1, fmt.Errorf("%w: %s dynamic import() must use a static quoted string literal", errForbiddenTSXAPI, relPath)
	}
	spec, endPos := readTSXQuotedString(src, argPos)
	if err := checkTSXModuleSpecifierEscape(relPath, spec); err != nil {
		return endPos, err
	}
	after := skipTSXSpaces(src, endPos)
	if after >= len(src) || (src[after] != ')' && src[after] != ',') {
		return endPos, fmt.Errorf("%w: %s dynamic import() cannot use computed expressions", errForbiddenTSXAPI, relPath)
	}
	if isTSXGuardedVirtualModule(spec) {
		return endPos, fmt.Errorf("%w: %s dynamic import(%q) is not allowed", errForbiddenTSXAPI, relPath, spec)
	}
	return endPos, nil
}

func checkTSXModuleSpecifierEscape(relPath, spec string) error {
	if strings.ContainsRune(spec, '\\') {
		return fmt.Errorf("%w: %s module specifier %q cannot contain escape sequences", errForbiddenTSXAPI, relPath, spec)
	}
	return nil
}

func validateTSXModuleSpecAndClause(relPath, spec, clause string) error {
	if spec == "mygo/app" {
		return fmt.Errorf("%w: %s cannot import %q", errForbiddenTSXAPI, relPath, spec)
	}
	if spec != "mygo/ui" && spec != "mygo" {
		return nil
	}
	if strings.Contains(clause, "*") {
		return fmt.Errorf("%w: %s namespace import from %q is not allowed", errForbiddenTSXAPI, relPath, spec)
	}
	openBrace := strings.IndexByte(clause, '{')
	closeBrace := strings.LastIndexByte(clause, '}')
	if openBrace < 0 || closeBrace <= openBrace {
		return fmt.Errorf("%w: %s must use explicit named imports from %q", errForbiddenTSXAPI, relPath, spec)
	}
	if strings.TrimSpace(clause[:openBrace]) != "" {
		return fmt.Errorf("%w: %s default import from %q is not allowed", errForbiddenTSXAPI, relPath, spec)
	}
	named := clause[openBrace+1 : closeBrace]
	for _, item := range strings.Split(named, ",") {
		part := strings.TrimSpace(item)
		if part == "" {
			continue
		}
		if strings.HasPrefix(part, "type ") || strings.HasPrefix(part, "type\t") {
			continue
		}
		orig := part
		if fields := strings.Fields(part); len(fields) > 0 {
			orig = fields[0]
		}
		if _, blocked := forbiddenMyGoUIImports[orig]; blocked {
			return fmt.Errorf("%w: %s cannot import %q from %q", errForbiddenTSXAPI, relPath, orig, spec)
		}
	}
	return nil
}

func isTSXGuardedVirtualModule(spec string) bool {
	return spec == "mygo/app" || spec == "mygo/ui" || spec == "mygo"
}

func findTSXFromClause(src string, start int) (int, bool) {
	depth := 0
	for i := start; i < len(src); {
		c := src[i]
		if c == '\'' || c == '"' {
			i = skipTSXPlainQuoted(src, i)
			continue
		}
		if c == '`' {
			i = skipTSXTemplateLiteral(src, i)
			continue
		}
		if c == ';' || (c == '\n' && depth == 0 && i > start && looksLikeTSXStmtBreak(src, start, i)) {
			return 0, false
		}
		switch c {
		case '{', '(', '[':
			depth++
			i++
		case '}', ')', ']':
			if depth > 0 {
				depth--
			}
			i++
		default:
			if depth == 0 && hasTSXKeywordAt(src, i, "from") {
				return i, true
			}
			i++
		}
	}
	return 0, false
}

func looksLikeTSXStmtBreak(src string, start, nl int) bool {
	seg := strings.TrimSpace(src[start:nl])
	if seg == "" {
		return false
	}
	last := seg[len(seg)-1]
	if last == ',' || last == '{' || last == '(' || last == '}' {
		return false
	}
	for _, kw := range []string{"const", "let", "var", "function", "class", "default", "interface", "enum"} {
		if strings.HasPrefix(seg, kw+" ") || strings.HasPrefix(seg, kw+"\t") || seg == kw {
			return true
		}
	}
	return false
}

func stripTSXComments(src string) string {
	var b strings.Builder
	b.Grow(len(src))
	stripTSXCommentsInto(&b, src)
	return b.String()
}

func stripTSXCommentsInto(b *strings.Builder, src string) {
	n := len(src)
	for i := 0; i < n; {
		c := src[i]
		if c == '\'' || c == '"' {
			end := skipTSXPlainQuoted(src, i)
			b.WriteString(src[i:end])
			i = end
			continue
		}
		if c == '`' {
			i = stripTSXTemplateLiteralCommentsInto(b, src, i)
			continue
		}
		if c == '/' && i+1 < n && src[i+1] == '/' {
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < n && src[i+1] == '*' {
			i += 2
			for i+1 < n && !(src[i] == '*' && src[i+1] == '/') {
				if src[i] == '\n' {
					b.WriteByte('\n')
				}
				i++
			}
			if i+1 < n {
				i += 2
			} else {
				i = n
			}
			b.WriteByte(' ')
			continue
		}
		b.WriteByte(c)
		i++
	}
}

func stripTSXTemplateLiteralCommentsInto(b *strings.Builder, src string, start int) int {
	n := len(src)
	b.WriteByte('`')
	i := start + 1
	for i < n {
		if src[i] == '\\' && i+1 < n {
			b.WriteString(src[i : i+2])
			i += 2
			continue
		}
		if src[i] == '`' {
			b.WriteByte('`')
			return i + 1
		}
		if src[i] == '$' && i+1 < n && src[i+1] == '{' {
			b.WriteString("${")
			exprStart := i + 2
			exprEnd := findTSXMatchingBrace(src, exprStart)
			stripTSXCommentsInto(b, src[exprStart:exprEnd])
			if exprEnd < n {
				b.WriteByte('}')
				i = exprEnd + 1
			} else {
				i = n
			}
			continue
		}
		b.WriteByte(src[i])
		i++
	}
	return n
}

func skipTSXPlainQuoted(src string, start int) int {
	quote := src[start]
	i := start + 1
	for i < len(src) {
		if src[i] == '\\' {
			i += 2
			continue
		}
		if src[i] == quote {
			return i + 1
		}
		i++
	}
	return len(src)
}

func skipTSXTemplateLiteral(src string, start int) int {
	n := len(src)
	i := start + 1
	for i < n {
		if src[i] == '\\' {
			i += 2
			continue
		}
		if src[i] == '`' {
			return i + 1
		}
		if src[i] == '$' && i+1 < n && src[i+1] == '{' {
			exprEnd := findTSXMatchingBrace(src, i+2)
			if exprEnd < n {
				i = exprEnd + 1
			} else {
				return n
			}
			continue
		}
		i++
	}
	return n
}

func findTSXMatchingBrace(src string, start int) int {
	n := len(src)
	depth := 1
	for i := start; i < n; {
		c := src[i]
		if c == '\'' || c == '"' {
			i = skipTSXPlainQuoted(src, i)
			continue
		}
		if c == '`' {
			i = skipTSXTemplateLiteral(src, i)
			continue
		}
		if c == '/' && i+1 < n && src[i+1] == '/' {
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < n && src[i+1] == '*' {
			i += 2
			for i+1 < n && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			if i+1 < n {
				i += 2
			} else {
				i = n
			}
			continue
		}
		switch c {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
		i++
	}
	return n
}

func readTSXQuotedString(src string, start int) (string, int) {
	end := skipTSXPlainQuoted(src, start)
	if end <= start+1 {
		return "", end
	}
	return src[start+1 : end-1], end
}

func skipTSXSpaces(src string, i int) int {
	for i < len(src) && (src[i] == ' ' || src[i] == '\t' || src[i] == '\r' || src[i] == '\n') {
		i++
	}
	return i
}

func hasTSXKeywordAt(src string, pos int, kw string) bool {
	if pos < 0 || pos+len(kw) > len(src) || src[pos:pos+len(kw)] != kw {
		return false
	}
	if pos > 0 && isTSXIdentPart(src[pos-1]) {
		return false
	}
	end := pos + len(kw)
	if end < len(src) && isTSXIdentPart(src[end]) {
		return false
	}
	return true
}

func isTSXIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c == '$'
}

func isTSXIdentPart(c byte) bool {
	return isTSXIdentStart(c) || (c >= '0' && c <= '9')
}

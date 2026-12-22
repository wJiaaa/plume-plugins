// sshconfig.go 纯 Go 跨平台解析本机 ~/.ssh/config（含 Include 防环），仅提取脱敏主机元数据，绝不读取私钥内容。
package sshcore

import (
	"bufio"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
)

const maxSSHConfigIncludeDepth = 5

// LocalConfigHost 描述从本机 ~/.ssh/config 解析出的单条脱敏主机条目。
type LocalConfigHost struct {
	Alias        string `json:"alias"`
	HostName     string `json:"hostName"`
	Port         int    `json:"port"`
	User         string `json:"user"`
	IdentityFile string `json:"identityFile,omitempty"`
	ProxyJump    string `json:"proxyJump,omitempty"`
	Duplicate    bool   `json:"duplicate,omitempty"`
}

type sshConfigBlock struct {
	patterns     []string
	hostName     string
	user         string
	port         int
	identityFile string
	proxyJump    string
}

// ParseLocalSSHConfig 解析当前用户主目录下 ~/.ssh/config（兼容 macOS/Linux/Windows）的脱敏主机元数据。
func ParseLocalSSHConfig() ([]LocalConfigHost, error) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return nil, nil
	}
	return ParseSSHConfigFile(filepath.Join(home, ".ssh", "config"), defaultLocalSSHUser())
}

// ParseSSHConfigFile 解析指定 ssh_config 文件路径（支持相对与通配 Include、最大递归深度 5 防循环）。
func ParseSSHConfigFile(configPath, defaultUser string) ([]LocalConfigHost, error) {
	visited := map[string]bool{}
	var blocks []sshConfigBlock
	if err := parseSSHConfigRecursive(configPath, filepath.Dir(configPath), 0, visited, &blocks); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if strings.TrimSpace(defaultUser) == "" {
		defaultUser = "root"
	}

	// 收集所有具体非通配 Host 别名，按声明顺序去重，再按 OpenSSH first-match-wins 规则合并全部匹配块。
	var aliases []string
	seenAlias := map[string]bool{}
	for _, blk := range blocks {
		for _, pat := range blk.patterns {
			if pat == "" || strings.HasPrefix(pat, "!") || strings.ContainsAny(pat, "*?") {
				continue
			}
			key := strings.ToLower(pat)
			if seenAlias[key] {
				continue
			}
			seenAlias[key] = true
			aliases = append(aliases, pat)
		}
	}

	out := make([]LocalConfigHost, 0, len(aliases))
	for _, alias := range aliases {
		item := LocalConfigHost{Alias: alias}
		for _, blk := range blocks {
			if !sshHostBlockMatches(blk.patterns, alias) {
				continue
			}
			if item.HostName == "" && blk.hostName != "" {
				item.HostName = blk.hostName
			}
			if item.User == "" && blk.user != "" {
				item.User = blk.user
			}
			if item.Port == 0 && blk.port > 0 {
				item.Port = blk.port
			}
			if item.IdentityFile == "" && blk.identityFile != "" {
				item.IdentityFile = blk.identityFile
			}
			if item.ProxyJump == "" && blk.proxyJump != "" {
				item.ProxyJump = blk.proxyJump
			}
		}
		if item.HostName == "" {
			item.HostName = alias
		}
		if item.Port <= 0 || item.Port > 65535 {
			item.Port = DefaultSSHPort
		}
		if item.User == "" {
			item.User = defaultUser
		}
		out = append(out, item)
	}
	return out, nil
}

func parseSSHConfigRecursive(filePath, sshDir string, depth int, visited map[string]bool, blocks *[]sshConfigBlock) error {
	if depth > maxSSHConfigIncludeDepth {
		return nil
	}
	clean := filepath.Clean(expandSSHLocalPath(filePath))
	if visited[clean] {
		return nil
	}
	f, err := os.Open(clean)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	visited[clean] = true

	// 文件顶层在遇到首个 Host 前的指令等价于全局 Host *。
	cur := sshConfigBlock{patterns: []string{"*"}}
	hasDirective := false
	flush := func() {
		if hasDirective && len(cur.patterns) > 0 {
			*blocks = append(*blocks, cur)
		}
	}

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val := splitSSHConfigDirective(line)
		if key == "" || val == "" {
			continue
		}
		switch strings.ToLower(key) {
		case "match":
			// Match 块条件复杂且可能含 exec，保守结束当前 Host 块并忽略 Match 块内指令。
			flush()
			cur = sshConfigBlock{}
			hasDirective = false
		case "host":
			flush()
			cur = sshConfigBlock{patterns: splitSSHConfigWords(val)}
			hasDirective = true
		case "include":
			flush()
			cur = sshConfigBlock{patterns: []string{"*"}}
			hasDirective = false
			for _, rawPat := range splitSSHConfigWords(val) {
				expanded := expandSSHLocalPath(rawPat)
				if !filepath.IsAbs(expanded) {
					expanded = filepath.Join(sshDir, expanded)
				}
				matches, gerr := filepath.Glob(expanded)
				if gerr != nil || len(matches) == 0 {
					continue
				}
				for _, m := range matches {
					_ = parseSSHConfigRecursive(m, sshDir, depth+1, visited, blocks)
				}
			}
		case "hostname":
			if len(cur.patterns) > 0 && cur.hostName == "" {
				cur.hostName = unquoteSSHConfigVal(val)
				hasDirective = true
			}
		case "user":
			if len(cur.patterns) > 0 && cur.user == "" {
				cur.user = unquoteSSHConfigVal(val)
				hasDirective = true
			}
		case "port":
			if len(cur.patterns) > 0 && cur.port == 0 {
				if p, perr := strconv.Atoi(unquoteSSHConfigVal(val)); perr == nil && p >= 1 && p <= 65535 {
					cur.port = p
					hasDirective = true
				}
			}
		case "identityfile":
			if len(cur.patterns) > 0 && cur.identityFile == "" {
				cur.identityFile = unquoteSSHConfigVal(val)
				hasDirective = true
			}
		case "proxyjump":
			if len(cur.patterns) > 0 && cur.proxyJump == "" {
				v := unquoteSSHConfigVal(val)
				if !strings.EqualFold(v, "none") {
					cur.proxyJump = v
					hasDirective = true
				}
			}
		}
	}
	flush()
	return sc.Err()
}

func splitSSHConfigDirective(line string) (string, string) {
	// 去除非引号内的行尾注释。
	var b strings.Builder
	inQuote := false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if ch == '"' {
			inQuote = !inQuote
		}
		if ch == '#' && !inQuote {
			break
		}
		b.WriteByte(ch)
	}
	clean := strings.TrimSpace(b.String())
	if clean == "" {
		return "", ""
	}
	sep := strings.IndexAny(clean, " \t=")
	if sep <= 0 {
		return "", ""
	}
	key := strings.TrimSpace(clean[:sep])
	rest := strings.TrimSpace(clean[sep:])
	rest = strings.TrimLeft(rest, "= \t")
	return key, strings.TrimSpace(rest)
}

func splitSSHConfigWords(val string) []string {
	var out []string
	var cur strings.Builder
	inQuote := false
	for i := 0; i < len(val); i++ {
		ch := val[i]
		if ch == '"' {
			inQuote = !inQuote
			continue
		}
		if !inQuote && (ch == ' ' || ch == '\t') {
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func unquoteSSHConfigVal(v string) string {
	s := strings.TrimSpace(v)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

func sshHostBlockMatches(patterns []string, alias string) bool {
	matched := false
	lowAlias := strings.ToLower(alias)
	for _, pat := range patterns {
		neg := strings.HasPrefix(pat, "!")
		p := strings.ToLower(strings.TrimPrefix(pat, "!"))
		if p == "" {
			continue
		}
		ok := sshWildcardMatch(p, lowAlias)
		if neg && ok {
			return false
		}
		if !neg && ok {
			matched = true
		}
	}
	return matched
}

func sshWildcardMatch(pat, s string) bool {
	pi, si := 0, 0
	starIdx, matchIdx := -1, 0
	for si < len(s) {
		switch {
		case pi < len(pat) && (pat[pi] == '?' || pat[pi] == s[si]):
			pi++
			si++
		case pi < len(pat) && pat[pi] == '*':
			starIdx = pi
			matchIdx = si
			pi++
		case starIdx != -1:
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		default:
			return false
		}
	}
	for pi < len(pat) && pat[pi] == '*' {
		pi++
	}
	return pi == len(pat)
}

func defaultLocalSSHUser() string {
	if u, err := user.Current(); err == nil && u != nil {
		name := strings.TrimSpace(u.Username)
		if idx := strings.LastIndexAny(name, `\/`); idx >= 0 && idx+1 < len(name) {
			name = name[idx+1:]
		}
		if name != "" {
			return name
		}
	}
	for _, key := range []string{"USER", "USERNAME"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	return "root"
}

// ListLocalConfig 返回本机 ~/.ssh/config 解析出的脱敏主机列表，并标注是否已在加密主机库中存在同端点主机。
func (s *Service) ListLocalConfig() ([]LocalConfigHost, error) {
	items, err := ParseLocalSSHConfig()
	if err != nil {
		return nil, err
	}
	if s != nil && s.store != nil {
		for i := range items {
			items[i].Duplicate = s.store.HasDuplicateEndpoint(items[i].User, items[i].HostName, items[i].Port)
		}
	}
	return items, nil
}

// PreviewStructuredInputs 对结构化主机导入行执行公式注入、字段完整性与重复端点校验并返回脱敏预览。
func (s *Service) PreviewStructuredInputs(inputs []HostInput) PublicImportPreview {
	out := PublicImportPreview{Rows: make([]PublicImportRow, 0, len(inputs))}
	seen := make(map[string]bool, len(inputs))
	for i, r := range inputs {
		port := r.Port
		if port == 0 {
			port = DefaultSSHPort
		}
		name, addr := strings.TrimSpace(r.Name), strings.TrimSpace(r.Address)
		user, group, notes := strings.TrimSpace(r.User), strings.TrimSpace(r.Group), strings.TrimSpace(r.Notes)
		vals := append([]string{name, addr, user, r.Password, group, notes, r.KeyPath, r.ProxyJump}, r.Tags...)
		formula := hasFormulaCell(vals...)
		needPwd := strings.EqualFold(strings.TrimSpace(r.AuthType), AuthTypePassword)
		missing := name == "" || addr == "" || user == "" || (needPwd && strings.TrimSpace(r.Password) == "") || port < 1 || port > 65535
		epKey := duplicateKey(user, addr, port)
		dup := !missing && (seen[epKey] || (s != nil && s.store != nil && s.store.HasDuplicateEndpoint(user, addr, port)))
		row := PublicImportRow{
			RowNum: i + 1, Name: name, Address: addr, Port: port, User: user, Group: group,
			Tags: r.Tags, Notes: notes, HasPassword: strings.TrimSpace(r.Password) != "",
			HasFormula: formula, Duplicate: dup,
		}
		switch {
		case formula:
			row.Reason = "formula risk detected"
			out.FormulaCount++
		case missing:
			row.Reason = "missing required host fields"
			out.ErrorCount++
		case dup:
			row.Reason = "duplicate endpoint"
			out.DuplicateCnt++
		default:
			seen[epKey], row.Selectable, row.Selected = true, true, true
			out.ValidCount++
		}
		out.Rows = append(out.Rows, row)
	}
	return out
}

func hasFormulaCell(vals ...string) bool {
	for _, raw := range vals {
		if raw != "" && (raw[0] == '\t' || raw[0] == '\r' || raw[0] == '\n') {
			return true
		}
		trimmed := strings.TrimLeft(raw, " \t\r\n")
		if trimmed != "" && strings.ContainsRune("=+-@", rune(trimmed[0])) {
			return true
		}
	}
	return false
}

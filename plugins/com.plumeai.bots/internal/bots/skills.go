// skills.go 管理拍档自己的技能：<目录>/.plume/skills 下的技能由核心按工作目录自动发现，只对这个拍档生效；
// 停用的挪到 .plume/skills-off，经 propose_skill 提出的草稿放在 .plume/skill-drafts，等用户在配置页确认。
package bots

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	skillsDir      = configDirName + "/skills"
	skillsOffDir   = configDirName + "/skills-off"
	skillDraftsDir = configDirName + "/skill-drafts"
	skillFileName  = "SKILL.md"

	maxSkillName = 64
	// maxSkillDescRunes 与核心技能加载器的描述上限一致，超出的技能不会被加载。
	maxSkillDescRunes = 1024
	maxSkillContent   = 32 << 10
	maxSkillFileRead  = 256 << 10
)

// skillNameRe 与核心技能加载器的命名规则一致：小写字母和数字，用单个连字符连接。
var skillNameRe = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// Skill 是拍档目录里的一个技能，Content 是 SKILL.md 的正文。
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Content     string `json:"content"`
	Enabled     bool   `json:"enabled"`
}

// SkillDraft 是拍档提出、等用户确认的技能草稿。
type SkillDraft struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Content     string `json:"content"`
	ProposedAt  int64  `json:"proposedAt"`
	// Replaces 表示已有同名技能，确认后会替换它。
	Replaces bool `json:"replaces,omitempty"`
}

// SkillsResult 是技能相关 RPC 的返回值：技能按名字排序，草稿新的在前。
type SkillsResult struct {
	Skills []Skill      `json:"skills"`
	Drafts []SkillDraft `json:"drafts"`
}

type skillArgs struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Enabled     bool   `json:"enabled"`
	Accept      bool   `json:"accept"`
	Description string `json:"description"`
	Content     string `json:"content"`
	// Original 是修改时原来的名字，空表示新增。
	Original string `json:"original"`
}

func validSkillName(name string) bool {
	return len(name) <= maxSkillName && skillNameRe.MatchString(name)
}

// requireBot 确认拍档记录存在，避免对已删除拍档留在磁盘上的目录做操作。
func (p *botsPlugin) requireBot(ctx context.Context, host *pluginsdk.Host, id string) error {
	if !validBotID(id) {
		return invalid("invalid bot id")
	}
	bots, err := p.loadRecords(ctx, host)
	if err != nil {
		return err
	}
	if indexOfBot(bots, id) < 0 {
		return pluginapi.NewError(pluginapi.CodeNotFound, "bot not found")
	}
	return nil
}

func (p *botsPlugin) rpcSkills(ctx context.Context, host *pluginsdk.Host, raw json.RawMessage) (SkillsResult, error) {
	var in skillArgs
	if err := decodeArgs(raw, &in); err != nil {
		return SkillsResult{}, err
	}
	if err := p.requireBot(ctx, host, in.ID); err != nil {
		return SkillsResult{}, err
	}
	p.opMu.Lock()
	defer p.opMu.Unlock()
	return listSkills(p.workRoot(host), in.ID)
}

// rpcSkillChange 处理启停、草稿的确认与丢弃、手写技能的保存与删除，成功后返回最新列表。
func (p *botsPlugin) rpcSkillChange(ctx context.Context, host *pluginsdk.Host, method string, raw json.RawMessage) (SkillsResult, error) {
	var in skillArgs
	if err := decodeArgs(raw, &in); err != nil {
		return SkillsResult{}, err
	}
	in.Name, in.Original = strings.TrimSpace(in.Name), strings.TrimSpace(in.Original)
	if !validSkillName(in.Name) || (in.Original != "" && !validSkillName(in.Original)) {
		return SkillsResult{}, invalid("invalid skill name")
	}
	if err := p.requireBot(ctx, host, in.ID); err != nil {
		return SkillsResult{}, err
	}
	root := p.workRoot(host)
	p.opMu.Lock()
	defer p.opMu.Unlock()
	var err error
	switch method {
	case RPCSkillSet:
		err = setSkillEnabled(root, in.ID, in.Name, in.Enabled)
	case RPCSkillDraft:
		err = resolveDraft(root, in.ID, in.Name, in.Accept)
	case RPCSkillSave:
		desc, content, why := cleanSkill(in.Description, in.Content)
		if why != "" {
			return SkillsResult{}, invalid(why)
		}
		err = saveSkill(root, in.ID, in.Original, in.Name, desc, content)
	case RPCSkillDelete:
		err = deleteSkill(root, in.ID, in.Name)
	}
	if err != nil {
		return SkillsResult{}, err
	}
	return listSkills(root, in.ID)
}

// cleanSkill 整理技能的描述与内容，不合规时返回原因（核心加载器不认超长描述）。
func cleanSkill(desc, content string) (string, string, string) {
	desc, content = singleLine(desc), strings.TrimSpace(content)
	switch {
	case desc == "" || utf8.RuneCountInString(desc) > maxSkillDescRunes:
		return "", "", "description is required and must be at most 1024 characters"
	case content == "" || len(content) > maxSkillContent:
		return "", "", "content is required and must be at most 32 KB"
	}
	return desc, content, ""
}

// skillDir 找到技能所在目录（启用或停用区）。
func skillDir(r *os.Root, botID, name string) (string, bool) {
	for _, d := range []string{skillsDir, skillsOffDir} {
		if rel := botID + "/" + d + "/" + name; dirExists(r, rel) {
			return rel, true
		}
	}
	return "", false
}

// saveSkill 写入用户手写的技能：新增的直接启用；修改的保持原来的启停，改名时整个目录跟着挪，目录里的其他文件不丢。
func saveSkill(root, botID, original, name, desc, content string) error {
	r, err := openHomeRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	if original != name {
		if _, taken := skillDir(r, botID, name); taken {
			return invalid("a skill with this name already exists")
		}
	}
	target := botID + "/" + skillsDir + "/" + name
	if original != "" {
		from, ok := skillDir(r, botID, original)
		if !ok {
			return pluginapi.NewError(pluginapi.CodeNotFound, "skill not found")
		}
		target = path.Dir(from) + "/" + name
		if from != target {
			if err := moveDir(r, from, target); err != nil {
				return err
			}
		}
	}
	if err := r.MkdirAll(target, 0o700); err != nil {
		return err
	}
	return writeAtomicInRoot(r, target, skillFileName, renderSkill(name, desc, content))
}

// deleteSkill 删掉技能，启用区和停用区里的都清掉。
func deleteSkill(root, botID, name string) error {
	r, err := openHomeRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	if _, ok := skillDir(r, botID, name); !ok {
		return pluginapi.NewError(pluginapi.CodeNotFound, "skill not found")
	}
	if err := r.RemoveAll(botID + "/" + skillsDir + "/" + name); err != nil {
		return err
	}
	return r.RemoveAll(botID + "/" + skillsOffDir + "/" + name)
}

func openHomeRoot(root string) (*os.Root, error) {
	root = strings.TrimSpace(root)
	if root == "" || !filepath.IsAbs(root) {
		return nil, errHomeUnavailable()
	}
	return os.OpenRoot(root)
}

// listSkills 列出拍档的全部技能与草稿；调用方须持有 p.opMu。
func listSkills(root, botID string) (SkillsResult, error) {
	r, err := openHomeRoot(root)
	if err != nil {
		return SkillsResult{}, err
	}
	defer r.Close()
	out := SkillsResult{Skills: []Skill{}, Drafts: []SkillDraft{}}
	seen := map[string]bool{}
	for _, d := range []struct {
		rel     string
		enabled bool
	}{{skillsDir, true}, {skillsOffDir, false}} {
		for _, name := range skillDirs(r, botID+"/"+d.rel) {
			text, _, ok := readSkillFile(r, botID+"/"+d.rel+"/"+name)
			if !ok || seen[name] {
				continue
			}
			seen[name] = true
			desc, content := parseSkill(text)
			out.Skills = append(out.Skills, Skill{Name: name, Description: desc, Content: content, Enabled: d.enabled})
		}
	}
	slices.SortFunc(out.Skills, func(a, b Skill) int { return strings.Compare(a.Name, b.Name) })
	for _, name := range skillDirs(r, botID+"/"+skillDraftsDir) {
		text, at, ok := readSkillFile(r, botID+"/"+skillDraftsDir+"/"+name)
		if !ok {
			continue
		}
		desc, content := parseSkill(text)
		out.Drafts = append(out.Drafts, SkillDraft{Name: name, Description: desc, Content: content, ProposedAt: at, Replaces: seen[name]})
	}
	slices.SortFunc(out.Drafts, func(a, b SkillDraft) int {
		return cmp.Or(cmp.Compare(b.ProposedAt, a.ProposedAt), strings.Compare(a.Name, b.Name))
	})
	return out, nil
}

// pendingDrafts 统计每个拍档待确认的草稿数，供列表在「配置」标签上提示；读不到目录时按 0 计。
// 调用方须持有 p.opMu。
func pendingDrafts(root string, bots []Bot) map[string]int {
	r, err := openHomeRoot(root)
	if err != nil {
		return nil
	}
	defer r.Close()
	out := map[string]int{}
	for _, b := range bots {
		for _, name := range skillDirs(r, b.ID+"/"+skillDraftsDir) {
			if info, err := r.Lstat(b.ID + "/" + skillDraftsDir + "/" + name + "/" + skillFileName); err == nil && info.Mode().IsRegular() {
				out[b.ID]++
			}
		}
	}
	return out
}

// skillDirs 列出目录下名字合法的子目录（不跟随符号链接）；目录不存在时返回空。
func skillDirs(r *os.Root, rel string) []string {
	entries, err := fs.ReadDir(r.FS(), rel)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() && validSkillName(e.Name()) {
			names = append(names, e.Name())
		}
	}
	return names
}

// readSkillFile 读取技能目录里的 SKILL.md：只认有大小上限的普通文件，返回内容与修改时间（Unix 毫秒）。
func readSkillFile(r *os.Root, dirRel string) (string, int64, bool) {
	rel := dirRel + "/" + skillFileName
	info, err := r.Lstat(rel)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSkillFileRead {
		return "", 0, false
	}
	f, err := r.Open(rel)
	if err != nil {
		return "", 0, false
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxSkillFileRead))
	if err != nil {
		return "", 0, false
	}
	return string(raw), info.ModTime().UnixMilli(), true
}

// parseSkill 从 SKILL.md 取出描述与正文，头部只读单行 description，其余字段忽略。
func parseSkill(raw string) (desc, body string) {
	text := strings.ReplaceAll(strings.TrimPrefix(raw, "\uFEFF"), "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return "", strings.TrimSpace(text)
	}
	endRel := strings.Index(text[3:], "\n---")
	if endRel < 0 {
		return "", strings.TrimSpace(text)
	}
	end := 3 + endRel
	header := ""
	if end > 4 {
		header = text[4:end]
	}
	body = text[end+4:]
	if nl := strings.IndexByte(body, '\n'); nl >= 0 {
		body = body[nl+1:]
	} else {
		body = ""
	}
	for _, line := range strings.Split(header, "\n") {
		if key, val, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(key) == "description" {
			desc = unquoteScalar(strings.TrimSpace(val))
		}
	}
	return desc, strings.TrimSpace(body)
}

func unquoteScalar(v string) string {
	switch {
	case len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'':
		return strings.ReplaceAll(v[1:len(v)-1], "''", "'")
	case len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"':
		return strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(v[1 : len(v)-1])
	}
	return v
}

// renderSkill 写出核心能加载的 SKILL.md；描述用单引号包住，免得冒号、井号之类的字符破坏头部。
func renderSkill(name, desc, content string) string {
	return "---\nname: " + name + "\ndescription: '" + strings.ReplaceAll(desc, "'", "''") + "'\n---\n\n" + content + "\n"
}

func saveDraft(root, botID, name, desc, content string) error {
	r, err := openHomeRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	dir := botID + "/" + skillDraftsDir + "/" + name
	if err := r.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return writeAtomicInRoot(r, dir, skillFileName, renderSkill(name, desc, content))
}

func setSkillEnabled(root, botID, name string, enabled bool) error {
	r, err := openHomeRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	from, to := botID+"/"+skillsOffDir+"/"+name, botID+"/"+skillsDir+"/"+name
	if !enabled {
		from, to = to, from
	}
	if !dirExists(r, from) {
		if dirExists(r, to) {
			return nil
		}
		return pluginapi.NewError(pluginapi.CodeNotFound, "skill not found")
	}
	return moveDir(r, from, to)
}

// resolveDraft 确认时把草稿挪进技能目录（替换同名技能并清掉停用区里的旧版本），丢弃时删掉草稿。
func resolveDraft(root, botID, name string, accept bool) error {
	r, err := openHomeRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	draft := botID + "/" + skillDraftsDir + "/" + name
	if !dirExists(r, draft) {
		return pluginapi.NewError(pluginapi.CodeNotFound, "skill draft not found")
	}
	if !accept {
		return r.RemoveAll(draft)
	}
	if err := moveDir(r, draft, botID+"/"+skillsDir+"/"+name); err != nil {
		return err
	}
	return r.RemoveAll(botID + "/" + skillsOffDir + "/" + name)
}

func dirExists(r *os.Root, rel string) bool {
	info, err := r.Lstat(rel)
	return err == nil && info.IsDir()
}

// moveDir 把 from 目录挪到 to。to 已存在时先挪到 .plume 下核心不扫描的临时位置，成功后再删，失败时放回原处。
func moveDir(r *os.Root, from, to string) error {
	if err := r.MkdirAll(path.Dir(to), 0o700); err != nil {
		return err
	}
	aside := ""
	if dirExists(r, to) {
		var buf [6]byte
		if _, err := rand.Read(buf[:]); err != nil {
			return err
		}
		botID, _, _ := strings.Cut(to, "/")
		aside = botID + "/" + configDirName + "/.replaced-" + hex.EncodeToString(buf[:])
		if err := r.Rename(to, aside); err != nil {
			return err
		}
	}
	if err := r.Rename(from, to); err != nil {
		if aside != "" {
			// 回滚尽力恢复旧目录，忽略恢复失败以免遮蔽原始 rename 错误。
			_ = r.Rename(aside, to)
		}
		return err
	}
	if aside != "" {
		// 清理旧版本临时目录失败不影响已完成的新版本落位。
		_ = r.RemoveAll(aside)
	}
	return nil
}

var proposeSkillSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "name": {"type": "string", "description": "Skill name: lowercase letters and digits joined by single hyphens, e.g. weekly-report (at most 64 characters)."},
    "description": {"type": "string", "description": "One or two sentences on what the skill does and when to use it (at most 1024 characters)."},
    "content": {"type": "string", "description": "Markdown instructions to follow next time: steps, checks, templates and examples."}
  },
  "required": ["name", "description", "content"],
  "additionalProperties": false
}`)

// proposeSkillDef 声明 propose_skill。标为只读且显式限定 plugin_owned，杜绝泄漏到用户主对话或其他插件会话。
func proposeSkillDef() pluginapi.ToolDef {
	return pluginapi.ToolDef{
		Name:  ToolProposeSkill,
		Title: "Propose skill",
		Description: "Save a reusable way of working as a skill draft for yourself. Only works in Plume partner chats. " +
			"Use it after you have worked out a procedure the user is likely to need again. The draft stays inactive " +
			"until the user enables it (it shows above your chat box and on your Configure page); proposing the same " +
			"name again replaces the draft.",
		ReadOnly:     true,
		SessionScope: pluginapi.ToolSessionScopePluginOwned,
		InputSchema:  proposeSkillSchema,
	}
}

type proposeSkillInput struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Content     string `json:"content"`
}

// handleProposeSkill 把拍档提出的技能存成草稿，只接受「拍档」自己的私聊或群成员会话发起的调用。
func (p *botsPlugin) handleProposeSkill(ctx context.Context, run pluginsdk.ToolRun) (pluginapi.ToolResult, error) {
	fail := func(msg string) (pluginapi.ToolResult, error) {
		return pluginapi.ToolResult{Content: msg, IsError: true}, nil
	}
	host := run.Host
	if host == nil {
		return fail("host transport is not initialized")
	}
	bot, ok, err := p.botForSession(ctx, host, run.Call.SessionID)
	if err != nil {
		return fail("failed to read bot records: " + err.Error())
	}
	if !ok {
		return fail("propose_skill only works in a Plume partner chat")
	}
	var in proposeSkillInput
	if err := json.Unmarshal(run.Call.Input, &in); err != nil {
		return fail("invalid input: " + err.Error())
	}
	name := strings.TrimSpace(in.Name)
	if !validSkillName(name) {
		return fail("name must be lowercase letters and digits joined by single hyphens, at most 64 characters")
	}
	desc, content, why := cleanSkill(in.Description, in.Content)
	if why != "" {
		return fail(why)
	}
	p.opMu.Lock()
	err = saveDraft(p.workRoot(host), bot.ID, name, desc, content)
	p.opMu.Unlock()
	if err != nil {
		return fail("failed to save the skill draft: " + err.Error())
	}
	p.notifyChanged(ctx, cmp.Or(p.bindHost(nil), host), "")
	return pluginapi.ToolResult{Content: fmt.Sprintf("Saved the skill draft %q. It is not active yet: the user sees it above your chat box and decides whether to enable it.", name)}, nil
}

// botForSession 找出会话所属的拍档：它的私聊会话，或它在某个群里的成员会话。
func (p *botsPlugin) botForSession(ctx context.Context, host *pluginsdk.Host, sessionID string) (Bot, bool, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return Bot{}, false, nil
	}
	bots, err := p.loadRecords(ctx, host)
	if err != nil {
		return Bot{}, false, err
	}
	for _, b := range bots {
		if b.SessionID == sid {
			return b, true, nil
		}
	}
	groups, err := p.loadGroups(ctx, host)
	if err != nil {
		return Bot{}, false, err
	}
	for _, g := range groups {
		if m, ok := g.memberBySession(sid); ok {
			if i := indexOfBot(bots, m.BotID); i >= 0 {
				return bots[i], true, nil
			}
		}
	}
	return Bot{}, false, nil
}

// syncTools 按「至少有一个拍档」登记或撤下 propose_skill 与 remember。toolsMu 串行化整个读记录加同步的过程，
// 保证最后一次同步反映最新记录；清单里没有静态工具，所以从未登记过时不必发空列表。
func (p *botsPlugin) syncTools(ctx context.Context, host *pluginsdk.Host) {
	if host == nil {
		return
	}
	p.toolsMu.Lock()
	defer p.toolsMu.Unlock()
	bots, err := p.loadRecords(ctx, host)
	if err != nil {
		return
	}
	want := len(bots) > 0
	if want == p.toolsOn {
		return
	}
	var defs []pluginapi.ToolDef
	if want {
		defs = []pluginapi.ToolDef{proposeSkillDef(), rememberDef()}
	}
	if err := host.SyncTools(ctx, defs); err == nil {
		p.toolsOn = want
	}
}

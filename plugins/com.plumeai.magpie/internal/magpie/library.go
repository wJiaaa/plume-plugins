// library.go 负责读取 Magpie 分发的全局指令（AGENTS.md）、解析强类型 MCP 服务清单（mcp.json）与统计技能数量。
package magpie

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	// MaxInstructionsBytes 限制全局指令单次注入上限（100 KiB），超长按 UTF-8 边界截断。
	MaxInstructionsBytes = 100 * 1024
	// InstructionsSectionID 是通过 model.context 注入的系统提示词段落 ID。
	InstructionsSectionID = "magpieInstructions"
	// maxExternalMCPServers 与宿主 plume.mcp/sync 单插件上限保持一致。
	maxExternalMCPServers = 64
)

type promptSection struct {
	ID       string          `json:"id"`
	Category string          `json:"category,omitempty"`
	Text     string          `json:"text"`
	Files    json.RawMessage `json:"files,omitempty"`
}

type sectionMeta struct {
	ID       string `json:"id"`
	Category string `json:"category,omitempty"`
}

type modelContextPayload struct {
	Sections       []promptSection `json:"sections,omitempty"`
	SectionsMeta   []sectionMeta   `json:"sectionsMeta,omitempty"`
	InputTruncated bool            `json:"inputTruncated,omitempty"`
}

type modelContextPatch struct {
	Sections []promptSection `json:"sections"`
}

type modelContextDeltaPatch struct {
	AddSections    []promptSection `json:"addSections,omitempty"`
	RemoveSections []string        `json:"removeSections,omitempty"`
}

// ReadInstructions 实时读取 <dataDir>/AGENTS.md 并去除 BOM 与首尾空白；缺失时返回空串且不报错。
func ReadInstructions(dataDir string) (text string, truncated bool, err error) {
	path := InstructionsPath(dataDir)
	info, serr := os.Stat(path)
	if serr != nil {
		if errors.Is(serr, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("stat %s failed", InstructionsFileName)
	}
	if info.IsDir() {
		return "", false, nil
	}
	f, oerr := os.Open(path)
	if oerr != nil {
		return "", false, fmt.Errorf("open %s failed", InstructionsFileName)
	}
	defer f.Close()

	raw, rerr := io.ReadAll(io.LimitReader(f, MaxInstructionsBytes+1))
	if rerr != nil {
		return "", false, fmt.Errorf("read %s failed", InstructionsFileName)
	}
	if len(raw) > MaxInstructionsBytes {
		truncated = true
		raw = trimUTF8Prefix(raw[:MaxInstructionsBytes])
	}
	text = strings.TrimSpace(strings.TrimPrefix(string(raw), "\uFEFF"))
	return text, truncated, nil
}

// ApplyInstructionsPatch 将全局指令作为独立段落插入到第一段项目约定（category=="conventions"）之前，
// 确保项目约定始终排在后面并拥有更高优先级；若无项目约定则追加在末尾。
// 当宿主发送 v2.12 超限截断回退载荷（inputTruncated=true 且不含完整 sections）时，改用增量 removeSections/addSections 补丁，
// 严禁回传顶层 sections 覆盖清空宿主系统提示词段。
func ApplyInstructionsPatch(payload json.RawMessage, instructions string) (pluginapi.HookInterceptResponse, error) {
	var in modelContextPayload
	if len(bytes.TrimSpace(payload)) > 0 {
		if err := json.Unmarshal(payload, &in); err != nil {
			return pluginapi.HookInterceptResponse{Action: "continue"}, nil
		}
	}

	trimmed := strings.TrimSpace(instructions)
	if in.InputTruncated && len(in.Sections) == 0 {
		hasExisting := false
		for _, meta := range in.SectionsMeta {
			if meta.ID == InstructionsSectionID {
				hasExisting = true
				break
			}
		}
		if trimmed == "" {
			if !hasExisting {
				return pluginapi.HookInterceptResponse{Action: "continue"}, nil
			}
			patchRaw, err := json.Marshal(modelContextDeltaPatch{
				RemoveSections: []string{InstructionsSectionID},
			})
			if err != nil {
				return pluginapi.HookInterceptResponse{}, err
			}
			return pluginapi.HookInterceptResponse{Action: "continue", Patch: patchRaw}, nil
		}
		section := promptSection{
			ID:       InstructionsSectionID,
			Category: "instructions",
			Text: "<global_user_instructions>\n" +
				"User's global instructions shared from their Magpie library, across all projects and chats:\n" +
				trimmed + "\n</global_user_instructions>",
		}
		patchRaw, err := json.Marshal(modelContextDeltaPatch{
			RemoveSections: []string{InstructionsSectionID},
			AddSections:    []promptSection{section},
		})
		if err != nil {
			return pluginapi.HookInterceptResponse{}, err
		}
		return pluginapi.HookInterceptResponse{Action: "continue", Patch: patchRaw}, nil
	}

	filtered := make([]promptSection, 0, len(in.Sections)+1)
	removed := false
	for _, sec := range in.Sections {
		if sec.ID == InstructionsSectionID {
			removed = true
			continue
		}
		filtered = append(filtered, sec)
	}

	if trimmed == "" {
		if !removed {
			return pluginapi.HookInterceptResponse{Action: "continue"}, nil
		}
		patchRaw, err := json.Marshal(modelContextPatch{Sections: filtered})
		if err != nil {
			return pluginapi.HookInterceptResponse{}, err
		}
		return pluginapi.HookInterceptResponse{Action: "continue", Patch: patchRaw}, nil
	}

	section := promptSection{
		ID:       InstructionsSectionID,
		Category: "instructions",
		Text: "<global_user_instructions>\n" +
			"User's global instructions shared from their Magpie library, across all projects and chats:\n" +
			trimmed + "\n</global_user_instructions>",
	}

	insertAt := len(filtered)
	for i, sec := range filtered {
		if sec.Category == "conventions" {
			insertAt = i
			break
		}
	}
	updated := make([]promptSection, 0, len(filtered)+1)
	updated = append(updated, filtered[:insertAt]...)
	updated = append(updated, section)
	updated = append(updated, filtered[insertAt:]...)

	patchRaw, err := json.Marshal(modelContextPatch{Sections: updated})
	if err != nil {
		return pluginapi.HookInterceptResponse{}, err
	}
	return pluginapi.HookInterceptResponse{Action: "continue", Patch: patchRaw}, nil
}

// ReadMCPServers 读取并解析 <dataDir>/mcp.json（Claude mcpServers 格式）为强类型 MCPServerSpec 切片。
// - 文件不存在时返回空切片与 ok=true（清空已同步条目）；
// - 文件不可读或顶层 JSON 损坏时返回 ok=false 且不泄露原始内容（调用方应跳过同步以保留宿主快照与 OAuth 令牌）；
// - 单条服务定义非法时跳过该条并记录脱敏告警，不影响其余合法服务。
func ReadMCPServers(dataDir string) (servers []pluginapi.MCPServerSpec, ok bool, warnings []string) {
	path := MCPConfigPath(dataDir)
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []pluginapi.MCPServerSpec{}, true, nil
		}
		return nil, false, []string{"unable to read " + MCPFileName}
	}
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")))
	if len(trimmed) == 0 {
		return []pluginapi.MCPServerSpec{}, true, nil
	}

	var root map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &root); err != nil || root == nil {
		return nil, false, []string{MCPFileName + " is not valid JSON"}
	}

	rawServers, exists := root["mcpServers"]
	if !exists || len(bytes.TrimSpace(rawServers)) == 0 || bytes.Equal(bytes.TrimSpace(rawServers), []byte("null")) {
		return []pluginapi.MCPServerSpec{}, true, nil
	}
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(rawServers, &entries); err != nil || entries == nil {
		return nil, false, []string{MCPFileName + " has invalid mcpServers object"}
	}

	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]pluginapi.MCPServerSpec, 0, min(len(names), maxExternalMCPServers))
	seen := make(map[string]struct{}, len(names))
	for _, rawName := range names {
		if len(out) >= maxExternalMCPServers {
			warnings = append(warnings, fmt.Sprintf("mcp server count exceeds %d limit; remaining entries skipped", maxExternalMCPServers))
			break
		}
		name := strings.TrimSpace(rawName)
		if name == "" || strings.ContainsAny(name, "\r\n\t") {
			warnings = append(warnings, "skipped mcp server with invalid name")
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		spec, serr := parseClaudeMCPServer(name, entries[rawName])
		if serr != nil {
			warnings = append(warnings, fmt.Sprintf("skipped invalid mcp server %q: %s", name, serr.Error()))
			continue
		}
		seen[name] = struct{}{}
		out = append(out, spec)
	}
	return out, true, warnings
}

type rawClaudeMCPServer struct {
	Type          string            `json:"type"`
	Transport     string            `json:"transport"`
	Command       string            `json:"command"`
	Args          []string          `json:"args"`
	Env           map[string]string `json:"env"`
	URL           string            `json:"url"`
	Headers       map[string]string `json:"headers"`
	Enabled       *bool             `json:"enabled"`
	Disabled      *bool             `json:"disabled"`
	TrustReadOnly bool              `json:"trustReadOnly"`
}

func parseClaudeMCPServer(name string, raw json.RawMessage) (pluginapi.MCPServerSpec, error) {
	var item rawClaudeMCPServer
	if err := json.Unmarshal(raw, &item); err != nil {
		return pluginapi.MCPServerSpec{}, errors.New("entry must be a JSON object")
	}

	kind := strings.ToLower(strings.TrimSpace(cmp.Or(item.Transport, item.Type)))
	cmd := strings.TrimSpace(item.Command)
	rawURL := strings.TrimSpace(item.URL)

	var transport string
	switch kind {
	case "":
		switch {
		case cmd != "":
			transport = "stdio"
		case rawURL != "":
			transport = "http"
		default:
			return pluginapi.MCPServerSpec{}, errors.New("missing command or url")
		}
	case "stdio":
		transport = "stdio"
	case "http", "streamable-http", "streamablehttp", "streamable_http":
		transport = "http"
	case "sse":
		transport = "sse"
	default:
		return pluginapi.MCPServerSpec{}, fmt.Errorf("unsupported transport %q", kind)
	}

	var enabled *bool
	if item.Enabled != nil {
		v := *item.Enabled
		enabled = &v
	} else if item.Disabled != nil {
		v := !*item.Disabled
		enabled = &v
	}

	spec := pluginapi.MCPServerSpec{
		Name:          name,
		Transport:     transport,
		Enabled:       enabled,
		TrustReadOnly: item.TrustReadOnly,
	}
	if transport == "stdio" {
		if cmd == "" {
			return pluginapi.MCPServerSpec{}, errors.New("stdio server requires command")
		}
		spec.Command = cmd
		if len(item.Args) > 0 {
			spec.Args = append([]string(nil), item.Args...)
		}
		if len(item.Env) > 0 {
			spec.Env = make(map[string]string, len(item.Env))
			for k, v := range item.Env {
				if tk := strings.TrimSpace(k); tk != "" {
					spec.Env[tk] = v
				}
			}
		}
		return spec, nil
	}

	if rawURL == "" {
		return pluginapi.MCPServerSpec{}, errors.New("remote server requires url")
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return pluginapi.MCPServerSpec{}, errors.New("remote server url must use http or https")
	}
	spec.URL = rawURL
	if len(item.Headers) > 0 {
		spec.Headers = make(map[string]string, len(item.Headers))
		for k, v := range item.Headers {
			if tk := strings.TrimSpace(k); tk != "" {
				spec.Headers[tk] = v
			}
		}
	}
	return spec, nil
}

// CountSkills 统计 <dataDir>/skills 下含 SKILL.md 的技能子目录数量（兼容一级目录软链）。
func CountSkills(dataDir string) int {
	entries, err := os.ReadDir(SkillsDir(dataDir))
	if err != nil {
		return 0
	}
	count := 0
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		dirPath := filepath.Join(SkillsDir(dataDir), name)
		st, err := os.Stat(dirPath)
		if err != nil || !st.IsDir() {
			continue
		}
		if fi, serr := os.Stat(filepath.Join(dirPath, "SKILL.md")); serr == nil && !fi.IsDir() {
			count++
		}
	}
	return count
}

func trimUTF8Prefix(b []byte) []byte {
	for len(b) > 0 && !utf8.Valid(b) {
		b = b[:len(b)-1]
	}
	return b
}

// memory.go 保存每个拍档自己的长期记忆：存在插件 KV 里，经 model.context 贡献注入给该拍档会话，
// 不经过核心的项目记忆，也不和别的拍档或普通会话共用。
// 拍档用 remember 工具记下、改掉或忘掉一条；配置页经 bots.memory.* 查看和修改，也能整个关掉。
package bots

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	memoryKVPrefix   = "bots.memory.v1."
	maxMemoryEntries = 100
	maxMemoryRunes   = 500

	memoryOpAdd    = "add"
	memoryOpEdit   = "edit"
	memoryOpDelete = "delete"
)

type memoryDoc struct {
	Entries []string `json:"entries"`
}

// MemoryState 是 bots.memory.* 的返回值：Enabled 为 false 表示用户在配置页关掉了它的记忆。
type MemoryState struct {
	Enabled bool     `json:"enabled"`
	Entries []string `json:"entries"`
}

// memoryArgs 是 bots.memory.set 的请求体。Index 与 Old 一起指定要改或删的那一条，
// Old 用来确认序号没有因为拍档刚记下新内容而错位。
type memoryArgs struct {
	ID    string `json:"id"`
	Op    string `json:"op"`
	Index int    `json:"index"`
	Old   string `json:"old,omitempty"`
	Text  string `json:"text,omitempty"`
}

func memoryKey(botID string) string { return memoryKVPrefix + botID }

func (p *botsPlugin) loadMemory(ctx context.Context, host *pluginsdk.Host, botID string) ([]string, error) {
	raw, found, err := p.kv.get(ctx, host, memoryKey(botID))
	if err != nil || !found || len(bytes.TrimSpace(raw)) == 0 {
		return nil, err
	}
	var doc memoryDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, pluginapi.NewError(pluginapi.CodeHandlerError, "bot memory is corrupted: "+err.Error())
	}
	return doc.Entries, nil
}

func (p *botsPlugin) saveMemory(ctx context.Context, host *pluginsdk.Host, botID string, entries []string) error {
	if len(entries) == 0 {
		return p.kv.delete(ctx, host, memoryKey(botID))
	}
	return p.kv.set(ctx, host, memoryKey(botID), memoryDoc{Entries: entries})
}

// cleanMemoryEntry 把一条记忆压成单行并检查长度；空串表示没有内容。
func cleanMemoryEntry(raw string) (string, error) {
	text := singleLine(raw)
	if utf8.RuneCountInString(text) > maxMemoryRunes {
		return "", invalid(fmt.Sprintf("an entry must be at most %d characters", maxMemoryRunes))
	}
	return text, nil
}

// sameMemory 判断两条记忆是否说的是同一件事：忽略大小写、空白和列表符号。
func sameMemory(a, b string) bool {
	norm := func(s string) string {
		s = strings.TrimLeft(strings.TrimSpace(s), "-*• ")
		return strings.ToLower(strings.Join(strings.Fields(s), " "))
	}
	return norm(a) == norm(b)
}

func indexOfMemory(entries []string, text string) int {
	for i, e := range entries {
		if sameMemory(e, text) {
			return i
		}
	}
	return -1
}

// addMemory 追加一条；已经记得同样的内容时原样返回，记满时报错。
func addMemory(entries []string, text string) ([]string, bool, error) {
	if indexOfMemory(entries, text) >= 0 {
		return entries, false, nil
	}
	if len(entries) >= maxMemoryEntries {
		return entries, false, invalid(fmt.Sprintf("memory is full (%d entries); replace or forget an old entry first", maxMemoryEntries))
	}
	return append(entries[:len(entries):len(entries)], text), true, nil
}

// applyMemoryArgs 执行配置页的一次增删改，返回新的记忆列表。
func applyMemoryArgs(entries []string, in memoryArgs) ([]string, error) {
	text, err := cleanMemoryEntry(in.Text)
	if err != nil {
		return nil, err
	}
	if in.Op == memoryOpAdd {
		if text == "" {
			return nil, invalid("text is required")
		}
		next, _, err := addMemory(entries, text)
		return next, err
	}
	if in.Op != memoryOpEdit && in.Op != memoryOpDelete {
		return nil, invalid("op must be add, edit or delete")
	}
	if in.Index < 0 || in.Index >= len(entries) || entries[in.Index] != in.Old {
		return nil, pluginapi.NewError(pluginapi.CodeBusy, "memory changed in the meantime, reload and try again")
	}
	rest := append(entries[:in.Index:in.Index], entries[in.Index+1:]...)
	if in.Op == memoryOpDelete || text == "" {
		return rest, nil
	}
	if indexOfMemory(rest, text) >= 0 {
		return rest, nil
	}
	next := append(entries[:in.Index:in.Index], text)
	return append(next, entries[in.Index+1:]...), nil
}

// rpcMemory 返回拍档的记忆与开关状态。
func (p *botsPlugin) rpcMemory(ctx context.Context, host *pluginsdk.Host, raw json.RawMessage) (MemoryState, error) {
	var in idArgs
	if err := decodeArgs(raw, &in); err != nil {
		return MemoryState{}, err
	}
	b, err := p.findBot(ctx, host, in.ID)
	if err != nil {
		return MemoryState{}, err
	}
	entries, err := p.loadMemory(ctx, host, b.ID)
	if err != nil {
		return MemoryState{}, err
	}
	return MemoryState{Enabled: !b.MemoryOff, Entries: nonNil(entries)}, nil
}

// rpcMemorySet 执行配置页的一次增删改，并刷新插件 KV 记忆，下一轮 model.context 拦截立即生效。
func (p *botsPlugin) rpcMemorySet(ctx context.Context, host *pluginsdk.Host, raw json.RawMessage) (MemoryState, error) {
	var in memoryArgs
	if err := decodeArgs(raw, &in); err != nil {
		return MemoryState{}, err
	}
	p.opMu.Lock()
	defer p.opMu.Unlock()
	b, err := p.findBot(ctx, host, in.ID)
	if err != nil {
		return MemoryState{}, err
	}
	entries, err := p.loadMemory(ctx, host, b.ID)
	if err != nil {
		return MemoryState{}, err
	}
	next, err := applyMemoryArgs(entries, in)
	if err != nil {
		return MemoryState{}, err
	}
	if err := p.commitMemory(ctx, host, b, next); err != nil {
		return MemoryState{}, err
	}
	return MemoryState{Enabled: !b.MemoryOff, Entries: nonNil(next)}, nil
}

// commitMemory 持久化拍档私人记忆并确保其主目录配置存在；调用方须持有 opMu。
func (p *botsPlugin) commitMemory(ctx context.Context, host *pluginsdk.Host, b Bot, entries []string) error {
	if err := p.saveMemory(ctx, host, b.ID, entries); err != nil {
		return err
	}
	_, err := writeHome(p.workRoot(host), b)
	return err
}

var rememberSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "entry": {"type": "string", "description": "One thing to remember, written as a short standalone fact (at most 500 characters). Leave it empty together with replace to forget that entry."},
    "replace": {"type": "string", "description": "Optional: the text of an entry you remember now. It is updated to entry, or forgotten when entry is empty."}
  },
  "additionalProperties": false
}`)

// rememberDef 声明 remember。标为只读且显式限定 plugin_owned，杜绝泄漏到用户主对话或其他插件会话。
func rememberDef() pluginapi.ToolDef {
	return pluginapi.ToolDef{
		Name:  ToolRemember,
		Title: "Remember",
		Description: "Keep something in your long-term memory for future chats: the user's preferences, agreements, facts about them " +
			"or pitfalls worth avoiding, one fact per entry. Only works in Plume partner chats. What you remember is listed in " +
			"your instructions from the next turn on. Use replace to update or forget an entry that is wrong or outdated.",
		ReadOnly:     true,
		SessionScope: pluginapi.ToolSessionScopePluginOwned,
		InputSchema:  rememberSchema,
	}
}

type rememberInput struct {
	Entry   string `json:"entry"`
	Replace string `json:"replace"`
}

// handleRemember 记下、更新或忘掉一条记忆，只接受拍档自己的私聊或群成员会话发起的调用。
func (p *botsPlugin) handleRemember(ctx context.Context, run pluginsdk.ToolRun) (pluginapi.ToolResult, error) {
	fail := func(msg string) (pluginapi.ToolResult, error) {
		return pluginapi.ToolResult{Content: msg, IsError: true}, nil
	}
	host := run.Host
	if host == nil {
		return fail("host transport is not initialized")
	}
	var in rememberInput
	if err := json.Unmarshal(run.Call.Input, &in); err != nil {
		return fail("invalid input: " + err.Error())
	}
	entry, err := cleanMemoryEntry(in.Entry)
	if err != nil {
		return fail(err.Error())
	}
	replace := singleLine(in.Replace)
	if entry == "" && replace == "" {
		return fail("entry is required")
	}
	changed, msg, err := p.remember(ctx, host, run.Call.SessionID, entry, replace)
	if err != nil {
		return fail(err.Error())
	}
	if changed {
		p.notifyChanged(ctx, cmp.Or(p.bindHost(nil), host), "")
	}
	return pluginapi.ToolResult{Content: msg}, nil
}

// remember 在 opMu 内找出会话所属的拍档并改它的记忆；返回是否有改动和给模型看的结果。
func (p *botsPlugin) remember(ctx context.Context, host *pluginsdk.Host, sessionID, entry, replace string) (bool, string, error) {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	b, ok, err := p.botForSession(ctx, host, sessionID)
	switch {
	case err != nil:
		return false, "", fmt.Errorf("failed to read partner records: %w", err)
	case !ok:
		return false, "", errors.New("remember only works in a Plume partner chat")
	case b.MemoryOff:
		return false, "", errors.New("the user turned off your memory, so nothing was saved; do not try to remember things across chats")
	}
	entries, err := p.loadMemory(ctx, host, b.ID)
	if err != nil {
		return false, "", fmt.Errorf("failed to read memory: %w", err)
	}
	next, msg, err := rememberChange(entries, entry, replace)
	if err != nil || next == nil {
		return false, msg, err
	}
	if err := p.commitMemory(ctx, host, b, next); err != nil {
		return false, "", fmt.Errorf("failed to save memory: %w", err)
	}
	return true, msg, nil
}

// rememberChange 计算 remember 的结果；返回的列表为 nil 表示没有改动。
func rememberChange(entries []string, entry, replace string) ([]string, string, error) {
	if replace == "" {
		next, added, err := addMemory(entries, entry)
		switch {
		case err != nil:
			return nil, "", err
		case !added:
			return nil, "You already remember this.", nil
		}
		return next, "Remembered. It is listed in your instructions from the next turn on.", nil
	}
	i := indexOfMemory(entries, replace)
	if i < 0 {
		return nil, "", invalid("no remembered entry matches replace; it must repeat an entry from your memory")
	}
	rest := append(entries[:i:i], entries[i+1:]...)
	if entry == "" {
		return nonNil(rest), "Forgot that entry.", nil
	}
	if indexOfMemory(rest, entry) >= 0 {
		return nonNil(rest), "Updated: the new text was already remembered, so the old entry was removed.", nil
	}
	next := append(entries[:i:i], entry)
	return append(next, entries[i+1:]...), "Updated that entry.", nil
}

// findBot 读出一个拍档的记录，不存在时返回 NotFound。
func (p *botsPlugin) findBot(ctx context.Context, host *pluginsdk.Host, id string) (Bot, error) {
	bots, err := p.loadRecords(ctx, host)
	if err != nil {
		return Bot{}, err
	}
	i := indexOfBot(bots, strings.TrimSpace(id))
	if i < 0 {
		return Bot{}, pluginapi.NewError(pluginapi.CodeNotFound, "bot not found")
	}
	return bots[i], nil
}

func nonNil(entries []string) []string {
	if entries == nil {
		return []string{}
	}
	return entries
}

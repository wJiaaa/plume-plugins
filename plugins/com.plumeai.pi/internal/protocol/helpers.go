// helpers.go 为 Pi --mode rpc 常用命令提供强类型请求与响应编解码封装。
package protocol

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// GetState 查询当前 Pi 会话状态（含 sessionId、sessionFile、当前模型与思考等级）。
func (c *Client) GetState(ctx context.Context, timeout time.Duration) (PiSessionState, error) {
	resp, err := c.Request(ctx, map[string]any{"type": CmdGetState}, timeout)
	if err != nil {
		return PiSessionState{}, err
	}
	var out PiSessionState
	if err := json.Unmarshal(resp.Data, &out); err != nil {
		return PiSessionState{}, fmt.Errorf("decode get_state: %w", err)
	}
	return out, nil
}

// GetAvailableModels 查询 Pi 当前已配置的全部可用模型列表。
func (c *Client) GetAvailableModels(ctx context.Context, timeout time.Duration) ([]PiModel, error) {
	resp, err := c.Request(ctx, map[string]any{"type": CmdGetAvailableModels}, timeout)
	if err != nil {
		return nil, err
	}
	var out struct {
		Models []PiModel `json:"models"`
	}
	if err := json.Unmarshal(resp.Data, &out); err != nil {
		return nil, fmt.Errorf("decode get_available_models: %w", err)
	}
	return out.Models, nil
}

// GetAvailableThinkingLevels 查询当前模型支持的思考等级列表。
func (c *Client) GetAvailableThinkingLevels(ctx context.Context, timeout time.Duration) ([]string, error) {
	resp, err := c.Request(ctx, map[string]any{"type": CmdGetAvailableThinkingLevels}, timeout)
	if err != nil {
		return nil, err
	}
	var out struct {
		Levels []string `json:"levels"`
	}
	if err := json.Unmarshal(resp.Data, &out); err != nil {
		return nil, fmt.Errorf("decode get_available_thinking_levels: %w", err)
	}
	return out.Levels, nil
}

// GetCommands 查询当前目录下可发现的扩展命令、Prompt 模板与技能斜杠命令。
func (c *Client) GetCommands(ctx context.Context, timeout time.Duration) ([]PiSlashCommand, error) {
	resp, err := c.Request(ctx, map[string]any{"type": CmdGetCommands}, timeout)
	if err != nil {
		return nil, err
	}
	var out struct {
		Commands []PiSlashCommand `json:"commands"`
	}
	if err := json.Unmarshal(resp.Data, &out); err != nil {
		return nil, fmt.Errorf("decode get_commands: %w", err)
	}
	return out.Commands, nil
}

// SetModel 在会话内切换指定供应商与模型 ID。
func (c *Client) SetModel(ctx context.Context, provider, modelID string, timeout time.Duration) (PiModel, error) {
	resp, err := c.Request(ctx, map[string]any{
		"type":     CmdSetModel,
		"provider": strings.TrimSpace(provider),
		"modelId":  strings.TrimSpace(modelID),
	}, timeout)
	if err != nil {
		return PiModel{}, err
	}
	var out PiModel
	if len(resp.Data) > 0 {
		_ = json.Unmarshal(resp.Data, &out)
	}
	return out, nil
}

// SetThinkingLevel 切换当前会话思考等级。
func (c *Client) SetThinkingLevel(ctx context.Context, level string, timeout time.Duration) error {
	_, err := c.Request(ctx, map[string]any{
		"type":  CmdSetThinkingLevel,
		"level": strings.TrimSpace(level),
	}, timeout)
	return err
}

// Prompt 发送用户消息（可选携带图片与流式排队策略）并返回 disposition（"started" | "queued" | "handled"）。
func (c *Client) Prompt(ctx context.Context, message string, images []PiImageContent, streamingBehavior string, timeout time.Duration) (PromptResponseData, error) {
	req := map[string]any{
		"type":    CmdPrompt,
		"message": message,
	}
	if len(images) > 0 {
		req["images"] = images
	}
	if sb := strings.TrimSpace(streamingBehavior); sb != "" {
		req["streamingBehavior"] = sb
	}
	resp, err := c.Request(ctx, req, timeout)
	if err != nil {
		return PromptResponseData{}, err
	}
	var out PromptResponseData
	if len(resp.Data) > 0 {
		if err := json.Unmarshal(resp.Data, &out); err != nil {
			return PromptResponseData{}, fmt.Errorf("decode prompt response: %w", err)
		}
	}
	return out, nil
}

// Steer 在运行中回合注入实时插话指令。
func (c *Client) Steer(ctx context.Context, message string, images []PiImageContent, timeout time.Duration) (string, error) {
	req := map[string]any{
		"type":    CmdSteer,
		"message": message,
	}
	if len(images) > 0 {
		req["images"] = images
	}
	resp, err := c.Request(ctx, req, timeout)
	if err != nil {
		return "", err
	}
	var out struct {
		Disposition string `json:"disposition"`
	}
	if len(resp.Data) > 0 {
		_ = json.Unmarshal(resp.Data, &out)
	}
	return out.Disposition, nil
}

// ClearQueue 清空待投递的 steer 与 followUp 队列。
func (c *Client) ClearQueue(ctx context.Context, timeout time.Duration) error {
	_, err := c.Request(ctx, map[string]any{"type": CmdClearQueue}, timeout)
	return err
}

// Abort 中止当前运行中的回合。
func (c *Client) Abort(ctx context.Context, timeout time.Duration) error {
	_, err := c.Request(ctx, map[string]any{"type": CmdAbort}, timeout)
	return err
}

// Compact 手动压缩会话上下文。
func (c *Client) Compact(ctx context.Context, customInstructions string, timeout time.Duration) (PiCompactionResult, error) {
	req := map[string]any{"type": CmdCompact}
	if ci := strings.TrimSpace(customInstructions); ci != "" {
		req["customInstructions"] = ci
	}
	resp, err := c.Request(ctx, req, timeout)
	if err != nil {
		return PiCompactionResult{}, err
	}
	var out PiCompactionResult
	if len(resp.Data) > 0 {
		if err := json.Unmarshal(resp.Data, &out); err != nil {
			return PiCompactionResult{}, fmt.Errorf("decode compact response: %w", err)
		}
	}
	return out, nil
}

// GetSessionStats 获取当前会话 Token、费用与上下文窗口占用统计。
func (c *Client) GetSessionStats(ctx context.Context, timeout time.Duration) (PiSessionStats, error) {
	resp, err := c.Request(ctx, map[string]any{"type": CmdGetSessionStats}, timeout)
	if err != nil {
		return PiSessionStats{}, err
	}
	var out PiSessionStats
	if err := json.Unmarshal(resp.Data, &out); err != nil {
		return PiSessionStats{}, fmt.Errorf("decode get_session_stats: %w", err)
	}
	return out, nil
}

// GetForkMessages 查询当前分支上所有可供分叉的用户消息节点。
func (c *Client) GetForkMessages(ctx context.Context, timeout time.Duration) ([]PiForkMessage, error) {
	resp, err := c.Request(ctx, map[string]any{"type": CmdGetForkMessages}, timeout)
	if err != nil {
		return nil, err
	}
	var out struct {
		Messages []PiForkMessage `json:"messages"`
	}
	if err := json.Unmarshal(resp.Data, &out); err != nil {
		return nil, fmt.Errorf("decode get_fork_messages: %w", err)
	}
	return out.Messages, nil
}

// GetEntries 按追加顺序拉取会话树记录与当前 leafId。
func (c *Client) GetEntries(ctx context.Context, since string, timeout time.Duration) ([]PiSessionEntry, string, error) {
	req := map[string]any{"type": CmdGetEntries}
	if s := strings.TrimSpace(since); s != "" {
		req["since"] = s
	}
	resp, err := c.Request(ctx, req, timeout)
	if err != nil {
		return nil, "", err
	}
	var out struct {
		Entries []PiSessionEntry `json:"entries"`
		LeafID  string           `json:"leafId"`
	}
	if err := json.Unmarshal(resp.Data, &out); err != nil {
		return nil, "", fmt.Errorf("decode get_entries: %w", err)
	}
	return out.Entries, out.LeafID, nil
}

// Fork 从指定用户消息节点分叉出新会话（停在该用户消息之前）。
func (c *Client) Fork(ctx context.Context, entryID string, timeout time.Duration) (cancelled bool, text string, err error) {
	resp, err := c.Request(ctx, map[string]any{
		"type":    CmdFork,
		"entryId": strings.TrimSpace(entryID),
	}, timeout)
	if err != nil {
		return false, "", err
	}
	var out struct {
		Text      string `json:"text"`
		Cancelled bool   `json:"cancelled"`
	}
	if len(resp.Data) > 0 {
		_ = json.Unmarshal(resp.Data, &out)
	}
	return out.Cancelled, out.Text, nil
}

// Clone 将当前活跃分支在当前位置完整复制为新会话文件。
func (c *Client) Clone(ctx context.Context, timeout time.Duration) (cancelled bool, err error) {
	resp, err := c.Request(ctx, map[string]any{"type": CmdClone}, timeout)
	if err != nil {
		return false, err
	}
	var out struct {
		Cancelled bool `json:"cancelled"`
	}
	if len(resp.Data) > 0 {
		_ = json.Unmarshal(resp.Data, &out)
	}
	return out.Cancelled, nil
}

// SwitchSession 切换当前 RPC 进程加载的会话文件。
func (c *Client) SwitchSession(ctx context.Context, sessionPath string, timeout time.Duration) (cancelled bool, err error) {
	resp, err := c.Request(ctx, map[string]any{
		"type":        CmdSwitchSession,
		"sessionPath": strings.TrimSpace(sessionPath),
	}, timeout)
	if err != nil {
		return false, err
	}
	var out struct {
		Cancelled bool `json:"cancelled"`
	}
	if len(resp.Data) > 0 {
		_ = json.Unmarshal(resp.Data, &out)
	}
	return out.Cancelled, nil
}

// NewSession 开启全新空会话。
func (c *Client) NewSession(ctx context.Context, parentSession string, timeout time.Duration) (cancelled bool, err error) {
	req := map[string]any{"type": CmdNewSession}
	if p := strings.TrimSpace(parentSession); p != "" {
		req["parentSession"] = p
	}
	resp, err := c.Request(ctx, req, timeout)
	if err != nil {
		return false, err
	}
	var out struct {
		Cancelled bool `json:"cancelled"`
	}
	if len(resp.Data) > 0 {
		_ = json.Unmarshal(resp.Data, &out)
	}
	return out.Cancelled, nil
}

// SetSessionName 为当前 Pi 会话设置展示名称。
func (c *Client) SetSessionName(ctx context.Context, name string, timeout time.Duration) error {
	_, err := c.Request(ctx, map[string]any{
		"type": CmdSetSessionName,
		"name": strings.TrimSpace(name),
	}, timeout)
	return err
}

// GetLastAssistantText 获取最后一条包含正文文本的助手回复。
func (c *Client) GetLastAssistantText(ctx context.Context, timeout time.Duration) (string, error) {
	resp, err := c.Request(ctx, map[string]any{"type": CmdGetLastAssistantText}, timeout)
	if err != nil {
		return "", err
	}
	var out struct {
		Text *string `json:"text"`
	}
	if len(resp.Data) > 0 {
		if err := json.Unmarshal(resp.Data, &out); err != nil {
			return "", fmt.Errorf("decode get_last_assistant_text: %w", err)
		}
	}
	if out.Text == nil {
		return "", nil
	}
	return *out.Text, nil
}

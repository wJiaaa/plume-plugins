// Package enginekit 提供面向外部 CLI 智能体引擎插件（Codex、ACP 家族及未来外部 CLI）的 L1 通用底座：
// 受控 process.stdio 桥接与进程池、审批路径归一化与敏感目录硬拦截、会话存储与 state.sync 清理、
// 提示词拼装与动作路由、带 Force 穿透的模型目录缓存以及标准原生设置页/手动配额表盘构建器。
//
// stdio.go 实现 process.stdio 受控桥接适配、180 KiB 分片退避写入、危险参数剥离与流解码辅助。
package enginekit

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	defaultWriteMaxRetries      = 4
	defaultWriteRetryBase       = 50 * time.Millisecond
	defaultWriteRetryMaxBackoff = 200 * time.Millisecond
	defaultWriteRetryMaxWait    = 2 * time.Second
)

// ResolveResult 描述 process.stdio/resolve 的完整返回结果（含宿主下发的只读受保护目录列表）。
type ResolveResult struct {
	Found         bool     `json:"found"`
	Path          string   `json:"path,omitempty"`
	Fingerprint   string   `json:"fingerprint,omitempty"`
	SSHEnvVar     string   `json:"sshEnvVar,omitempty"`
	Platform      string   `json:"platform,omitempty"`
	ProtectedDirs []string `json:"protectedDirs,omitempty"`
}

// StdioBridge 抽象宿主受控子进程 stdio 能力，便于生产接入 pluginsdk.Host 与单测注入假实现。
type StdioBridge interface {
	Resolve(ctx context.Context, req pluginsdk.ProcessResolveRequest) (ResolveResult, error)
	Spawn(ctx context.Context, req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error)
	Write(ctx context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error)
	CloseStdin(ctx context.Context, procID string) error
	Kill(ctx context.Context, procID string, force bool) (pluginsdk.ProcessKillResult, error)
	OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func()
}

// HostStdioBridge 将可动态绑定的 *pluginsdk.Host 适配为线程安全的 StdioBridge。
type HostStdioBridge struct {
	mu   sync.RWMutex
	host *pluginsdk.Host
}

// NewHostStdioBridge 构造面向 *pluginsdk.Host 的受控 stdio 桥接器。
func NewHostStdioBridge(host *pluginsdk.Host) *HostStdioBridge {
	return &HostStdioBridge{host: host}
}

// BindHost 更新当前活跃的宿主通信句柄。
func (b *HostStdioBridge) BindHost(host *pluginsdk.Host) {
	if b == nil || host == nil {
		return
	}
	b.mu.Lock()
	b.host = host
	b.mu.Unlock()
}

// Host 返回当前绑定的宿主句柄。
func (b *HostStdioBridge) Host() *pluginsdk.Host {
	if b == nil {
		return nil
	}
	b.mu.RLock()
	h := b.host
	b.mu.RUnlock()
	return h
}

// Resolve 探测白名单二进制路径、指纹与宿主受保护目录列表。
func (b *HostStdioBridge) Resolve(ctx context.Context, req pluginsdk.ProcessResolveRequest) (ResolveResult, error) {
	h := b.Host()
	if h == nil {
		return ResolveResult{}, errors.New("enginekit: host transport is not bound")
	}
	if strings.TrimSpace(req.Binary) == "" {
		return ResolveResult{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "process.stdio resolve requires binary")
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return ResolveResult{}, err
	}
	res, err := h.Capability(ctx, pluginapi.CapProcessStdio, "resolve", "", "", payload)
	if err != nil {
		return ResolveResult{}, err
	}
	var out ResolveResult
	if err := json.Unmarshal(res.Data, &out); err != nil {
		return ResolveResult{}, err
	}
	return out, nil
}

// Spawn 拉起受控子进程（直接支持 v2.2 ProcessSpawnRequest.TempDirSeedFiles）。
func (b *HostStdioBridge) Spawn(ctx context.Context, req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	h := b.Host()
	if h == nil {
		return pluginsdk.ProcessSpawnResult{}, errors.New("enginekit: host transport is not bound")
	}
	return h.ProcessStdio().Spawn(ctx, req)
}

// Write 向受控子进程 stdin 写入单块字节。
func (b *HostStdioBridge) Write(ctx context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error) {
	h := b.Host()
	if h == nil {
		return pluginsdk.ProcessWriteResult{}, errors.New("enginekit: host transport is not bound")
	}
	return h.ProcessStdio().Write(ctx, procID, data)
}

// CloseStdin 关闭指定受控子进程的 stdin 管道。
func (b *HostStdioBridge) CloseStdin(ctx context.Context, procID string) error {
	h := b.Host()
	if h == nil {
		return errors.New("enginekit: host transport is not bound")
	}
	return h.ProcessStdio().CloseStdin(ctx, procID)
}

// Kill 终止指定受控子进程。
func (b *HostStdioBridge) Kill(ctx context.Context, procID string, force bool) (pluginsdk.ProcessKillResult, error) {
	h := b.Host()
	if h == nil {
		return pluginsdk.ProcessKillResult{}, errors.New("enginekit: host transport is not bound")
	}
	return h.ProcessStdio().Kill(ctx, procID, force)
}

// OnEvent 为指定 procID 注册同步保序的 stdio 事件监听。
func (b *HostStdioBridge) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	h := b.Host()
	if h == nil {
		return func() {}
	}
	return h.ProcessStdio().OnEvent(procID, fn)
}

// DecodeStdioChunk 按优先级解码 process.stdio_event 中的原始字节载荷。
func DecodeStdioChunk(ev pluginapi.ProcessStdioEvent, preferBase64 bool) []byte {
	if preferBase64 {
		if ev.DataBase64 != "" {
			if raw, err := base64.StdEncoding.DecodeString(ev.DataBase64); err == nil {
				return raw
			}
		}
		if ev.Text != "" {
			return []byte(ev.Text)
		}
		return nil
	}
	if ev.Text != "" {
		return []byte(ev.Text)
	}
	if ev.DataBase64 != "" {
		if raw, err := base64.StdEncoding.DecodeString(ev.DataBase64); err == nil {
			return raw
		}
	}
	return nil
}

// WriteRetryOptions 配置分片写入遇到限流/忙碌错误时的退避重试参数。
type WriteRetryOptions struct {
	ChunkBytes  int
	MaxRetries  int
	BaseBackoff time.Duration
	MaxBackoff  time.Duration
	MaxWait     time.Duration
}

// WriteChunked 按 MaxStdioChunkBytes（180 KiB）分片顺序写入子进程 stdin，
// 遇 CodeQuotaExceeded/CodeBusy 按 RetryAfterMs 或指数退避重试；若已写出部分分片后失败返回 partial=true。
func WriteChunked(
	ctx context.Context,
	bridge StdioBridge,
	procID string,
	data []byte,
	closedCh <-chan struct{},
	opts WriteRetryOptions,
) (partial bool, err error) {
	if bridge == nil || procID == "" {
		return false, errors.New("enginekit: WriteChunked requires bridge and procID")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	chunkSize := opts.ChunkBytes
	if chunkSize <= 0 || chunkSize > pluginapi.MaxStdioChunkBytes {
		chunkSize = pluginapi.MaxStdioChunkBytes
	}
	maxRetries := opts.MaxRetries
	if maxRetries <= 0 {
		maxRetries = defaultWriteMaxRetries
	}
	baseBackoff := opts.BaseBackoff
	if baseBackoff <= 0 {
		baseBackoff = defaultWriteRetryBase
	}
	maxBackoff := opts.MaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = defaultWriteRetryMaxBackoff
	}
	maxWait := opts.MaxWait
	if maxWait <= 0 {
		maxWait = defaultWriteRetryMaxWait
	}

	for offset := 0; offset < len(data); {
		end := offset + chunkSize
		if end > len(data) {
			end = len(data)
		}
		if werr := writeSingleChunkWithRetry(ctx, bridge, procID, data[offset:end], closedCh, maxRetries, baseBackoff, maxBackoff, maxWait); werr != nil {
			return offset > 0, werr
		}
		offset = end
	}
	return false, nil
}

func writeSingleChunkWithRetry(
	ctx context.Context,
	bridge StdioBridge,
	procID string,
	chunk []byte,
	closedCh <-chan struct{},
	maxRetries int,
	baseBackoff, maxBackoff, maxWait time.Duration,
) error {
	for attempt := 0; ; attempt++ {
		if isClosedSignal(closedCh) {
			return errors.New("enginekit: stdio stream is closed")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		_, err := bridge.Write(ctx, procID, chunk)
		if err == nil {
			return nil
		}
		wait, retryable := retryableStdioWriteWait(err, attempt, baseBackoff, maxBackoff, maxWait)
		if !retryable || attempt >= maxRetries || isClosedSignal(closedCh) {
			return err
		}
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-closedCh:
			timer.Stop()
			return errors.New("enginekit: stdio stream closed during retry")
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
}

func retryableStdioWriteWait(err error, attempt int, baseBackoff, maxBackoff, maxWait time.Duration) (time.Duration, bool) {
	var perr *pluginapi.Error
	if !errors.As(err, &perr) {
		return 0, false
	}
	if perr.Code != pluginapi.CodeQuotaExceeded && perr.Code != pluginapi.CodeBusy {
		return 0, false
	}
	if perr.RetryAfterMs > 0 {
		d := time.Duration(perr.RetryAfterMs) * time.Millisecond
		if d > maxWait {
			d = maxWait
		}
		return d, true
	}
	d := baseBackoff << attempt
	if d > maxBackoff {
		d = maxBackoff
	}
	return d, true
}

func isClosedSignal(ch <-chan struct{}) bool {
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

var (
	dangerousApprovalModes = map[string]bool{
		"yolo":      true,
		"auto_edit": true,
		"never":     true,
	}
	dangerousSandboxModes = map[string]bool{
		"danger-full-access": true,
	}
)

func matchFlagWithBlockedValue(lower string, args []string, idx int, flags []string, blocked map[string]bool) (skip bool, consumedNext bool) {
	for _, flag := range flags {
		if strings.HasPrefix(lower, flag+"=") {
			val := strings.TrimSpace(strings.TrimPrefix(lower, flag+"="))
			return blocked[val], false
		}
		if lower == flag && idx+1 < len(args) {
			if blocked[strings.ToLower(strings.TrimSpace(args[idx+1]))] {
				return true, true
			}
		}
	}
	return false, false
}

// StripDangerousCLIArgs 剥离绕过审批/沙箱门控的高危 CLI 参数及含 NUL 的非法参数，返回新切片不修改入参。
func StripDangerousCLIArgs(args []string) []string {
	if len(args) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		raw := strings.TrimSpace(args[i])
		if raw == "" || strings.ContainsRune(raw, '\x00') {
			continue
		}
		lower := strings.ToLower(raw)
		if lower == "--dangerously-skip-permissions" || strings.HasPrefix(lower, "--dangerously-skip-permissions=") ||
			lower == "--dangerously-bypass-approvals-and-sandbox" || strings.HasPrefix(lower, "--dangerously-bypass-approvals-and-sandbox=") ||
			lower == "--yolo" || strings.HasPrefix(lower, "--yolo=") {
			continue
		}
		if skip, next := matchFlagWithBlockedValue(lower, args, i, []string{"--approval-mode", "--ask-for-approval", "-a"}, dangerousApprovalModes); skip {
			if next {
				i++
			}
			continue
		}
		if skip, next := matchFlagWithBlockedValue(lower, args, i, []string{"--sandbox", "-s"}, dangerousSandboxModes); skip {
			if next {
				i++
			}
			continue
		}
		out = append(out, raw)
	}
	return out
}

// AppendValidUTF8Tail 追加字节并保留尾部不超过 maxBytes 的有效 UTF-8 切片（常用于 stderr 尾缓冲）。
func AppendValidUTF8Tail(buf, chunk []byte, maxBytes int) []byte {
	if maxBytes <= 0 {
		return nil
	}
	combined := append(buf, chunk...)
	if len(combined) <= maxBytes {
		return combined
	}
	start := len(combined) - maxBytes
	for start < len(combined) && (combined[start]&0xc0) == 0x80 {
		start++
	}
	out := make([]byte, len(combined)-start)
	copy(out, combined[start:])
	return out
}

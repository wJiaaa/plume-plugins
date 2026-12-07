// Package protocol 实现 Codex app-server 的容错 JSON-RPC 2.0 传输层、协议类型定义、错误诊断与超长行窥探。
//
// stdio.go 定义受控子进程 stdio 抽象接口、pluginsdk 适配器与 stderr 诊断日志器。
package protocol

import (
	"context"
	"fmt"
	"os"
	"sync"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// ProcessStdio 抽象宿主提供的受控子进程 stdio 能力，便于生产运行与单测替换。
type ProcessStdio interface {
	Resolve(ctx context.Context, req pluginsdk.ProcessResolveRequest) (pluginsdk.ProcessResolveResult, error)
	Spawn(ctx context.Context, req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error)
	Write(ctx context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error)
	CloseStdin(ctx context.Context, procID string) error
	Kill(ctx context.Context, procID string, force bool) (pluginsdk.ProcessKillResult, error)
	OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func()
}

// AnyEventProcessStdio 是可选扩展接口，用于在 Spawn 返回前捕获早到的子进程事件（如同步测试桩）。
type AnyEventProcessStdio interface {
	OnAnyEvent(fn func(pluginapi.ProcessStdioEvent)) func()
}

// Logger 定义只向 stderr 写入的诊断告警日志接口，确保绝不污染插件协议 stdout。
type Logger interface {
	Warn(msg string, fields ...any)
}

// StderrLogger 将告警日志线程安全地写入 stderr。
type StderrLogger struct {
	mu     sync.Mutex
	prefix string
}

// NewStderrLogger 创建带固定前缀的 stderr 日志器。
func NewStderrLogger(prefix string) *StderrLogger {
	return &StderrLogger{prefix: prefix}
}

// Warn 将告警信息与可选键值对输出到标准错误流。
func (l *StderrLogger) Warn(msg string, fields ...any) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(fields) == 0 {
		_, _ = fmt.Fprintf(os.Stderr, "[%s] [warn] %s\n", l.prefix, msg)
		return
	}
	_, _ = fmt.Fprintf(os.Stderr, "[%s] [warn] %s %v\n", l.prefix, msg, fields)
}

// SDKProcessStdio 将 *pluginsdk.Host 适配为 ProcessStdio，使共享后台子进程脱离单请求 context 作用域。
type SDKProcessStdio struct {
	mu   sync.RWMutex
	host *pluginsdk.Host
}

// NewSDKProcessStdio 创建可动态绑定最新 *pluginsdk.Host 的受控子进程适配器。
func NewSDKProcessStdio(host *pluginsdk.Host) *SDKProcessStdio {
	return &SDKProcessStdio{host: host}
}

// BindHost 更新当前活跃的宿主通信句柄。
func (s *SDKProcessStdio) BindHost(host *pluginsdk.Host) {
	if s == nil || host == nil {
		return
	}
	s.mu.Lock()
	s.host = host
	s.mu.Unlock()
}

func (s *SDKProcessStdio) client() (*pluginsdk.ProcessStdioClient, error) {
	if s == nil {
		return nil, pluginapi.NewError(pluginapi.CodeProcessExited, "process stdio client is nil")
	}
	s.mu.RLock()
	h := s.host
	s.mu.RUnlock()
	if h == nil {
		return nil, pluginapi.NewError(pluginapi.CodeProcessExited, "host transport is not initialized")
	}
	return h.ProcessStdio(), nil
}

// Resolve 探测白名单二进制路径与指纹。
func (s *SDKProcessStdio) Resolve(ctx context.Context, req pluginsdk.ProcessResolveRequest) (pluginsdk.ProcessResolveResult, error) {
	c, err := s.client()
	if err != nil {
		return pluginsdk.ProcessResolveResult{}, err
	}
	return c.Resolve(ctx, req)
}

// Spawn 拉起白名单受控子进程。
func (s *SDKProcessStdio) Spawn(ctx context.Context, req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	c, err := s.client()
	if err != nil {
		return pluginsdk.ProcessSpawnResult{}, err
	}
	return c.Spawn(ctx, req)
}

// Write 向子进程 stdin 写入原始字节块。
func (s *SDKProcessStdio) Write(ctx context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error) {
	c, err := s.client()
	if err != nil {
		return pluginsdk.ProcessWriteResult{}, err
	}
	return c.Write(ctx, procID, data)
}

// CloseStdin 关闭子进程 stdin 管道。
func (s *SDKProcessStdio) CloseStdin(ctx context.Context, procID string) error {
	c, err := s.client()
	if err != nil {
		return err
	}
	return c.CloseStdin(ctx, procID)
}

// Kill 终止子进程。
func (s *SDKProcessStdio) Kill(ctx context.Context, procID string, force bool) (pluginsdk.ProcessKillResult, error) {
	c, err := s.client()
	if err != nil {
		return pluginsdk.ProcessKillResult{}, err
	}
	return c.Kill(ctx, procID, force)
}

// OnEvent 订阅指定 procID 的同步保序流式事件。
func (s *SDKProcessStdio) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	c, err := s.client()
	if err != nil {
		return func() {}
	}
	return c.OnEvent(procID, fn)
}

// Package protocol 实现 Codex app-server 的容错 JSON-RPC 2.0 传输层、协议类型定义、错误诊断与超长行窥探。
//
// stdio.go 复用 enginekit.StdioBridge 与 HostStdioBridge 抽象受控子进程 stdio 能力，并提供 stderr 诊断日志器。
package protocol

import (
	"fmt"
	"os"
	"sync"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// ProcessStdio 直接复用 enginekit.StdioBridge 抽象宿主受控子进程 stdio 能力（含 ProtectedDirs）。
type ProcessStdio = enginekit.StdioBridge

// ResolveResult 直接复用 enginekit.ResolveResult 描述二进制路径、指纹与宿主受保护目录列表。
type ResolveResult = enginekit.ResolveResult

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

// SDKProcessStdio 基于 enginekit.HostStdioBridge 适配可动态绑定的 *pluginsdk.Host。
type SDKProcessStdio struct {
	*enginekit.HostStdioBridge
}

// NewSDKProcessStdio 创建可动态绑定最新 *pluginsdk.Host 的受控子进程适配器。
func NewSDKProcessStdio(host *pluginsdk.Host) *SDKProcessStdio {
	return &SDKProcessStdio{HostStdioBridge: enginekit.NewHostStdioBridge(host)}
}

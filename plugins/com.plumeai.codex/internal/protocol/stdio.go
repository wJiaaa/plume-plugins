// Package protocol 实现 Codex app-server 的容错 JSON-RPC 2.0 传输层、协议类型定义、错误诊断与超长行窥探。
//
// stdio.go 提供直跑外部 CLI 二进制探测提示、退出状态提取接口与 stderr 诊断日志器。
package protocol

import (
	"fmt"
	"os"
	"sync"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

// ResolveResult 直接复用 enginekit.ResolveResult 描述外部 CLI 二进制路径、指纹与环境诊断信息。
type ResolveResult = enginekit.ResolveResult

// ProcessExitStatus 是可选的错误扩展接口，供测试假进程或自定义包装错误直接提供退出码与信号名。
type ProcessExitStatus interface {
	ExitCode() int
	Signal() string
}

// CodexBinarySearchHints 返回跨平台定位本机 codex CLI 的受控根锚点搜索提示列表。
func CodexBinarySearchHints() []enginekit.BinarySearchHint {
	return []enginekit.BinarySearchHint{
		{Root: enginekit.SearchHintRootPath},
		{Root: enginekit.SearchHintRootOpt, Subpath: "homebrew/bin", OS: "darwin"},
		{Root: enginekit.SearchHintRootUsrLocal, Subpath: "bin", OS: "darwin"},
		{Root: enginekit.SearchHintRootUsrLocal, Subpath: "bin", OS: "linux"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".local/bin"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".npm-global/bin"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".volta/bin"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".bun/bin"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".cargo/bin"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".local/share/mise/shims"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".local/share/pnpm"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".nvm/versions/node", Glob: "*/bin"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".local/share/fnm/node-versions", Glob: "*/installation/bin"},
		{Root: enginekit.SearchHintRootHome, Subpath: "AppData/Roaming/npm", OS: "windows"},
		{Root: enginekit.SearchHintRootLocalAppData, Subpath: "Volta/bin", OS: "windows"},
		{Root: enginekit.SearchHintRootLocalAppData, Subpath: "pnpm", OS: "windows"},
	}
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

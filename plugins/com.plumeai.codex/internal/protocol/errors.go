// errors.go 定义 JSON-RPC 协议错误、超长响应错误、子进程退出诊断错误与 codexErrorInfo 标签解析器。
package protocol

import (
	"fmt"
	"regexp"
	"strings"
)

// 标准 JSON-RPC 2.0 与 Codex 过载错误码常量。
const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
	CodeOverloaded     = -32001
)

// ProcessExitReason 标识 codex app-server 退出的结构化诊断原因。
type ProcessExitReason string

const (
	ExitReasonSqliteStateInit      ProcessExitReason = "sqlite_state_initialization"
	ExitReasonAppServerUnsupported ProcessExitReason = "app_server_unsupported"
	ExitReasonDaemonSocketTooLong  ProcessExitReason = "daemon_socket_too_long"
	ExitReasonOther                ProcessExitReason = "other"
)

const sqliteStateInitMarker = "failed to initialize sqlite state runtime"

var (
	reAppServerWord       = regexp.MustCompile(`(?i)\bapp-server\b`)
	reUnsupportedSubcmd   = regexp.MustCompile(`(?i)(?:unrecognized subcommand|unexpected argument|invalid subcommand)`)
	reDaemonSocketTooLong = regexp.MustCompile(`(?i)SUN_LEN`)
)

// ResponseTooLargeError 表示单条 JSON-RPC 响应超出 maxLineBytes 上限，不影响同一连接上的其余请求。
type ResponseTooLargeError struct {
	Method       string
	RequestID    RPCID
	LineBytes    int
	MaxLineBytes int
}

// Error 返回包含方法名、请求 ID 与字节数对比的错误文案。
func (e *ResponseTooLargeError) Error() string {
	return fmt.Sprintf(
		"Codex JSON-RPC response for %q (id=%s) exceeded maxLineBytes (%d > %d)",
		e.Method, e.RequestID.String(), e.LineBytes, e.MaxLineBytes,
	)
}

// RPCError 表示对端返回的 JSON-RPC 协议错误或服务端请求处理器显式抛出的协议错误。
type RPCError struct {
	Code    int
	Message string
	Method  string
	Data    any
}

// Error 返回协议错误文本。
func (e *RPCError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("Codex RPC %q failed with code %d", e.Method, e.Code)
}

// ProcessExitError 表示子进程退出错误，并自动归类 sqlite 状态库初始化失败、缺 app-server 子命令与 SUN_LEN 路径超长。
type ProcessExitError struct {
	Reason      ProcessExitReason
	ExitCode    int
	HasExitCode bool
	Signal      string
	Stderr      string
	Message     string
}

// NewProcessExitError 根据退出码、信号、stderr 尾缓冲与是否曾见过 stdout 构造诊断错误。
func NewProcessExitError(exitCode int, hasExitCode bool, signal, stderr string, sawStdout bool) *ProcessExitError {
	sig := strings.TrimSpace(signal)
	isSqlite := hasExitCode && exitCode == 1 && sig == "" && !sawStdout && strings.Contains(stderr, sqliteStateInitMarker)
	isUnsupported := !isSqlite && matchesAppServerUnsupported(stderr)
	isSocketTooLong := !isSqlite && !isUnsupported && reDaemonSocketTooLong.MatchString(stderr)

	reason := ExitReasonOther
	codeStr := "null"
	if hasExitCode {
		codeStr = fmt.Sprintf("%d", exitCode)
	}
	sigStr := "null"
	if sig != "" {
		sigStr = sig
	}
	msg := fmt.Sprintf("Codex app-server exited unexpectedly (code=%s, signal=%s)", codeStr, sigStr)

	switch {
	case isSqlite:
		reason = ExitReasonSqliteStateInit
		msg = "Codex app-server failed to initialize sqlite state runtime"
	case isUnsupported:
		reason = ExitReasonAppServerUnsupported
		msg = "Installed Codex CLI does not support the 'app-server' subcommand. Please upgrade @openai/codex (for example: npm install -g @openai/codex@latest)."
	case isSocketTooLong:
		reason = ExitReasonDaemonSocketTooLong
		msg = "Codex daemon Unix socket path exceeded SUN_LEN limit. Add 'daemon_auto_start = false' under [features] in ~/.codex/config.toml or shorten $CODEX_HOME."
	}

	return &ProcessExitError{
		Reason:      reason,
		ExitCode:    exitCode,
		HasExitCode: hasExitCode,
		Signal:      sig,
		Stderr:      stderr,
		Message:     msg,
	}
}

// Error 返回子进程退出诊断文案。
func (e *ProcessExitError) Error() string {
	return e.Message
}

func matchesAppServerUnsupported(stderr string) bool {
	for _, line := range strings.Split(stderr, "\n") {
		if reAppServerWord.MatchString(line) && reUnsupportedSubcmd.MatchString(line) {
			return true
		}
	}
	return false
}

// CodexErrorInfoTag 提取 codexErrorInfo 的判别标签名，兼容字符串枚举、{type} 与单键 tagged object。
func CodexErrorInfoTag(info any) string {
	if info == nil {
		return ""
	}
	switch v := info.(type) {
	case string:
		return v
	case map[string]any:
		if t, ok := v["type"].(string); ok && t != "" {
			return t
		}
		if len(v) == 1 {
			for k := range v {
				return k
			}
		}
	}
	return ""
}

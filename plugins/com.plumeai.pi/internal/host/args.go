// Package host 管理 Pi Coding Agent (--mode rpc) 直跑子进程的参数安全过滤、按会话进程池复用与隔离短任务启动。
//
// args.go 实现 Pi CLI 安全附加参数过滤、启动参数装配、SemVer 版本提取与跨平台二进制搜索提示。
package host

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

const (
	// BinaryName 是本插件默认查找的 Pi 可执行文件名。
	BinaryName = "pi"
)

var (
	// PiBinarySearchHints 定义跨平台探测本机 pi CLI 的受控搜索提示（覆盖 Homebrew、nvm、fnm、volta、bun、mise、pnpm 等）。
	PiBinarySearchHints = []enginekit.BinarySearchHint{
		{Root: enginekit.SearchHintRootPath},
		{Root: enginekit.SearchHintRootOpt, Subpath: "homebrew/bin", OS: "darwin"},
		{Root: enginekit.SearchHintRootUsrLocal, Subpath: "bin", OS: "darwin"},
		{Root: enginekit.SearchHintRootUsrLocal, Subpath: "bin", OS: "linux"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".pi/agent/bin"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".local/bin"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".npm-global/bin"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".volta/bin"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".bun/bin"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".local/share/mise/shims"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".local/share/pnpm"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".nvm/versions/node", Glob: "*/bin"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".local/share/fnm/node-versions", Glob: "*/installation/bin"},
		{Root: enginekit.SearchHintRootHome, Subpath: "AppData/Roaming/npm", OS: "windows"},
		{Root: enginekit.SearchHintRootLocalAppData, Subpath: "Volta/bin", OS: "windows"},
		{Root: enginekit.SearchHintRootLocalAppData, Subpath: "pnpm", OS: "windows"},
	}

	// StripEnvPatterns 清理可能干扰 Node/Pi 子进程运行的宿主桌面环境变量，保留各供应商 API Key 环境变量。
	StripEnvPatterns = []string{
		"ELECTRON_RUN_AS_NODE",
		"CHROME_CRASHPAD_PIPE_NAME",
	}

	// blockedStandaloneFlags 拦截会破坏 RPC 协议帧、项目信任门控或覆盖扩展加载的独立标志。
	blockedStandaloneFlags = map[string]bool{
		"-p":              true,
		"--print":         true,
		"-c":              true,
		"--continue":      true,
		"-r":              true,
		"--resume":        true,
		"--no-session":    true,
		"-a":              true,
		"--approve":       true,
		"-na":             true,
		"--no-approve":    true,
		"-ne":             true,
		"--no-extensions": true,
		"-h":              true,
		"--help":          true,
		"-v":              true,
		"--version":       true,
	}

	// blockedValueFlags 拦截由插件严格受控管理的带值标志（防止绕过 RPC 模式、会话绑定或工具安全策略）。
	blockedValueFlags = map[string]bool{
		"--mode":        true,
		"--export":      true,
		"--session":     true,
		"--session-id":  true,
		"--fork":        true,
		"--list-models": true,
	}

	reSemver = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)
)

// FilterSafeExtraArgs 过滤用户自定义的额外 Pi CLI 参数：
// 先经 enginekit.StripDangerousCLIArgs 剥离通用高危参数，再移除会破坏 RPC 协议与项目信任门控的标志。
func FilterSafeExtraArgs(args []string) []string {
	stripped := enginekit.StripDangerousCLIArgs(args)
	if len(stripped) == 0 {
		return nil
	}
	safe := make([]string, 0, len(stripped))
	for i := 0; i < len(stripped); i++ {
		raw := strings.TrimSpace(stripped[i])
		if raw == "" {
			continue
		}
		lower := strings.ToLower(raw)
		if blockedStandaloneFlags[lower] {
			continue
		}
		if eqIdx := strings.IndexByte(raw, '='); eqIdx > 0 {
			flagLower := strings.ToLower(raw[:eqIdx])
			if blockedStandaloneFlags[flagLower] || blockedValueFlags[flagLower] {
				continue
			}
		}
		if blockedValueFlags[lower] {
			if i+1 < len(stripped) && !strings.HasPrefix(stripped[i+1], "-") {
				i++
			}
			continue
		}
		safe = append(safe, raw)
	}
	return safe
}

// SessionLaunchArgsOptions 描述构造长生命周期 Pi RPC 会话进程启动参数所需的全部选项。
type SessionLaunchArgsOptions struct {
	SessionFile           string
	ProjectTrust          string
	BridgePath            string
	ReadOnly              bool
	DisableUserExtensions bool
	ExtraArgs             []string
}

func appendProjectTrustArg(args []string, projectTrust string) []string {
	switch strings.ToLower(strings.TrimSpace(projectTrust)) {
	case "approve":
		return append(args, "--approve")
	case "saved":
		// 省略 --approve 与 --no-approve，交给 Pi 按 ~/.pi/agent/trust.json 及 defaultProjectTrust 处理。
		return args
	default:
		return append(args, "--no-approve")
	}
}

// BuildSessionLaunchArgs 构造常规会话 `pi --mode rpc` 启动参数。
func BuildSessionLaunchArgs(opts SessionLaunchArgsOptions) []string {
	args := []string{"--mode", "rpc"}
	args = appendProjectTrustArg(args, opts.ProjectTrust)
	if sf := strings.TrimSpace(opts.SessionFile); sf != "" {
		args = append(args, "--session", sf)
	}
	if opts.ReadOnly {
		args = append(args, "--tools", "read,grep,find,ls")
	}
	if opts.DisableUserExtensions {
		// 禁用用户自动发现的扩展，但保留内置 MCP 扩展以支持桥接动态挂载 MCP Server。
		args = append(args, "-ne", "-e", "builtin:mcp")
	}
	if bp := strings.TrimSpace(opts.BridgePath); bp != "" {
		args = append(args, "-e", bp)
	}
	if extra := FilterSafeExtraArgs(opts.ExtraArgs); len(extra) > 0 {
		args = append(args, extra...)
	}
	return args
}

// BuildDiscoveryLaunchArgs 构造模型或斜杠命令探测用的只读隔离 `pi --mode rpc` 参数。
// 默认保留用户已装全局扩展以便发现自定义 Provider/扩展命令，可按需通过 disableUserExtensions 关闭以排查扩展冲突。
func BuildDiscoveryLaunchArgs(projectTrust string, disableUserExtensions bool, extraArgs []string) []string {
	args := []string{"--mode", "rpc", "--no-session", "--no-tools"}
	args = appendProjectTrustArg(args, projectTrust)
	if disableUserExtensions {
		args = append(args, "-ne")
	}
	if extra := FilterSafeExtraArgs(extraArgs); len(extra) > 0 {
		args = append(args, extra...)
	}
	return args
}

// BuildOneshotLaunchArgs 构造 oneshot/title 隔离单轮文本生成用的最小 `pi --mode rpc` 参数（零工具、零会话、零扩展）。
func BuildOneshotLaunchArgs(extraArgs []string) []string {
	args := []string{"--mode", "rpc", "--no-session", "--no-tools", "--no-extensions", "--no-mcp", "--no-approve"}
	if extra := FilterSafeExtraArgs(extraArgs); len(extra) > 0 {
		args = append(args, extra...)
	}
	return args
}

// ParseSemverTuple 从 `pi --version` 输出文本提取 [major, minor, patch] 三元组。
func ParseSemverTuple(raw string) ([3]int, string, bool) {
	m := reSemver.FindStringSubmatch(raw)
	if len(m) < 4 {
		return [3]int{}, "", false
	}
	maj, err1 := strconv.Atoi(m[1])
	min, err2 := strconv.Atoi(m[2])
	pat, err3 := strconv.Atoi(m[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return [3]int{}, "", false
	}
	return [3]int{maj, min, pat}, m[1] + "." + m[2] + "." + m[3], true
}

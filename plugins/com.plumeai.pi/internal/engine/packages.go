// packages.go 实现基于 process.stdio 的 Pi 第三方包列表解析与安全装卸更新（pi list / install / remove / update）。
package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	defaultPkgListTimeout   = 15 * time.Second
	defaultPkgMutateTimeout = 120 * time.Second
	maxPkgSourceBytes       = 512
	maxPkgOutputBytes       = 64 * 1024
	maxParsedPackages       = 64
)

// PiPackage 表示 `pi list` 返回的一条已安装 Pi 包记录。
type PiPackage struct {
	Source       string `json:"source"`
	Scope        string `json:"scope"` // "user" | "project"
	ResolvedPath string `json:"resolvedPath,omitempty"`
}

// PackageServiceOptions 配置 PackageService 依赖。
type PackageServiceOptions struct {
	ProcessStdio protocol.ProcessStdio
	GetSettings  func(ctx context.Context) (protocol.PluginSettings, error)
	Logger       protocol.Logger
}

// PackageService 封装通过受控 pi CLI 子进程执行包列举、安装、移除与批量更新的能力。
type PackageService struct {
	stdio       protocol.ProcessStdio
	getSettings func(ctx context.Context) (protocol.PluginSettings, error)
	logger      protocol.Logger
}

// NewPackageService 构造 Pi 第三方包管理服务。
func NewPackageService(opts PackageServiceOptions) *PackageService {
	return &PackageService{
		stdio:       opts.ProcessStdio,
		getSettings: opts.GetSettings,
		logger:      opts.Logger,
	}
}

func (s *PackageService) readSettings(ctx context.Context) protocol.PluginSettings {
	if s != nil && s.getSettings != nil {
		if st, err := s.getSettings(ctx); err == nil {
			return st
		}
	}
	return protocol.DefaultPluginSettings()
}

// ValidatePackageSource 严格校验 `pi install` / `pi remove` 的包来源参数，防御参数注入与非法控制字符。
func ValidatePackageSource(raw string) (string, error) {
	src := strings.TrimSpace(raw)
	if src == "" {
		return "", errors.New("package source must not be empty")
	}
	if len(src) > maxPkgSourceBytes {
		return "", fmt.Errorf("package source exceeds %d bytes", maxPkgSourceBytes)
	}
	if strings.HasPrefix(src, "-") {
		return "", errors.New("package source must not start with '-'")
	}
	for _, r := range src {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) || unicode.IsSpace(r) {
			return "", errors.New("package source must not contain whitespace or control characters")
		}
		switch r {
		case ';', '|', '&', '$', '`', '<', '>':
			return "", fmt.Errorf("package source contains forbidden character %q", string(r))
		}
	}

	lower := strings.ToLower(src)
	switch {
	case strings.HasPrefix(lower, "npm:"):
		if strings.TrimSpace(src[len("npm:"):]) == "" {
			return "", errors.New("npm package spec must not be empty")
		}
		return src, nil
	case strings.HasPrefix(lower, "git:"):
		if strings.TrimSpace(src[len("git:"):]) == "" {
			return "", errors.New("git package spec must not be empty")
		}
		return src, nil
	case strings.HasPrefix(lower, "https://"):
		if len(src) <= len("https://") {
			return "", errors.New("https package URL must not be empty")
		}
		return src, nil
	case strings.HasPrefix(lower, "ssh://"):
		if len(src) <= len("ssh://") {
			return "", errors.New("ssh package URL must not be empty")
		}
		return src, nil
	}

	// 允许本地绝对路径或 ~/ 路径，拒绝相对穿越段。
	isLocal := strings.HasPrefix(src, "/") || strings.HasPrefix(src, "~/") || strings.HasPrefix(src, "./") || isWindowsAbsPath(src)
	if !isLocal {
		return "", errors.New("package source must start with npm:, git:, https://, ssh://, or a local path")
	}
	for _, seg := range strings.Split(strings.ReplaceAll(src, `\`, "/"), "/") {
		if seg == ".." {
			return "", errors.New("local package path must not contain '..'")
		}
	}
	return src, nil
}

// ParsePiListOutput 解析 `pi list` 标准输出中的 User packages 与 Project packages 列表。
func ParsePiListOutput(raw string) []PiPackage {
	clean := strings.ReplaceAll(enginekit.SanitizeUTF8(raw), "\r\n", "\n")
	lines := strings.Split(clean, "\n")

	scope := ""
	var out []PiPackage
	seen := make(map[string]bool)

	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		trimmed := strings.TrimSpace(line)
		indent := countLeadingSpaces(line)

		if indent == 0 {
			low := strings.ToLower(trimmed)
			switch {
			case strings.HasPrefix(low, "user packages"):
				scope = "user"
			case strings.HasPrefix(low, "project packages"):
				scope = "project"
			default:
				scope = ""
			}
			continue
		}
		if scope == "" {
			continue
		}
		low := strings.ToLower(trimmed)
		if low == "none" || low == "(none)" || strings.HasPrefix(low, "no ") {
			continue
		}

		// `pi list` 输出中 2 空格缩进为包来源，4 空格及以上缩进为解析后的本地路径。
		if indent >= 4 && len(out) > 0 && out[len(out)-1].Scope == scope {
			if out[len(out)-1].ResolvedPath == "" {
				out[len(out)-1].ResolvedPath = trimmed
			}
			continue
		}
		key := scope + "\x00" + trimmed
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, PiPackage{
			Source: trimmed,
			Scope:  scope,
		})
		if len(out) >= maxParsedPackages {
			break
		}
	}
	return out
}

func countLeadingSpaces(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' {
			n++
		} else if s[i] == '\t' {
			n += 2
		} else {
			break
		}
	}
	return n
}

// ListPackages 运行 `pi list --no-approve` 返回当前已安装的用户级 Pi 包列表。
func (s *PackageService) ListPackages(ctx context.Context) ([]PiPackage, error) {
	stdout, stderr, exitCode, err := s.runPiPackageCmd(ctx, []string{"list", "--no-approve"}, false, defaultPkgListTimeout)
	if err != nil {
		return nil, err
	}
	if exitCode != 0 {
		msg := firstNonEmptyLine(stderr, stdout)
		if msg == "" {
			msg = fmt.Sprintf("pi list exited with code %d", exitCode)
		}
		return nil, errors.New(msg)
	}
	return ParsePiListOutput(stdout), nil
}

// InstallPackage 校验来源并运行 `pi install <source> --no-approve` 安装第三方 Pi 包。
func (s *PackageService) InstallPackage(ctx context.Context, rawSource string) (string, error) {
	src, err := ValidatePackageSource(rawSource)
	if err != nil {
		return "", err
	}
	stdout, stderr, exitCode, err := s.runPiPackageCmd(ctx, []string{"install", src, "--no-approve"}, true, defaultPkgMutateTimeout)
	if err != nil {
		return "", err
	}
	if exitCode != 0 {
		msg := firstNonEmptyLine(stderr, stdout)
		if msg == "" {
			msg = fmt.Sprintf("pi install exited with code %d", exitCode)
		}
		return "", errors.New(msg)
	}
	return firstNonEmptyLine(stdout, stderr), nil
}

// RemovePackage 校验来源并运行 `pi remove <source> --no-approve` 移除已安装的 Pi 包。
func (s *PackageService) RemovePackage(ctx context.Context, rawSource string) (string, error) {
	src, err := ValidatePackageSource(rawSource)
	if err != nil {
		return "", err
	}
	stdout, stderr, exitCode, err := s.runPiPackageCmd(ctx, []string{"remove", src, "--no-approve"}, true, defaultPkgMutateTimeout)
	if err != nil {
		return "", err
	}
	if exitCode != 0 {
		msg := firstNonEmptyLine(stderr, stdout)
		if msg == "" {
			msg = fmt.Sprintf("pi remove exited with code %d", exitCode)
		}
		return "", errors.New(msg)
	}
	return firstNonEmptyLine(stdout, stderr), nil
}

// UpdateExtensions 运行 `pi update --extensions --no-approve` 批量更新已安装的第三方 Pi 包。
func (s *PackageService) UpdateExtensions(ctx context.Context) (string, error) {
	stdout, stderr, exitCode, err := s.runPiPackageCmd(ctx, []string{"update", "--extensions", "--no-approve"}, true, defaultPkgMutateTimeout)
	if err != nil {
		return "", err
	}
	if exitCode != 0 {
		msg := firstNonEmptyLine(stderr, stdout)
		if msg == "" {
			msg = fmt.Sprintf("pi update --extensions exited with code %d", exitCode)
		}
		return "", errors.New(msg)
	}
	return firstNonEmptyLine(stdout, stderr), nil
}

func (s *PackageService) runPiPackageCmd(ctx context.Context, args []string, allowWrite bool, timeout time.Duration) (stdoutText, stderrText string, exitCode int, err error) {
	if s == nil || s.stdio == nil {
		return "", "", -1, errors.New("pi stdio bridge is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	settings := s.readSettings(rctx)
	sandboxMode := host.NormalizeSandboxMode(settings.SandboxMode)
	req := pluginsdk.ProcessSpawnRequest{
		Binary:       host.BinaryName,
		OverridePath: strings.TrimSpace(settings.OverridePath),
		Args:         args,
		CWDMode:      "isolated-empty",
		StripEnv:     append([]string(nil), host.StripEnvPatterns...),
		SandboxMode:  sandboxMode,
	}
	if sandboxMode != "none" {
		// Pi CLI（含 `pi list`）读取 ~/.pi/agent/settings.json 会创建 settings.json.lock 目录，
		// 统一使用 workspace-write + isolated-empty + 仅放行 ~/.pi/agent；写包命令额外挂载独立 npm 缓存目录。
		req.SandboxMode = "workspace-write"
		req.AllowWriteDirs = []string{host.PiAgentAllowWriteDir}
		if allowWrite {
			req.TempDir = true
			req.TempDirEnvKey = "NPM_CONFIG_CACHE"
		}
	}

	spawnRes, serr := s.stdio.Spawn(rctx, req)
	if serr != nil {
		return "", "", -1, serr
	}

	var (
		mu       sync.Mutex
		outBuf   strings.Builder
		errBuf   strings.Builder
		code     = -1
		streamEr string
		doneCh   = make(chan struct{})
		doneOnce sync.Once
	)
	finish := func() { doneOnce.Do(func() { close(doneCh) }) }
	unsub := s.stdio.OnEvent(spawnRes.ProcID, func(ev pluginapi.ProcessStdioEvent) {
		mu.Lock()
		switch ev.Kind {
		case "stdout":
			raw := enginekit.DecodeStdioChunk(ev, true)
			if len(raw) > 0 && outBuf.Len() < maxPkgOutputBytes {
				outBuf.Write(raw)
			}
		case "stderr":
			raw := enginekit.DecodeStdioChunk(ev, false)
			if len(raw) > 0 && errBuf.Len() < maxPkgOutputBytes {
				errBuf.Write(raw)
			}
		case "exit":
			code = ev.ExitCode
			finish()
		case "error":
			if strings.TrimSpace(ev.Message) != "" {
				streamEr = strings.TrimSpace(ev.Message)
			}
			finish()
		}
		mu.Unlock()
	})
	defer func() {
		unsub()
		kctx, kcancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, _ = s.stdio.Kill(kctx, spawnRes.ProcID, true)
		kcancel()
	}()

	select {
	case <-doneCh:
	case <-rctx.Done():
		return "", "", -1, rctx.Err()
	}

	mu.Lock()
	stdoutText = outBuf.String()
	stderrText = errBuf.String()
	exitCode = code
	stErr := streamEr
	mu.Unlock()

	if stErr != "" && exitCode < 0 {
		return stdoutText, stderrText, exitCode, errors.New(stErr)
	}
	return stdoutText, stderrText, exitCode, nil
}

// PackageDisplayLabel 返回面向 UI 展示的精简包名（本地长路径取末尾两段，远程 spec 保持原样）。
func PackageDisplayLabel(source string) string {
	src := strings.TrimSpace(source)
	if src == "" {
		return ""
	}
	lower := strings.ToLower(src)
	if strings.HasPrefix(lower, "npm:") || strings.HasPrefix(lower, "git:") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "ssh://") {
		return src
	}
	cleaned := filepath.ToSlash(filepath.Clean(src))
	parts := strings.Split(strings.Trim(cleaned, "/"), "/")
	if len(parts) >= 2 {
		return parts[len(parts)-2] + "/" + parts[len(parts)-1]
	}
	return src
}

func firstNonEmptyLine(primary, secondary string) string {
	for _, block := range []string{primary, secondary} {
		for _, line := range strings.Split(strings.ReplaceAll(enginekit.SanitizeUTF8(block), "\r\n", "\n"), "\n") {
			if t := strings.TrimSpace(line); t != "" {
				return t
			}
		}
	}
	return ""
}

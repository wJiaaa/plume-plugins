// gemini.go 定义 Gemini CLI 固定槽位预设与薄方言：
// 启动使用 `gemini --acp --approval-mode default` + `NO_BROWSER=true`，最低版本 >= 0.68.0，
// keepsEverySession=true 严禁开临时探测/标题会话，识别 stdout OAuth URL 劫持并给出 `gemini` -> `/auth` 引导。
package presets

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
)

const GeminiMinVersion = "0.68.0"

// GeminiDialect 实现 Gemini CLI ACP 方言扩展。
type GeminiDialect struct {
	acpkit.BaseDialect
}

var (
	_ acpkit.Dialect          = GeminiDialect{}
	_ acpkit.ModeHintDialect  = GeminiDialect{}
	_ acpkit.MCPPolicyDialect = GeminiDialect{}
)

// DefaultGeminiDialect 是全局无状态的 Gemini CLI 方言实例。
var DefaultGeminiDialect = GeminiDialect{
	BaseDialect: acpkit.BaseDialect{ProviderName: EngineGemini},
}

// PlanModeID 返回 Gemini CLI 的只读 Plan 模式标识。
func (GeminiDialect) PlanModeID() string { return "plan" }

// DefaultModeID 返回 Gemini CLI 的默认审批模式标识。
func (GeminiDialect) DefaultModeID() string { return "default" }

// AcceptsUnadvertisedHTTPMCP 返回 false：Gemini CLI 仅在显式宣告时使用 HTTP MCP。
func (GeminiDialect) AcceptsUnadvertisedHTTPMCP() bool { return false }

func buildGeminiPreset() Preset {
	return Preset{
		ID:                  EngineGemini,
		DisplayName:         "Gemini CLI (ACP)",
		Binary:              "gemini",
		Args:                []string{"--acp", "--approval-mode", "default"},
		SearchHints:         commonUserCLIHints(),
		Env:                 map[string]string{"NO_BROWSER": "true"},
		MinVersion:          GeminiMinVersion,
		AuthGuide:           "Run `gemini` in your terminal and execute `/auth` to sign in.",
		SettingsOverrideKey: "override_path_gemini",
		Dialect:             DefaultGeminiDialect,
		LinksFileMentions:   true,
		SupportsSteer:       false,
		SupportsPlanMode:    true,
		SupportsFork:        false,
		KeepsEverySession:   true,
	}
}

// DetectGeminiStdoutOAuthHijack 检测未登录时 Gemini CLI 向 stdout 输出 OAuth URL 劫持 JSON-RPC 流的特征。
func DetectGeminiStdoutOAuthHijack(rawLine string) bool {
	lower := strings.ToLower(strings.TrimSpace(rawLine))
	if lower == "" || strings.HasPrefix(lower, "{") {
		return false
	}
	return strings.Contains(lower, "accounts.google.com/o/oauth2") ||
		strings.Contains(lower, "please visit the following url") ||
		strings.Contains(lower, "open this url in your browser") ||
		strings.Contains(lower, "authenticate with google")
}

// ClassifyGeminiError 分类 Gemini CLI 常见 401 鉴权、429 限流与未知模型错误，保留 Plume 宿主识别关键字。
func ClassifyGeminiError(raw string) string {
	trimmed := strings.TrimSpace(raw)
	lower := strings.ToLower(trimmed)
	p := fixedPresets[EngineGemini]
	if DetectGeminiStdoutOAuthHijack(trimmed) ||
		antigravity.IsUnauthorizedError(trimmed) ||
		strings.Contains(lower, "api_key_invalid") ||
		strings.Contains(lower, "permission_denied") {
		return p.FormatAuthError(trimmed)
	}
	if strings.Contains(lower, "429") || strings.Contains(lower, "resource_exhausted") || strings.Contains(lower, "rate limit") {
		return fmt.Sprintf("Gemini CLI rate limited (429): %s", trimmed)
	}
	if strings.Contains(lower, "model") && (strings.Contains(lower, "not found") || strings.Contains(lower, "unknown") || strings.Contains(lower, "invalid")) {
		return fmt.Sprintf("model not found: %s", trimmed)
	}
	return trimmed
}

// CheckGeminiVersion 通过 `gemini --version` 校验本机 Gemini CLI 版本 >= 0.68.0（不开设任何持久会话）。
func CheckGeminiVersion(
	ctx context.Context,
	overridePath string,
	resolveFn func(context.Context, enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error),
	spawnFn func(context.Context, enginekit.ProcessSpec) (enginekit.Process, error),
) (antigravity.VersionCheckResult, error) {
	p := fixedPresets[EngineGemini]
	if resolveFn == nil {
		resolveFn = enginekit.ResolveBinary
	}
	if spawnFn == nil {
		spawnFn = enginekit.SpawnDirectProcess
	}
	resolved, err := resolveFn(ctx, p.ResolveBinarySpec(overridePath))
	if err != nil {
		return antigravity.VersionCheckResult{}, err
	}
	res := antigravity.VersionCheckResult{
		Found:       resolved.Found,
		Path:        resolved.Path,
		Fingerprint: resolved.Fingerprint,
		SSHEnvVar:   resolved.SSHEnvVar,
		Platform:    resolved.Platform,
	}
	if !resolved.Found {
		res.Error = fmt.Sprintf("gemini CLI not found on PATH (requires >= %s)", GeminiMinVersion)
		return res, nil
	}
	outText, errText, err := runShortCommandOutput(ctx, spawnFn, enginekit.ProcessSpec{
		Binary:       p.Binary,
		OverridePath: strings.TrimSpace(overridePath),
		SearchHints:  p.SearchHints,
		Args:         []string{"--version"},
		Env:          map[string]string{"NO_BROWSER": "true"},
	}, 8*time.Second, 32*1024)
	if err != nil {
		res.Error = fmt.Sprintf("failed to check gemini --version: %v", err)
		return res, nil
	}
	ver := antigravity.ParseVersionOutput(outText)
	if ver == "" {
		ver = antigravity.ParseVersionOutput(errText)
	}
	if ver == "" {
		res.Error = fmt.Sprintf("unable to parse gemini CLI version (requires >= %s)", GeminiMinVersion)
		return res, nil
	}
	res.Version = ver
	cmp, cmpErr := antigravity.CompareSemver(ver, GeminiMinVersion)
	if cmpErr != nil || cmp < 0 {
		res.Error = fmt.Sprintf("gemini CLI %s is older than required %s; upgrade gemini-cli and retry", ver, GeminiMinVersion)
		return res, nil
	}
	res.Supported = true
	return res, nil
}

// DefaultGeminiCatalog 返回不触发持久会话创建的 Gemini CLI 合成默认模型条目（ModelID:"default"），
// 待首轮真实 session/new 返回完整模型目录后由运行期热替换并通知宿主刷新。
func DefaultGeminiCatalog(cli antigravity.VersionCheckResult) antigravity.DiscoveredCatalog {
	return antigravity.DiscoveredCatalog{
		SchemaVersion:  antigravity.CatalogCacheSchemaVersion,
		EngineID:       EngineGemini,
		Fingerprint:    cli.Fingerprint,
		Version:        cli.Version,
		DefaultModelID: "default",
		Models: []antigravity.DiscoveredModel{
			{ID: "default", Name: "Default", SupportsVision: true},
		},
		FetchedAtMs: time.Now().UnixMilli(),
	}
}

func commonUserCLIHints() []enginekit.BinarySearchHint {
	return []enginekit.BinarySearchHint{
		{Root: enginekit.SearchHintRootPath},
		{Root: enginekit.SearchHintRootHome, Subpath: ".local/bin"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".bun/bin"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".volta/bin"},
		{Root: enginekit.SearchHintRootOpt, Subpath: "homebrew/bin", OS: "darwin"},
		{Root: enginekit.SearchHintRootUsrLocal, Subpath: "bin", OS: "darwin"},
		{Root: enginekit.SearchHintRootUsrLocal, Subpath: "bin", OS: "linux"},
		{Root: enginekit.SearchHintRootAppData, Subpath: "npm", OS: "windows"},
		{Root: enginekit.SearchHintRootLocalAppData, Subpath: "pnpm", OS: "windows"},
	}
}

func runShortCommandOutput(
	ctx context.Context,
	spawnFn func(context.Context, enginekit.ProcessSpec) (enginekit.Process, error),
	spec enginekit.ProcessSpec,
	timeout time.Duration,
	maxBytes int64,
) (string, string, error) {
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	proc, err := spawnFn(tctx, spec)
	if err != nil {
		return "", "", err
	}
	defer func() {
		_ = proc.Terminate(2 * time.Second)
	}()

	var (
		outBuf []byte
		errBuf []byte
		wg     sync.WaitGroup
	)
	if stdout := proc.Stdout(); stdout != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			outBuf, _ = io.ReadAll(io.LimitReader(stdout, maxBytes))
		}()
	}
	if stderr := proc.Stderr(); stderr != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errBuf, _ = io.ReadAll(io.LimitReader(stderr, maxBytes))
		}()
	}
	done := make(chan error, 1)
	go func() {
		wg.Wait()
		done <- proc.Wait()
	}()

	select {
	case werr := <-done:
		return string(outBuf), string(errBuf), werr
	case <-tctx.Done():
		_ = proc.Terminate(2 * time.Second)
		if errors.Is(tctx.Err(), context.DeadlineExceeded) {
			return string(outBuf), string(errBuf), context.DeadlineExceeded
		}
		return string(outBuf), string(errBuf), tctx.Err()
	}
}

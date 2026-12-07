// probe_home.go 为模型探测与标题生成构造隔离启动规格与只读种子文件清单（由宿主创建并销毁私有临时目录），
// 绝不复制或写入用户 ~/.gemini/antigravity-cli/conversations 会话库，同时兼容沙箱内无真实 $HOME 的插件进程。
package antigravity

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
)

const maxProbeConfigFileBytes = 256 * 1024

var probeUserHomeDir = os.UserHomeDir

// ProbeTempDirSeedFiles 返回探测与起名临时 --gemini-dir 所需的只读配置/凭证种子清单（绝不包含会话库）。
func ProbeTempDirSeedFiles() []acp.TempDirSeedFile {
	return []acp.TempDirSeedFile{
		{Source: "~/.gemini/antigravity-cli/settings.json", Target: "antigravity-cli/settings.json"},
		{Source: "~/.gemini/antigravity-cli/antigravity-oauth-token", Target: "antigravity-cli/antigravity-oauth-token"},
		{Source: "~/.gemini/antigravity-cli/cache/antigravity-keyring-unavailable", Target: "antigravity-cli/cache/antigravity-keyring-unavailable"},
		{Source: "~/.gemini/config/config.json", Target: "config/config.json"},
	}
}

// BuildIsolatedProbeLaunchSpec 构造交由宿主创建与回收的隔离探针/起名启动规格：
// 通过 --gemini-dir ${PLUME_TEMP_DIR} 隔离会话落盘，仅允许写入隔离 CWD 与宿主私有临时目录，不接触项目目录与真实会话库。
func BuildIsolatedProbeLaunchSpec(overridePath string) acp.LaunchSpec {
	return BuildLaunchSpec(LaunchOptions{
		OverridePath:     overridePath,
		CWDMode:          "isolated-empty",
		SandboxMode:      "workspace-write",
		TempDir:          true,
		TempDirSeedFiles: ProbeTempDirSeedFiles(),
		GeminiDir:        HostTempDirPlaceholder,
	})
}

// ResolveUserGeminiDir 返回当前用户主目录下的规范 ~/.gemini 路径；无法确定时返回空串。
func ResolveUserGeminiDir() string {
	home, err := probeUserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	dir := filepath.Join(strings.TrimSpace(home), ".gemini")
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if realPath, err := filepath.EvalSymlinks(dir); err == nil {
		return realPath
	}
	return dir
}

// PrepareIsolatedProbeHome 在系统临时目录下创建 0700 一次性 --gemini-dir，
// 选择性复制少量只读配置/令牌文件（绝不复制 conversations/ 会话库），返回目录与幂等清理函数。
func PrepareIsolatedProbeHome(sourceGeminiDir string) (string, func(), error) {
	probeDir, err := os.MkdirTemp("", "plume-agy-probe-*")
	if err != nil {
		return "", func() {}, err
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(probeDir, 0o700); err != nil {
			_ = os.RemoveAll(probeDir)
			return "", func() {}, err
		}
	}
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			// 一次性探针目录退出清扫，删除失败不影响已返回的探测结果。
			_ = os.RemoveAll(probeDir)
		})
	}

	for _, sub := range []string{"antigravity-cli", "config"} {
		if err := os.MkdirAll(filepath.Join(probeDir, sub), 0o700); err != nil {
			cleanup()
			return "", func() {}, err
		}
	}

	src := strings.TrimSpace(sourceGeminiDir)
	if src != "" {
		for _, rel := range []string{
			filepath.Join("antigravity-cli", "settings.json"),
			filepath.Join("antigravity-cli", "antigravity-oauth-token"),
			filepath.Join("antigravity-cli", "cache", "antigravity-keyring-unavailable"),
			filepath.Join("config", "config.json"),
		} {
			copyBoundedProbeFile(filepath.Join(src, rel), filepath.Join(probeDir, rel))
		}
	}

	return probeDir, cleanup, nil
}

func copyBoundedProbeFile(srcPath, dstPath string) {
	info, err := os.Lstat(srcPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxProbeConfigFileBytes {
		return
	}
	in, err := os.Open(srcPath)
	if err != nil {
		return
	}
	defer in.Close()

	data, err := io.ReadAll(io.LimitReader(in, maxProbeConfigFileBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxProbeConfigFileBytes {
		return
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
		return
	}
	// 探测副本仅作只读启动输入，权限收紧为 0600，失败则降级继续。
	_ = os.WriteFile(dstPath, data, 0o600)
}

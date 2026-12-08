// probe_home.go 为模型探测、隔离起名与 oneshot 单轮构造纯声明式隔离启动规格与宿主种子清单：
// 零本地磁盘访问，所有临时目录创建、只读配置播种与清理均由宿主 process.stdio/spawn 沙箱代管。
package antigravity

import (
	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// ProbeTempDirSeedFiles 返回隔离探针/oneshot 临时 --gemini-dir 所需的只读配置/凭证种子清单（绝不包含会话库）。
func ProbeTempDirSeedFiles() []pluginsdk.ProcessTempDirSeedFile {
	return []pluginsdk.ProcessTempDirSeedFile{
		{Source: "~/.gemini/antigravity-cli/settings.json", Target: "antigravity-cli/settings.json"},
		{Source: "~/.gemini/antigravity-cli/antigravity-oauth-token", Target: "antigravity-cli/antigravity-oauth-token"},
		{Source: "~/.gemini/antigravity-cli/cache/antigravity-keyring-unavailable", Target: "antigravity-cli/cache/antigravity-keyring-unavailable"},
		{Source: "~/.gemini/config/config.json", Target: "config/config.json"},
	}
}

// BuildIsolatedProbeLaunchSpec 构造交由宿主创建与回收的隔离启动规格：
// 通过 --gemini-dir ${PLUME_TEMP_DIR} 隔离会话落盘，仅允许写入隔离 CWD 与宿主私有临时目录，不接触项目目录与真实会话库。
func BuildIsolatedProbeLaunchSpec(overridePath string) acpkit.LaunchSpec {
	return BuildLaunchSpec(LaunchOptions{
		OverridePath:     overridePath,
		CWDMode:          "isolated-empty",
		SandboxMode:      "workspace-write",
		TempDir:          true,
		TempDirSeedFiles: ProbeTempDirSeedFiles(),
		GeminiDir:        HostTempDirPlaceholder,
	})
}

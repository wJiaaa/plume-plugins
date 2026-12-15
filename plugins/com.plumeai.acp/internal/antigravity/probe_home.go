// probe_home.go 为模型探测、隔离起名与 oneshot 单轮构造直跑隔离启动规格、搜索提示与只读种子清单：
// 临时目录创建、只读配置播种与回收均交由 enginekit.SpawnDirectProcess 统一执行。
package antigravity

import "github.com/wJiaaa/plume-plugins/pkg/enginekit"

// BinarySearchHints 返回从旧 manifest 完整迁移的 11 条跨平台 agy 可执行文件受控搜索提示。
func BinarySearchHints() []enginekit.BinarySearchHint {
	return []enginekit.BinarySearchHint{
		{Root: enginekit.SearchHintRootPath},
		{Root: enginekit.SearchHintRootHome, Subpath: ".antigravity/antigravity/bin"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".local/bin"},
		{Root: enginekit.SearchHintRootApplications, Subpath: "Antigravity.app/Contents/Resources/app/bin", OS: "darwin"},
		{Root: enginekit.SearchHintRootHome, Subpath: "Applications/Antigravity.app/Contents/Resources/app/bin", OS: "darwin"},
		{Root: enginekit.SearchHintRootUsrLocal, Subpath: "bin", OS: "darwin"},
		{Root: enginekit.SearchHintRootOpt, Subpath: "homebrew/bin", OS: "darwin"},
		{Root: enginekit.SearchHintRootUsrLocal, Subpath: "bin", OS: "linux"},
		{Root: enginekit.SearchHintRootOpt, Subpath: "antigravity/bin", OS: "linux"},
		{Root: enginekit.SearchHintRootLocalAppData, Subpath: "Programs/Antigravity/resources/app/bin", OS: "windows"},
		{Root: enginekit.SearchHintRootProgramFiles, Subpath: "Antigravity/resources/app/bin", OS: "windows"},
	}
}

// ProbeTempDirSeedFiles 返回隔离探针/oneshot 临时 --gemini-dir 所需的 4 个只读配置/凭证种子文件（绝不包含会话库）。
func ProbeTempDirSeedFiles() []enginekit.TempDirSeedFile {
	return []enginekit.TempDirSeedFile{
		{Source: "~/.gemini/antigravity-cli/settings.json", Target: "antigravity-cli/settings.json"},
		{Source: "~/.gemini/antigravity-cli/antigravity-oauth-token", Target: "antigravity-cli/antigravity-oauth-token"},
		{Source: "~/.gemini/antigravity-cli/cache/antigravity-keyring-unavailable", Target: "antigravity-cli/cache/antigravity-keyring-unavailable"},
		{Source: "~/.gemini/config/config.json", Target: "config/config.json"},
	}
}

// BuildIsolatedProbeProcessSpec 构造直跑隔离探测/起名/oneshot 进程启动规格：
// 通过 --gemini-dir ${PLUME_TEMP_DIR} 隔离会话落盘，使用空隔离 CWD，绝不污染真实会话库或项目目录。
func BuildIsolatedProbeProcessSpec(overridePath string) enginekit.ProcessSpec {
	return BuildProcessSpec(LaunchOptions{
		OverridePath:     overridePath,
		IsolatedTempDir:  true,
		TempDirSeedFiles: ProbeTempDirSeedFiles(),
		GeminiDir:        enginekit.TempDirArgPlaceholder,
	})
}

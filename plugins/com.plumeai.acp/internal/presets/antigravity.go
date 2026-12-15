// antigravity.go 定义 Antigravity (agy) 固定槽位预设。
// StripEnvPatterns（GEMINI_API_KEY / GOOGLE_* 等）严格限定仅本槽位生效，不污染 Gemini 等其他槽位。
package presets

import (
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
)

func buildAntigravityPreset() Preset {
	return Preset{
		ID:                          EngineAntigravity,
		DisplayName:                 "Antigravity (ACP)",
		Binary:                      antigravity.BinaryName,
		Args:                        append([]string(nil), antigravity.FixedLaunchArgs...),
		SearchHints:                 antigravity.BinarySearchHints(),
		Env:                         map[string]string{"AGY_CLI_DISABLE_AUTO_UPDATE": "true"},
		StripEnv:                    append([]string(nil), antigravity.StripEnvPatterns...),
		MinVersion:                  antigravity.MinVersion,
		AuthGuide:                   "Run `agy acp --login` in your terminal and retry.",
		SettingsOverrideKey:         "override_path",
		Dialect:                     antigravity.DefaultDialect,
		LinksFileMentions:           false,
		SupportsSteer:               true,
		SupportsPlanMode:            true,
		SupportsFork:                true,
		KeepsEverySession:           false,
		DeleteProbeSession:          false,
		DisableAutoAuthenticate:     false,
		DisableSetMode:              false,
		DisableLegacySetModel:       false,
		AcceptsUnadvertisedHTTPMCP:  true,
		ApplyAntigravityPromptRules: true,
		CompactCommand:              "/compact",
		HasQuotaMeter:               true,
	}
}

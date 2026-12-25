// preset.go 定义 Antigravity (agy) 独立 ACP 插件的预设、扩展钩子与配额控制器装配。
package main

import (
	"context"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/acpruntime"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.antigravity/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.antigravity/internal/ui"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	PluginID       = "com.plumeai.antigravity"
	PluginVersion  = "0.1.6"
	EngineID       = antigravity.EngineID
	SettingsSlotID = "antigravity-settings"
)

// QuotaOptions 转发配额控制器超时与冷却参数。
type QuotaOptions = ui.QuotaControllerOptions

// BuildConfig 组装 com.plumeai.antigravity 插件交给共享 acpruntime 的完整配置。
func BuildConfig(opts acpruntime.Options, qopts QuotaOptions) acpruntime.Config {
	if opts.NowFunc != nil {
		qopts.UseCustomClock = true
	}
	quotaCtrl := ui.NewQuotaController(qopts)

	spec := acpruntime.EngineSpec{
		ID:                             EngineID,
		DisplayName:                    "Antigravity (ACP)",
		Binary:                         antigravity.BinaryName,
		Args:                           append([]string(nil), antigravity.FixedLaunchArgs...),
		SearchHints:                    antigravity.BinarySearchHints(),
		Env:                            map[string]string{"AGY_CLI_DISABLE_AUTO_UPDATE": "true"},
		StripEnv:                       append([]string(nil), antigravity.StripEnvPatterns...),
		MinVersion:                     antigravity.MinVersion,
		AuthGuide:                      "Run `agy acp --login` in your terminal and retry.",
		AuthGuideZh:                    msgAntigravityAuthGuideZh,
		AuthGuideEn:                    "Run `agy acp --login` in your terminal and retry.",
		LoginCommand:                   antigravity.AgyLoginCommand,
		Dialect:                        antigravity.DefaultDialect,
		LinksFileMentions:              false,
		SupportsSteer:                  true,
		SupportsPlanMode:               true,
		SupportsFork:                   true,
		SupportsAutoTitle:              true,
		SupportsSSEStallRecovery:       true,
		KeepsEverySession:              false,
		DeleteProbeSession:             false,
		InsertParagraphBreakAfterUsage: true,
		RequireNotificationOwner:       true,
		BuildProcessSpec: func(overridePath, cwd string) enginekit.ProcessSpec {
			return antigravity.BuildProcessSpec(antigravity.LaunchOptions{
				OverridePath: overridePath,
				CWD:          cwd,
			})
		},
		BuildProbeProcessSpec: antigravity.BuildIsolatedProbeProcessSpec,
	}

	return acpruntime.Config{
		Identity: pluginapi.Identity{
			ID:      PluginID,
			Version: PluginVersion,
			API:     pluginapi.V2_13Range,
		},
		ToolConcurrency:    acpruntime.DefaultToolConcurrency,
		SettingsSlotID:     SettingsSlotID,
		SettingsTitleZh:    "Antigravity (ACP)",
		SettingsTitleEn:    "Antigravity (ACP)",
		SettingsSubtitleZh: msgAntigravitySettingsSubtitleZh,
		SettingsSubtitleEn: "Trusted direct-execution Antigravity CLI (agy) via ACP",
		SettingsIcon:       "gemini",
		SettingsPriority:   20,
		Engine:             spec,
		Hooks: acpruntime.EngineHooks{
			CheckVersion: func(ctx context.Context, overridePath string, resolve acpruntime.ResolveFunc, spawn acpruntime.SpawnFunc) (acpruntime.VersionCheckResult, error) {
				return antigravity.CheckVersion(ctx, antigravity.VersionCheckOptions{
					OverridePath: overridePath,
					Resolve:      resolve,
					Spawn:        spawn,
				})
			},
			FormatCLINotFound: func() string {
				return antigravity.MsgCLINotFound(antigravity.MinVersion)
			},
			FormatError: func(err error, sshEnvVar, _ string) (string, bool, bool) {
				if antigravity.IsUnauthorizedError(err) || acpkit.ClassifyErrorWithDialect(err, 0, antigravity.DefaultDialect) == acpkit.ErrCatAuthRequired {
					return antigravity.BuildAuthGuidance(sshEnvVar), true, true
				}
				return "", false, false
			},
			IsFatalAuthError: func(err error) bool {
				return antigravity.IsUnauthorizedError(err)
			},
			IsUnknownModelRetryable: func(err error) bool {
				return err != nil && acpruntime.IsUnknownModelError(err.Error())
			},
			DefuseSlash: func(text string, knownCommands []acpkit.SlashCommand) string {
				return acpruntime.DefuseSlashMentions(text, antigravity.WithheldCommands, knownCommands)
			},
			PreprocessPrompt: func(text string, isUserMessage bool) string {
				out, _ := acpruntime.PreprocessPrompt(text, isUserMessage, acpruntime.PromptBudgetBytes)
				return out
			},
			ExtractSubagentParentID: func(toolCallID string, _ acpkit.RawSessionUpdate) (string, bool) {
				return antigravity.DefaultDialect.IsSubagentToolCall(toolCallID)
			},
			ExtractVerificationURL: antigravity.ExtractVerifiedGoogleChallengeURL,
			RecoverVerification:    handleVerificationRecovery,
		},
		Quota:   quotaCtrl,
		Options: opts,
	}
}

func handleVerificationRecovery(
	interactCtx context.Context,
	promptCtx context.Context,
	run pluginsdk.EngineTurnRun,
	conn *acpkit.Connection,
	nativeSessionID string,
	verifiedURL string,
	origRes acpkit.PromptResult,
	_ error,
) (acpkit.PromptResult, error) {
	actionURL := verifiedURL
	if actionURL == "" {
		actionURL = antigravity.GoogleVerificationHelpURL
	}
	askReq := enginekit.BuildSingleAskHumanRequest(enginekit.SingleAskHumanSpec{
		Question:    msgVerificationPrompt,
		Options:     []string{msgVerificationContinueOpt, msgVerificationCancelOpt},
		ActionURL:   actionURL,
		ActionLabel: msgVerificationActionLabel,
	})
	ans, askErr := run.AskHuman(interactCtx, askReq)
	parsed := enginekit.ParseSingleAskHumanResult(askReq, ans)
	if askErr != nil || !parsed.Answered || parsed.Dismissed || parsed.Skipped || parsed.Expired || strings.Contains(parsed.First, msgVerificationCancelOpt) {
		return origRes, context.Canceled
	}
	return conn.RunPromptTurn(promptCtx, nativeSessionID, []acpkit.ContentBlock{
		{Type: "text", Text: antigravity.VerificationResumePrompt},
	}, nil, 0)
}

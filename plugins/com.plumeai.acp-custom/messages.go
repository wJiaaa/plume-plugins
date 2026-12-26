// messages.go 集中管理 com.plumeai.acp-custom 插件的双语设置页词表与运行时提示文案。
package main

import (
	"fmt"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	msgNotConfigured      = "尚未配置自定义 ACP 启动命令，请先在「设置 → 插件 → 自定义 ACP」中填写命令与参数。"
	msgCommandControlChar = "启动命令不得包含换行或 NUL 控制字符。"
	msgCommandDotDot      = "启动命令不得包含 .. 相对路径穿越段。"
	msgCommandNoSpace     = "启动命令仅填写可执行文件名或路径，参数请填在「启动参数」栏中。"
	msgArgsUnclosedQuote  = "启动参数存在未闭合的引号。"
	msgArgsTrailingEscape = "启动参数末尾存在未完成的转义反斜杠。"
	msgArgsControlChar    = "启动参数不得包含换行或 NUL 控制字符。"
	msgAuthMethodInvalid  = "认证方式 ID 不得包含控制字符或超过 128 字符。"
	msgCompactCmdInvalid  = "压缩命令必须以 / 开头且不得包含空白或控制字符（例如 /compact 或 /compress）。"
	msgSettingsSaved      = "配置已保存"
	msgSettingsSavedReset = "配置已保存，已重启自定义 ACP 进程池。"
	msgSaveFailedPrefix   = "保存配置失败："
	msgCompactNoSession   = "当前会话尚未建立可压缩的自定义 ACP 原生上下文。"
	msgForkNoSession      = "源会话尚未建立可分叉的有效自定义 ACP 原生会话。"
	msgForkUnsupported    = "当前自定义 ACP 服务端未宣告 sessionCapabilities.fork 能力。"
	msgSteerUnsupported   = "当前自定义 ACP 引擎不支持回合内并发引导，将排队在下一轮发送。"
	msgAutoCompactFailed  = "已达上下文压缩阈值，但主动预压缩失败（%s），继续直接发送本轮消息。"
	msgSessionRebuilt     = "原自定义 ACP 会话已失效无法恢复，已重建新会话继续。"
	msgEngineRefusal      = "自定义 ACP 服务端拒绝了本次请求或额度已耗尽。"
	msgEngineTurnFailed   = "自定义 ACP 执行失败并中止了本轮回复。"
)

func msgInvalidEnvEntry(entry string) string {
	return fmt.Sprintf("环境变量条目 %q 格式非法，必须为 KEY=VALUE。", entry)
}

func msgInvalidEnvKey(key string) string {
	return fmt.Sprintf("环境变量名 %q 非法，仅允许字母、数字与下划线且不能以数字开头。", key)
}

func msgForbiddenEnvKey(key string) string {
	return fmt.Sprintf("出于安全隔离限制，禁止注入危险环境变量 %q。", key)
}

func msgInvalidThresholdPct(pct int) string {
	return fmt.Sprintf("主动代压阈值 %d%% 超出允许范围（70%%–95%%）。", pct)
}

func msgCommandNotFound(cmd string) string {
	return fmt.Sprintf("未在系统 PATH 或指定路径找到命令 %q。", cmd)
}

type uiMessages struct {
	en bool

	title                     string
	subtitle                  string
	btnRecheck                string
	btnRecheckTip             string
	kpiCLILabel               string
	kpiNotConfigured          string
	kpiNotFound               string
	kpiReady                  string
	kpiCLITipFmt              string
	kpiModelsLabel            string
	kpiModelsUnprobed         string
	kpiModelsCache            string
	kpiModelsLive             string
	alertNotConfiguredTitle   string
	alertNotConfiguredText    string
	alertCLIErrTitle          string
	alertAuthWarnTitle        string
	fieldCommand              string
	phCommand                 string
	tipCommand                string
	fieldArgs                 string
	phArgs                    string
	tipArgs                   string
	fieldEnv                  string
	phEnv                     string
	tipEnv                    string
	fieldAuthMethod           string
	phAuthMethod              string
	tipAuthMethod             string
	fieldCompactCommand       string
	phCompactCommand          string
	tipCompactCommand         string
	fieldAutoCompactEnabled   string
	tipAutoCompactEnabled     string
	fieldAutoCompactThreshold string
	tipAutoCompactThreshold   string
	optPct75                  string
	optPct80                  string
	optPct85                  string
	optPct90                  string
	optPct95                  string
	diagTitle                 string
	diagPath                  string
	diagArgs                  string
	diagPlatform              string
	diagPool                  string
	diagPoolFmt               string
	diagCommands              string
	diagNone                  string
	helpTitle                 string
	helpText                  string
}

var zhMessages = uiMessages{
	en:                        false,
	title:                     "自定义 ACP",
	subtitle:                  "通过标准 ACP 协议接入任意本地或自研 CLI 智能体",
	btnRecheck:                "重新检测",
	btnRecheckTip:             "重新检测配置的 ACP 命令并刷新状态",
	kpiCLILabel:               "ACP 命令",
	kpiNotConfigured:          "未配置",
	kpiNotFound:               "未找到",
	kpiReady:                  "已就绪",
	kpiCLITipFmt:              "活跃连接 %d · 进行中回合 %d",
	kpiModelsLabel:            "可用模型",
	kpiModelsUnprobed:         "尚未探测",
	kpiModelsCache:            "指纹缓存",
	kpiModelsLive:             "实时探测",
	alertNotConfiguredTitle:   "尚未配置启动命令",
	alertNotConfiguredText:    "请在下方填写支持 ACP 协议的 CLI 命令与参数（例如 dsh 配 --profile acp，或 commandcode 配 acp），保存后即可探测模型并开始对话。",
	alertCLIErrTitle:          "命令不可用",
	alertAuthWarnTitle:        "登录态诊断",
	fieldCommand:              "ACP 启动命令",
	phCommand:                 "例如 dsh、commandcode 或 /usr/local/bin/my-acp",
	tipCommand:                "填写位于 PATH 中的可执行文件名或绝对路径（只填命令本身，参数填下一行）",
	fieldArgs:                 "启动参数",
	phArgs:                    "例如 --profile acp 或 --acp（支持引号包裹含空格参数）",
	tipArgs:                   "以空格分隔的命令行参数，不使用 Shell 展开以保障安全",
	fieldEnv:                  "附加环境变量",
	phEnv:                     "KEY=VALUE，多条用分号 ; 分隔（例如 FOO=1; BAR=hello）",
	tipEnv:                    "仅用于向目标 ACP 进程注入非危险环境变量，禁止 DYLD_*/LD_*/NODE_OPTIONS 等注入键",
	fieldAuthMethod:           "认证方式 ID（可选）",
	phAuthMethod:              "留空则按对端宣告自动选择",
	tipAuthMethod:             "可选传入 ACP authenticate / auth/login 的 methodId",
	fieldCompactCommand:       "上下文压缩命令（可选）",
	phCompactCommand:          "默认 /compact（例如 Gemini 类可填 /compress）",
	tipCompactCommand:         "手动压缩或达到高水位主动代压时向对端发送的斜杠命令",
	fieldAutoCompactEnabled:   "高水位主动代压上下文",
	tipAutoCompactEnabled:     "默认关闭；开启后复用会话上下文峰值达到阈值时，在下一轮消息前自动先执行一次压缩",
	fieldAutoCompactThreshold: "主动代压触发阈值",
	tipAutoCompactThreshold:   "上下文峰值占用达到窗口该比例后触发回合前自动压缩",
	optPct75:                  "75%",
	optPct80:                  "80%",
	optPct85:                  "85%",
	optPct90:                  "90%（推荐）",
	optPct95:                  "95%",
	diagTitle:                 "环境与运行诊断",
	diagPath:                  "解析路径",
	diagArgs:                  "生效参数",
	diagPlatform:              "运行平台与指纹",
	diagPool:                  "共享常驻进程池",
	diagPoolFmt:               "活跃配置档 %d · 进行中回合 %d",
	diagCommands:              "斜杠命令",
	diagNone:                  "无",
	helpTitle:                 "接入说明",
	helpText:                  "支持任何遵循 ACP v1/v2 stdio JSON-RPC 的 CLI 智能体；若对端需要终端登录，请先在终端完成对应 CLI 登录，再点击「重新检测」与「刷新模型」。",
}

var enMessages = uiMessages{
	en:                        true,
	title:                     "Custom ACP",
	subtitle:                  "Connect any standard ACP-compatible CLI agent via stdio JSON-RPC",
	btnRecheck:                "Recheck",
	btnRecheckTip:             "Re-probe the configured ACP binary and refresh diagnostics",
	kpiCLILabel:               "ACP CLI",
	kpiNotConfigured:          "Not configured",
	kpiNotFound:               "Not found",
	kpiReady:                  "Ready",
	kpiCLITipFmt:              "Profiles %d · Turns %d",
	kpiModelsLabel:            "Models",
	kpiModelsUnprobed:         "Not probed",
	kpiModelsCache:            "Cached",
	kpiModelsLive:             "Live",
	alertNotConfiguredTitle:   "Command not configured",
	alertNotConfiguredText:    "Enter an ACP-compatible CLI command and arguments below (e.g. dsh with --profile acp, or commandcode with acp), then save to probe models.",
	alertCLIErrTitle:          "CLI unavailable",
	alertAuthWarnTitle:        "Authentication notice",
	fieldCommand:              "ACP command",
	phCommand:                 "e.g. dsh, commandcode, or /usr/local/bin/my-acp",
	tipCommand:                "Executable name on PATH or absolute path (put flags in Arguments below)",
	fieldArgs:                 "Launch arguments",
	phArgs:                    "e.g. --profile acp or --acp (quotes supported)",
	tipArgs:                   "Space-separated CLI arguments parsed safely without invoking a shell",
	fieldEnv:                  "Extra environment variables",
	phEnv:                     "KEY=VALUE entries separated by ; (e.g. FOO=1; BAR=hello)",
	tipEnv:                    "Optional environment variables for the ACP process; dangerous injection keys (DYLD_*, LD_*, NODE_OPTIONS, etc.) are blocked",
	fieldAuthMethod:           "Auth method ID (optional)",
	phAuthMethod:              "Leave blank to auto-select from agent capabilities",
	tipAuthMethod:             "Optional ACP authMethodId passed during session authentication",
	fieldCompactCommand:       "Compaction slash command (optional)",
	phCompactCommand:          "Default /compact (e.g. /compress)",
	tipCompactCommand:         "Slash command sent for manual compaction or proactive threshold compaction",
	fieldAutoCompactEnabled:   "Proactive context auto-compaction",
	tipAutoCompactEnabled:     "Off by default; automatically compacts a reused session before the next turn once peak context reaches the threshold",
	fieldAutoCompactThreshold: "Auto-compaction threshold",
	tipAutoCompactThreshold:   "Trigger pre-turn compaction once peak context reaches this share of the model window",
	optPct75:                  "75%",
	optPct80:                  "80%",
	optPct85:                  "85%",
	optPct90:                  "90% (recommended)",
	optPct95:                  "95%",
	diagTitle:                 "Environment & diagnostics",
	diagPath:                  "Resolved path",
	diagArgs:                  "Effective args",
	diagPlatform:              "Platform & fingerprint",
	diagPool:                  "Shared process pool",
	diagPoolFmt:               "Active profiles %d · Active turns %d",
	diagCommands:              "Slash commands",
	diagNone:                  "None",
	helpTitle:                 "Setup guide",
	helpText:                  "Works with any CLI agent speaking ACP v1/v2 over stdio JSON-RPC. If the CLI requires interactive sign-in, authenticate in your terminal first, then click Recheck and Refresh models.",
}

func uiMessagesFor(locale string) uiMessages {
	if pluginapi.NormalizeLocale(locale) == pluginapi.LocaleEn {
		return enMessages
	}
	return zhMessages
}

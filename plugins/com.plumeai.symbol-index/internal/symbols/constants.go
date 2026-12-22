// constants.go 定义插件身份标识、符号索引上限、缓存周期与哨兵错误。
package symbols

import (
	"errors"
	"time"
)

const (
	// PluginID 是本插件在官方市场与宿主清单中的唯一反向域名标识。
	PluginID = "com.plumeai.symbol-index"
	// DefaultVersion 与 manifest.json 保持一致，供 hello 握手与市场校验门禁核验。
	DefaultVersion = "0.1.0"
	// SettingsSlotID 是设置页 TSX 槽位标识。
	SettingsSlotID = "settings"
	// ToolName 暴露给 Agent 的只读符号检索工具名称。
	ToolName = "symbol"

	// MaxFileBytes 单文件最大索引字节数（800KB），超出直接跳过。
	MaxFileBytes int64 = 800 * 1024
	// MaxSymbols 单个工作区符号索引硬上限（40000），到达后停止追加并标记 Truncated。
	MaxSymbols = 40_000
	// DefaultCacheTTL 工作区索引默认缓存有效期（10 分钟）。
	DefaultCacheTTL = 10 * time.Minute
	// MinInteractiveQueryRunes 设置页试搜要求的最小查询字符数（2 个 rune）。
	MinInteractiveQueryRunes = 2
	// DefaultSearchLimit 未指定 Limit 时的默认最大返回条数。
	DefaultSearchLimit = 50
	// MaxSearchLimit 单次查询最多返回的符号条数。
	MaxSearchLimit = 200
)

var (
	// ErrWorkspaceRequired 表示未提供有效的工作区根目录路径。
	ErrWorkspaceRequired = errors.New("symbols: workspace root directory is required")
	// ErrQueryTooShort 表示交互试搜查询长度不足 2 个字符。
	ErrQueryTooShort = errors.New("symbols: interactive search query must be at least 2 characters")
	// ErrEmptyQuery 表示未提供查询词且未指定任何过滤条件。
	ErrEmptyQuery = errors.New("symbols: query or filter is required")
)

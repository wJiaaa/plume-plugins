// i18n.go 集中维护后端工具摘要与错误提示的中英双语词表。
package symbols

import "strings"

type backendCopy struct {
	toolSummaryBase      string
	toolInvalidArgs      string
	toolMissingQuery     string
	queryTooShort        string
	workspaceMissing     string
	openFileFailed       string
	lspInvalidArgs       string
	lspRenameInvalidArgs string
}

var (
	zhCopy = backendCopy{
		toolSummaryBase:      "查找符号",
		toolInvalidArgs:      "symbol 参数 JSON 无效。",
		toolMissingQuery:     "缺少有效的查询条件 query。",
		queryTooShort:        "请输入至少 2 个字符",
		workspaceMissing:     "请先选择或打开一个项目工作区。",
		openFileFailed:       "无法打开文件预览",
		lspInvalidArgs:       "lsp: 参数无效",
		lspRenameInvalidArgs: "lsp_rename: 参数无效",
	}
	enCopy = backendCopy{
		toolSummaryBase:      "Find symbols",
		toolInvalidArgs:      "Invalid JSON arguments for symbol tool.",
		toolMissingQuery:     "Missing required query or filter.",
		queryTooShort:        "Enter at least 2 characters",
		workspaceMissing:     "Select or open a project workspace first.",
		openFileFailed:       "Failed to open file preview",
		lspInvalidArgs:       "lsp: invalid arguments",
		lspRenameInvalidArgs: "lsp_rename: invalid arguments",
	}
)

func copyForLocale(locale string) backendCopy {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "en") {
		return enCopy
	}
	return zhCopy
}

func formatToolSummary(locale, query string) string {
	c := copyForLocale(locale)
	if q := strings.TrimSpace(query); q != "" {
		return c.toolSummaryBase + " " + q
	}
	return c.toolSummaryBase
}

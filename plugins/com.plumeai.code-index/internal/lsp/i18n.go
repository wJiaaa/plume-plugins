// i18n.go 集中维护 LSP 后端工具结果、诊断提示与安装指引的中英双语词表。
package lsp

import (
	"fmt"
	"strings"
)

type lspCopy struct {
	diagErrorsHeaderFmt string
	diagAllHeaderFmt    string
	diagMoreOmittedFmt  string

	installHintTS         string
	installHintPython     string
	installHintGo         string
	installHintRust       string
	installHintCPP        string
	installHintGenericFmt string

	errManagerNotInit          string
	errMissingOperation        string
	errUseRenameTool           string
	errMissingWorkspaceQuery   string
	errMissingWorkspaceRename  string
	errMissingPathForOpFmt     string
	errRenameMissingPath       string
	errUnsupportedFileLangFmt  string
	errRenameMissingNewName    string
	errRenameFailedFmt         string
	errRenameApplyFailedFmt    string
	errRenamePreviewFailedFmt  string
	errReadFileFailedFmt       string
	errFileNotReadableFmt      string
	errRenameMissingServerFmt  string
	errRenameStartingServerFmt string
	errFallbackSearchFailedFmt string
	msgServerColdStartingFmt   string
	errOpFailedFmt             string
	msgNoHoverInfo             string
	msgNoDiagnosticsFmt        string
	errUnsupportedOpFmt        string
	errWorkspaceSymbolNoQuery  string
	errCannotInferLang         string
	errWorkspaceSymbolFailFmt  string

	errNeedLineOrSymbolFmt    string
	summaryRenamePrefix       string
	summaryDiagPrefix         string
	summaryQueryPrefix        string
	fallbackHeaderFmt         string
	fallbackTruncated         string
	colonSuffix               string
	fallbackStartingNoteFmt   string
	fallbackMissingNoteFmt    string
	noLocationsFmt            string
	foundLocationsFmt         string
	noDocSymbolsFmt           string
	docSymbolsHeaderFmt       string
	noWorkspaceSymbolsFmt     string
	workspaceSymbolsHeaderFmt string
	noCallHierarchy           string
	callHierarchyHeaderFmt    string
	callHierarchyIncomingFmt  string
	callHierarchyOutgoingFmt  string
	callHierarchyEmpty        string

	renameNoChanges        string
	renameFileGroupFmt     string
	renamePreviewHeaderFmt string
	renameAppliedHeaderFmt string
	isEnglish              bool
}

var (
	zhLSPCopy = lspCopy{
		diagErrorsHeaderFmt: "LSP 错误诊断（%s，共 %d 条错误）：",
		diagAllHeaderFmt:    "LSP 诊断（%s，共 %d 条）：",
		diagMoreOmittedFmt:  "\n  … 另有 %d 条未展示（上限 %d 条）",

		installHintTS: "未检测到 TypeScript/JavaScript 语言服务器（typescript-language-server 或 vtsls）。请安装其一后重试：\n" +
			"  • npm install -g typescript-language-server typescript\n" +
			"  • 或 npm install -g @vtsls/language-server typescript",
		installHintPython: "未检测到 Python 语言服务器（basedpyright-langserver / pyright-langserver / pylsp）。请安装其一后重试：\n" +
			"  • pip install basedpyright\n" +
			"  • 或 npm install -g pyright\n" +
			"  • 或 pip install python-lsp-server",
		installHintGo: "未检测到 Go 语言服务器（gopls）。请安装后重试：\n" +
			"  • go install golang.org/x/tools/gopls@latest",
		installHintRust: "未检测到 Rust 语言服务器（rust-analyzer）。请安装后重试：\n" +
			"  • rustup component add rust-analyzer",
		installHintCPP: "未检测到 C/C++ 语言服务器（clangd）。请安装后重试：\n" +
			"  • macOS: brew install llvm（并将 llvm/bin 加入 PATH）\n" +
			"  • Linux: sudo apt install clangd\n" +
			"  • Windows: winget install LLVM.LLVM",
		installHintGenericFmt: "未检测到语言 %q 对应的语言服务器。",

		errManagerNotInit:          "LSP 管理器未初始化。",
		errMissingOperation:        "lsp 缺少必需参数 operation。",
		errUseRenameTool:           "lsp 工具仅支持只读语义查询；执行重命名请改用 lsp_rename 工具。",
		errMissingWorkspaceQuery:   "缺少工作区目录，无法执行 LSP 查询。",
		errMissingWorkspaceRename:  "缺少工作区目录，无法执行 LSP rename。",
		errMissingPathForOpFmt:     "操作 %s 缺少必需参数 path。",
		errRenameMissingPath:       "lsp_rename 缺少必需参数 path。",
		errUnsupportedFileLangFmt:  "文件 %s 所属语言暂不支持 LSP。",
		errRenameMissingNewName:    "lsp_rename 缺少必需参数 new_name。",
		errRenameFailedFmt:         "LSP rename 失败：%v",
		errRenameApplyFailedFmt:    "LSP rename 应用失败：%v",
		errRenamePreviewFailedFmt:  "LSP rename 预览失败：%v",
		errReadFileFailedFmt:       "读取文件失败：%v",
		errFileNotReadableFmt:      "无法读取文件（非普通文件、符号链接或超过 4 MiB 上限）：%s",
		errRenameMissingServerFmt:  "拒绝执行 rename：缺少 %s 语言服务器，绝不降级为文本替换。\n%s",
		errRenameStartingServerFmt: "拒绝执行 rename：%s 语言服务器正在后台冷启动，文本替换极易遗漏别名导入与作用域遮蔽，请稍后重试。",
		errFallbackSearchFailedFmt: "降级文本搜索失败：%v",
		msgServerColdStartingFmt:   "%s 语言服务器正在后台冷启动，本次请求已快速返回；后台初始化仍在进行，请稍后重试即可使用精确 LSP 查询。",
		errOpFailedFmt:             "LSP %s 失败：%v",
		msgNoHoverInfo:             "该位置无悬停类型或文档信息。",
		msgNoDiagnosticsFmt:        "%s 无诊断问题。",
		errUnsupportedOpFmt:        "不支持的 lsp 操作：%s",
		errWorkspaceSymbolNoQuery:  "workspaceSymbol 缺少 query 参数。",
		errCannotInferLang:         "无法推断工作区语言，请提供 path 或 language 参数。",
		errWorkspaceSymbolFailFmt:  "LSP workspaceSymbol 失败：%v",

		errNeedLineOrSymbolFmt:    "操作 %s 需提供 line 或 symbol 参数",
		summaryRenamePrefix:       "重命名符号 ",
		summaryDiagPrefix:         "检查诊断 ",
		summaryQueryPrefix:        "查符号 ",
		fallbackHeaderFmt:         "文本搜索找到 %d 处 %q",
		fallbackTruncated:         "（已达上限截断）",
		colonSuffix:               "：",
		fallbackStartingNoteFmt:   "\n\n[注意] %s 语言服务器正在后台冷启动，本次先返回文本搜索结果（可能漏掉别名导入、重导出链与作用域遮蔽），稍后重试即可使用精确语义查询。",
		fallbackMissingNoteFmt:    "\n\n[注意] 当前为文本搜索降级结果，可能漏掉别名导入、重导出链与作用域遮蔽。\n%s",
		noLocationsFmt:            "未找到 %s 结果。",
		foundLocationsFmt:         "找到 %d 处 %s：",
		noDocSymbolsFmt:           "%s 未发现文档符号。",
		docSymbolsHeaderFmt:       "%s 文档符号：",
		noWorkspaceSymbolsFmt:     "工作区中未找到匹配 %q 的符号。",
		workspaceSymbolsHeaderFmt: "工作区符号 %q（共 %d 条）：",
		noCallHierarchy:           "该位置未找到调用层级信息。",
		callHierarchyHeaderFmt:    "调用层级 [%s] %s：",
		callHierarchyIncomingFmt:  "\n上游调用者（%d）：",
		callHierarchyOutgoingFmt:  "\n下游被调目标（%d）：",
		callHierarchyEmpty:        "\n  （无上下游调用记录）",

		renameNoChanges:        "未产生任何重命名变更。",
		renameFileGroupFmt:     "\n%s（%d 处）：",
		renamePreviewHeaderFmt: "重命名预览（共涉及 %d 个文件、%d 处修改；可使用 edit 逐处应用，或传入 apply=true 自动应用）：",
		renameAppliedHeaderFmt: "已通过语言服务器完成重命名（共更新 %d 个文件、%d 处）：",
	}

	enLSPCopy = lspCopy{
		diagErrorsHeaderFmt: "LSP error diagnostics (%s, %d errors):",
		diagAllHeaderFmt:    "LSP diagnostics (%s, %d items):",
		diagMoreOmittedFmt:  "\n  ... %d more omitted (limit %d)",

		installHintTS: "No TypeScript/JavaScript language server detected (typescript-language-server or vtsls). Install one and retry:\n" +
			"  • npm install -g typescript-language-server typescript\n" +
			"  • or npm install -g @vtsls/language-server typescript",
		installHintPython: "No Python language server detected (basedpyright-langserver / pyright-langserver / pylsp). Install one and retry:\n" +
			"  • pip install basedpyright\n" +
			"  • or npm install -g pyright\n" +
			"  • or pip install python-lsp-server",
		installHintGo: "No Go language server detected (gopls). Install it and retry:\n" +
			"  • go install golang.org/x/tools/gopls@latest",
		installHintRust: "No Rust language server detected (rust-analyzer). Install it and retry:\n" +
			"  • rustup component add rust-analyzer",
		installHintCPP: "No C/C++ language server detected (clangd). Install it and retry:\n" +
			"  • macOS: brew install llvm (and add llvm/bin to PATH)\n" +
			"  • Linux: sudo apt install clangd\n" +
			"  • Windows: winget install LLVM.LLVM",
		installHintGenericFmt: "No language server detected for language %q.",

		errManagerNotInit:          "LSP manager is not initialized.",
		errMissingOperation:        "lsp requires the 'operation' parameter.",
		errUseRenameTool:           "The lsp tool only supports read-only semantic queries; use lsp_rename to rename symbols.",
		errMissingWorkspaceQuery:   "Workspace root is required to run LSP queries.",
		errMissingWorkspaceRename:  "Workspace root is required to run LSP rename.",
		errMissingPathForOpFmt:     "Operation %s requires the 'path' parameter.",
		errRenameMissingPath:       "lsp_rename requires the 'path' parameter.",
		errUnsupportedFileLangFmt:  "LSP is not supported for file %s.",
		errRenameMissingNewName:    "lsp_rename requires the 'new_name' parameter.",
		errRenameFailedFmt:         "LSP rename failed: %v",
		errRenameApplyFailedFmt:    "LSP rename apply failed: %v",
		errRenamePreviewFailedFmt:  "LSP rename preview failed: %v",
		errReadFileFailedFmt:       "Failed to read file: %v",
		errFileNotReadableFmt:      "Cannot read file (not a regular file, symlink, or exceeds 4 MiB limit): %s",
		errRenameMissingServerFmt:  "Refusing to rename: %s language server is missing and text fallback is disabled.\n%s",
		errRenameStartingServerFmt: "Refusing to rename: %s language server is cold-starting in the background; retry shortly for semantic rename.",
		errFallbackSearchFailedFmt: "Fallback text search failed: %v",
		msgServerColdStartingFmt:   "%s language server is cold-starting in the background. Initialization continues asynchronously; retry shortly for exact LSP results.",
		errOpFailedFmt:             "LSP %s failed: %v",
		msgNoHoverInfo:             "No hover type or documentation available at this position.",
		msgNoDiagnosticsFmt:        "No diagnostics for %s.",
		errUnsupportedOpFmt:        "Unsupported lsp operation: %s",
		errWorkspaceSymbolNoQuery:  "workspaceSymbol requires the 'query' parameter.",
		errCannotInferLang:         "Cannot infer workspace language; provide 'path' or 'language'.",
		errWorkspaceSymbolFailFmt:  "LSP workspaceSymbol failed: %v",

		errNeedLineOrSymbolFmt:    "Operation %s requires either 'line' or 'symbol'",
		summaryRenamePrefix:       "Rename symbol ",
		summaryDiagPrefix:         "Diagnostics ",
		summaryQueryPrefix:        "LSP ",
		fallbackHeaderFmt:         "Text search found %d matches for %q",
		fallbackTruncated:         " (truncated)",
		colonSuffix:               ":",
		fallbackStartingNoteFmt:   "\n\n[Note] %s language server is cold-starting; returning text search results for now (may miss aliased imports, re-exports, or shadowed symbols). Retry shortly for exact semantic results.",
		fallbackMissingNoteFmt:    "\n\n[Note] Falling back to text search (may miss aliased imports, re-exports, or shadowed symbols).\n%s",
		noLocationsFmt:            "No %s results found.",
		foundLocationsFmt:         "Found %d %s locations:",
		noDocSymbolsFmt:           "No document symbols found in %s.",
		docSymbolsHeaderFmt:       "Document symbols in %s:",
		noWorkspaceSymbolsFmt:     "No workspace symbols matching %q.",
		workspaceSymbolsHeaderFmt: "Workspace symbols matching %q (%d):",
		noCallHierarchy:           "No call hierarchy available at this position.",
		callHierarchyHeaderFmt:    "Call hierarchy [%s] %s:",
		callHierarchyIncomingFmt:  "\nIncoming callers (%d):",
		callHierarchyOutgoingFmt:  "\nOutgoing callees (%d):",
		callHierarchyEmpty:        "\n  (no incoming or outgoing calls)",

		renameNoChanges:        "No rename changes produced.",
		renameFileGroupFmt:     "\n%s (%d edits):",
		renamePreviewHeaderFmt: "Rename preview (%d files, %d edits; apply manually with edit or pass apply=true to commit):",
		renameAppliedHeaderFmt: "Renamed via language server (%d files updated, %d edits):",
		isEnglish:              true,
	}
)

func copyForLocale(locale string) lspCopy {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "en") {
		return enLSPCopy
	}
	return zhLSPCopy
}

func (c lspCopy) installHint(lang Language) string {
	switch lang {
	case LangTypeScript:
		return c.installHintTS
	case LangPython:
		return c.installHintPython
	case LangGo:
		return c.installHintGo
	case LangRust:
		return c.installHintRust
	case LangCPP:
		return c.installHintCPP
	default:
		return fmt.Sprintf(c.installHintGenericFmt, lang)
	}
}

func (c lspCopy) formatSymbolNotFound(path, symbol string) string {
	if c.isEnglish {
		return fmt.Sprintf("Symbol %q not found in %s", symbol, path)
	}
	return fmt.Sprintf("在文件 %s 中未找到符号 %q", path, symbol)
}

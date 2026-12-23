// i18n.go 集中管理 sshcore Excel 模板表头、示例行与导入校验原因文案。
package sshcore

import "strings"

const (
	xlsxReasonFormulaOrPwdRisk = "含公式或密码列风险前缀，已禁用勾选"
	xlsxReasonFormulaCell      = "含公式单元格，已禁用勾选"
	xlsxReasonMissingRequired  = "缺少必填字段（名称/主机地址/用户名/密码）"
	xlsxReasonInvalidPort      = "端口非法（须为 1-65535）"
	xlsxReasonDuplicateHost    = "重复主机（已存在相同 用户名@地址:端口）"
	xlsxReasonSeparator        = "；"
)

func templateXLSXRows() [][]string {
	return [][]string{
		{"名称", "主机地址", "端口", "用户名", "密码", "分组", "标签", "备注"},
		{"prod-web-01", "198.51.100.10", "22", "root", "replace-me", "生产环境", "web,nginx", "示例行，导入前请替换为真实信息"},
	}
}

func looksLikeHeaderRow(cells []string) bool {
	c0 := strings.ToLower(strings.TrimSpace(cells[0]))
	c1 := strings.ToLower(strings.TrimSpace(cells[1]))
	return (c0 == "名称" || c0 == "name" || c0 == "主机名") &&
		(c1 == "主机地址" || c1 == "host" || c1 == "address" || c1 == "ip")
}

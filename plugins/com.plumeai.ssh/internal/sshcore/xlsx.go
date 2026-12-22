// xlsx.go 实现纯 Go .xlsx 模板生成、ZIP Bomb 限流读取、公式注入检测、脱敏预览转换与批量导入提交。
package sshcore

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

const (
	// MaxXLSXEntryBytes 限制单个 .xlsx ZIP 条目解压后的最大字节数（16 MiB），彻底防止 ZIP Bomb OOM。
	MaxXLSXEntryBytes int64 = 16 * 1024 * 1024
	// MaxXLSXRows 限制单张工作表解析的最大行数。
	MaxXLSXRows = 10000
	// MaxXLSXCells 限制单张工作表解析的最大单元格总数。
	MaxXLSXCells = 100000
	// MaxXLSXSharedStrings 限制共享字符串表（xl/sharedStrings.xml）的最大条目数。
	MaxXLSXSharedStrings = 100000
)

// ErrXLSXLimitExceeded 表示 .xlsx 文件超出安全体积、行数或单元格数上限（疑似 ZIP Bomb）。
var ErrXLSXLimitExceeded = errors.New("ssh: xlsx exceeds safety limits")

type xlsxSI struct {
	T string    `xml:"t"`
	R []xlsxRun `xml:"r"`
}

type xlsxRun struct {
	T string `xml:"t"`
}

type xlsxWorksheet struct {
	Rows []xlsxRow `xml:"sheetData>row"`
}

type xlsxRow struct {
	Num   int        `xml:"r,attr"`
	Cells []xlsxCell `xml:"c"`
}

type xlsxCell struct {
	Ref     string       `xml:"r,attr"`
	Type    string       `xml:"t,attr"`
	Formula *xlsxFormula `xml:"f"`
	Value   string       `xml:"v"`
	Inline  *xlsxSI      `xml:"is"`
}

type xlsxFormula struct {
	Body string `xml:",chardata"`
}

// Public 将包含密码的宿主内部预览结果转换为零密码字段的脱敏预览快照。
func (p ImportPreview) Public() PublicImportPreview {
	rows := make([]PublicImportRow, len(p.Rows))
	for i, r := range p.Rows {
		rows[i] = PublicImportRow{
			RowNum:      r.RowNum,
			Name:        r.Name,
			Address:     r.Address,
			Port:        r.Port,
			User:        r.User,
			HasPassword: strings.TrimSpace(r.Password) != "",
			Group:       r.Group,
			Tags:        slices.Clone(r.Tags),
			Notes:       r.Notes,
			HasFormula:  r.HasFormula,
			Duplicate:   r.Duplicate,
			Selectable:  r.Selectable,
			Selected:    r.Selected,
			Reason:      r.Reason,
		}
	}
	return PublicImportPreview{
		Path:         p.Path,
		Rows:         rows,
		ValidCount:   p.ValidCount,
		FormulaCount: p.FormulaCount,
		ErrorCount:   p.ErrorCount,
		DuplicateCnt: p.DuplicateCnt,
	}
}

// DefaultDownloadsDir 返回当前用户的默认下载目录路径（若不存在则回退至用户家目录）。
func DefaultDownloadsDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "."
	}
	dl := filepath.Join(home, "Downloads")
	if info, err := os.Stat(dl); err == nil && info.IsDir() {
		return dl
	}
	return home
}

// ExportTemplate 向指定路径原子导出标准 .xlsx 模板（走 atomicfile.WritePrivate，零第三方依赖）。
func ExportTemplate(targetPath string) error {
	clean := strings.TrimSpace(targetPath)
	if clean == "" {
		return fmt.Errorf("%w: export path required", ErrInvalidArgument)
	}
	if err := os.MkdirAll(filepath.Dir(clean), 0o755); err != nil {
		return err
	}
	data, err := BuildTemplateXLSX()
	if err != nil {
		return err
	}
	return writePrivateFile(clean, data)
}

// BuildTemplateXLSX 生成标准 OOXML .xlsx 模板字节流（表头 + 示例行）。
func BuildTemplateXLSX() ([]byte, error) {
	rows := [][]string{
		{"名称", "主机地址", "端口", "用户名", "密码", "分组", "标签", "备注"},
		{"prod-web-01", "198.51.100.10", "22", "root", "replace-me", "生产环境", "web,nginx", "示例行，导入前请替换为真实信息"},
	}
	return BuildXLSXBytes(rows)
}

// BuildXLSXBytes 将二维字符串表格编码为标准 .xlsx 字节流（供模板导出与单元测试共用）。
func BuildXLSXBytes(rows [][]string) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	files := map[string]string{
		"[Content_Types].xml":        `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/><Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/><Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/></Types>`,
		"_rels/.rels":                `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/></Relationships>`,
		"xl/workbook.xml":            `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="SSHHosts" sheetId="1" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/><Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/></Relationships>`,
		"xl/styles.xml":              `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><fonts count="1"><font><sz val="11"/><name val="Calibri"/></font></fonts><fills count="1"><fill><patternFill patternType="none"/></fill></fills><borders count="1"><border/></borders><cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs><cellXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/></cellXfs></styleSheet>`,
		"xl/worksheets/sheet1.xml":   buildSheetXML(rows),
	}

	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			return nil, err
		}
		if _, err := io.WriteString(w, content); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ParseImportXLSX 解析 .xlsx 文件并结合现有主机库生成导入预览（含公式/注入风险行禁用勾选，严防 ZIP Bomb）。
func ParseImportXLSX(path string, store *Store) (ImportPreview, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return ImportPreview{}, fmt.Errorf("ssh: open xlsx: %w", err)
	}
	defer func() { _ = zr.Close() }()

	sst, err := readSharedStrings(&zr.Reader)
	if err != nil {
		return ImportPreview{}, err
	}
	sheetData, err := readFirstWorksheet(&zr.Reader)
	if err != nil {
		return ImportPreview{}, err
	}

	preview := ImportPreview{Path: path}
	seenEndpoints := map[string]bool{}

	for idx, xrow := range sheetData.Rows {
		rowNum := xrow.Num
		if rowNum <= 0 {
			rowNum = idx + 1
		}
		cells := make([]string, 8)
		hasFormula := false
		pwdFormulaRisk := false
		nonEmpty := false

		for ci, c := range xrow.Cells {
			col := ci
			if c.Ref != "" {
				if parsedCol := colLettersToIndex(c.Ref); parsedCol >= 0 {
					col = parsedCol
				}
			}
			val, isFormula := decodeXLSXCell(c, sst)
			if isFormula {
				hasFormula = true
				if col == 4 {
					pwdFormulaRisk = true
				}
			}
			if strings.TrimSpace(val) != "" {
				nonEmpty = true
			}
			if col >= 0 && col < len(cells) {
				if col == 4 {
					cells[col] = val
				} else {
					cells[col] = strings.TrimSpace(val)
				}
			}
		}
		if !nonEmpty && !hasFormula {
			continue
		}
		if idx == 0 && !hasFormula && looksLikeHeaderRow(cells) {
			continue
		}

		item := validateImportRow(rowNum, cells, importRowFormulaFlags{
			hasFormula:     hasFormula,
			pwdFormulaRisk: pwdFormulaRisk,
		}, store, seenEndpoints)
		preview.Rows = append(preview.Rows, item)
		switch {
		case item.HasFormula:
			preview.FormulaCount++
		case item.Duplicate:
			preview.DuplicateCnt++
		case !item.Selectable:
			preview.ErrorCount++
		default:
			preview.ValidCount++
		}
	}
	return preview, nil
}

// CommitImport 将预览中用户已勾选且允许导入（Selectable && Selected && !HasFormula）的行写入加密主机库。
func CommitImport(ctx context.Context, store *Store, preview ImportPreview) (ImportCommitResult, error) {
	return CommitImportSelectedRows(ctx, store, preview, nil)
}

// CommitImportSelectedRows 按可选行号集合提交预览中合法且非公式行；selectedRowNums 为 nil 时按行内 Selected 标志提交。
func CommitImportSelectedRows(ctx context.Context, store *Store, preview ImportPreview, selectedRowNums map[int]bool) (ImportCommitResult, error) {
	if store == nil {
		return ImportCommitResult{}, errors.New("ssh: store unavailable")
	}
	var res ImportCommitResult
	for _, row := range preview.Rows {
		chosen := row.Selected
		if selectedRowNums != nil {
			chosen = selectedRowNums[row.RowNum]
		}
		if !chosen || !row.Selectable || row.HasFormula {
			res.Skipped++
			continue
		}
		pub, uerr := store.Upsert(ctx, HostInput{
			Name:     row.Name,
			Address:  row.Address,
			Port:     row.Port,
			User:     row.User,
			Password: row.Password,
			Group:    row.Group,
			Tags:     row.Tags,
			Notes:    row.Notes,
		})
		if uerr != nil {
			return res, uerr
		}
		res.Imported++
		res.Hosts = append(res.Hosts, pub)
	}
	return res, nil
}

// CommitStructuredImport 将结构化主机条目批量校验后写入加密主机库（跳过重复端点，严拒公式注入风险行）。
func CommitStructuredImport(ctx context.Context, store *Store, rows []HostInput) (ImportCommitResult, error) {
	if store == nil {
		return ImportCommitResult{}, errors.New("ssh: store unavailable")
	}
	seen := map[string]bool{}
	var res ImportCommitResult
	for _, in := range rows {
		port := in.Port
		if port == 0 {
			port = DefaultSSHPort
		}
		name := strings.TrimSpace(in.Name)
		addr := strings.TrimSpace(in.Address)
		user := strings.TrimSpace(in.User)
		group := strings.TrimSpace(in.Group)
		notes := strings.TrimSpace(in.Notes)
		needPwd := strings.EqualFold(strings.TrimSpace(in.AuthType), AuthTypePassword)
		if name == "" || addr == "" || user == "" || (needPwd && strings.TrimSpace(in.Password) == "") || port < 1 || port > 65535 {
			res.Skipped++
			continue
		}
		if hasStructuredFormulaRisk(name, addr, user, in.Password, group, notes, in.KeyPath, in.ProxyJump, in.Tags) {
			res.Skipped++
			continue
		}
		epKey := duplicateKey(user, addr, port)
		if seen[epKey] || store.HasDuplicateEndpoint(user, addr, port) {
			res.Skipped++
			continue
		}
		pub, err := store.Upsert(ctx, HostInput{
			Name:       name,
			Address:    addr,
			Port:       port,
			User:       user,
			AuthType:   in.AuthType,
			Password:   in.Password,
			KeyPath:    in.KeyPath,
			Passphrase: in.Passphrase,
			ProxyJump:  in.ProxyJump,
			Group:      group,
			Tags:       in.Tags,
			Notes:      notes,
		})
		if err != nil {
			return res, err
		}
		seen[epKey] = true
		res.Imported++
		res.Hosts = append(res.Hosts, pub)
	}
	return res, nil
}

func hasStructuredFormulaRisk(name, addr, user, pwd, group, notes, keyPath, proxyJump string, tags []string) bool {
	for _, v := range []string{name, addr, user, pwd, group, notes, keyPath, proxyJump} {
		if isFormulaRiskCell(v) {
			return true
		}
	}
	for _, tag := range tags {
		if isFormulaRiskCell(tag) {
			return true
		}
	}
	return false
}

type importRowFormulaFlags struct {
	hasFormula     bool
	pwdFormulaRisk bool
}

func validateImportRow(rowNum int, cells []string, formula importRowFormulaFlags, store *Store, seen map[string]bool) ImportRow {
	row := ImportRow{
		RowNum:     rowNum,
		Name:       cells[0],
		Address:    cells[1],
		User:       cells[3],
		Password:   cells[4],
		Group:      cells[5],
		Tags:       normalizeTags([]string{cells[6]}),
		Notes:      cells[7],
		HasFormula: formula.hasFormula,
	}

	portStr := strings.TrimSpace(cells[2])
	portValid := true
	if portStr == "" {
		row.Port = DefaultSSHPort
	} else {
		p, err := strconv.Atoi(portStr)
		if err != nil || p < 1 || p > 65535 {
			portValid = false
		} else {
			row.Port = p
		}
	}

	var reasons []string
	if formula.hasFormula {
		if formula.pwdFormulaRisk {
			reasons = append(reasons, "含公式或密码列风险前缀，已禁用勾选")
		} else {
			reasons = append(reasons, "含公式单元格，已禁用勾选")
		}
	}
	if row.Name == "" || row.Address == "" || row.User == "" || strings.TrimSpace(row.Password) == "" {
		reasons = append(reasons, "缺少必填字段（名称/主机地址/用户名/密码）")
	}
	if !portValid {
		reasons = append(reasons, "端口非法（须为 1-65535）")
	}
	if row.Address != "" && row.User != "" && portValid {
		epKey := duplicateKey(row.User, row.Address, row.Port)
		if seen[epKey] || (store != nil && store.HasDuplicateEndpoint(row.User, row.Address, row.Port)) {
			row.Duplicate = true
			reasons = append(reasons, "重复主机（已存在相同 用户名@地址:端口）")
		} else if !formula.hasFormula && len(reasons) == 0 {
			seen[epKey] = true
		}
	}

	if len(reasons) == 0 {
		row.Selectable = true
		row.Selected = true
	} else {
		row.Selectable = false
		row.Selected = false
		row.Reason = strings.Join(reasons, "；")
	}
	return row
}

func looksLikeHeaderRow(cells []string) bool {
	c0 := strings.ToLower(strings.TrimSpace(cells[0]))
	c1 := strings.ToLower(strings.TrimSpace(cells[1]))
	return (c0 == "名称" || c0 == "name" || c0 == "主机名") &&
		(c1 == "主机地址" || c1 == "host" || c1 == "address" || c1 == "ip")
}

func decodeXLSXCell(c xlsxCell, sst []string) (string, bool) {
	isFormula := c.Formula != nil
	var val string
	switch c.Type {
	case "s":
		if idx, err := strconv.Atoi(strings.TrimSpace(c.Value)); err == nil && idx >= 0 && idx < len(sst) {
			val = sst[idx]
		}
	case "inlineStr":
		if c.Inline != nil {
			val = joinSI(*c.Inline)
		}
	default:
		val = c.Value
	}
	if isFormulaRiskCell(val) {
		isFormula = true
	}
	return val, isFormula
}

// isFormulaRiskCell 检测潜在表格公式注入前缀：覆盖原始前导 \t/\r/\n 以及前导空白/控制符后的 =/+/-/@。
func isFormulaRiskCell(raw string) bool {
	if raw == "" {
		return false
	}
	switch raw[0] {
	case '\t', '\r', '\n':
		return true
	}
	trimmed := strings.TrimLeftFunc(raw, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\r' || r == '\n' || r == '\v' || r == '\f' ||
			unicode.IsSpace(r) || unicode.IsControl(r) || r == '\uFFFD'
	})
	if trimmed == "" {
		return false
	}
	switch trimmed[0] {
	case '=', '+', '-', '@':
		return true
	}
	return false
}

func joinSI(si xlsxSI) string {
	if len(si.R) == 0 {
		return si.T
	}
	var b strings.Builder
	for _, r := range si.R {
		b.WriteString(r.T)
	}
	return b.String()
}

func buildSheetXML(rows [][]string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	b.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`)
	for rIdx, row := range rows {
		rowNum := rIdx + 1
		fmt.Fprintf(&b, `<row r="%d">`, rowNum)
		for cIdx, val := range row {
			ref := colIndexToLetters(cIdx) + strconv.Itoa(rowNum)
			var esc bytes.Buffer
			// 因为 bytes.Buffer 写入永不失败，此处忽略错误仅作转义输出。
			_ = xml.EscapeText(&esc, []byte(val))
			fmt.Fprintf(&b, `<c r="%s" t="inlineStr"><is><t>%s</t></is></c>`, ref, esc.String())
		}
		b.WriteString(`</row>`)
	}
	b.WriteString(`</sheetData></worksheet>`)
	return b.String()
}

func colIndexToLetters(idx int) string {
	var out []byte
	n := idx + 1
	for n > 0 {
		rem := (n - 1) % 26
		out = append([]byte{byte('A' + rem)}, out...)
		n = (n - 1) / 26
	}
	return string(out)
}

func colLettersToIndex(ref string) int {
	col := 0
	for i := 0; i < len(ref); i++ {
		ch := ref[i]
		if ch >= 'A' && ch <= 'Z' {
			col = col*26 + int(ch-'A'+1)
		} else if ch >= 'a' && ch <= 'z' {
			col = col*26 + int(ch-'a'+1)
		} else {
			break
		}
	}
	return col - 1
}

func readZipEntryLimited(f *zip.File, limit int64) ([]byte, error) {
	if f.UncompressedSize64 > uint64(limit) {
		return nil, fmt.Errorf("%w: entry %s declared size %d exceeds %d bytes", ErrXLSXLimitExceeded, f.Name, f.UncompressedSize64, limit)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: entry %s exceeds %d bytes", ErrXLSXLimitExceeded, f.Name, limit)
	}
	return data, nil
}

func readSharedStrings(zr *zip.Reader) ([]string, error) {
	for _, f := range zr.File {
		if !strings.EqualFold(f.Name, "xl/sharedStrings.xml") {
			continue
		}
		data, err := readZipEntryLimited(f, MaxXLSXEntryBytes)
		if err != nil {
			return nil, err
		}
		dec := xml.NewDecoder(bytes.NewReader(data))
		var out []string
		for {
			tok, err := dec.Token()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("ssh: decode sharedStrings: %w", err)
			}
			se, ok := tok.(xml.StartElement)
			if !ok || se.Name.Local != "si" {
				continue
			}
			if len(out) >= MaxXLSXSharedStrings {
				return nil, fmt.Errorf("%w: sharedStrings exceeds %d entries", ErrXLSXLimitExceeded, MaxXLSXSharedStrings)
			}
			var si xlsxSI
			if err := dec.DecodeElement(&si, &se); err != nil {
				return nil, fmt.Errorf("ssh: decode sharedStrings item: %w", err)
			}
			out = append(out, joinSI(si))
		}
		return out, nil
	}
	return nil, nil
}

func readFirstWorksheet(zr *zip.Reader) (xlsxWorksheet, error) {
	var target *zip.File
	for _, f := range zr.File {
		if strings.EqualFold(f.Name, "xl/worksheets/sheet1.xml") {
			target = f
			break
		}
		if target == nil && strings.HasPrefix(strings.ToLower(f.Name), "xl/worksheets/sheet") && strings.HasSuffix(strings.ToLower(f.Name), ".xml") {
			target = f
		}
	}
	if target == nil {
		return xlsxWorksheet{}, errors.New("ssh: xlsx missing worksheet")
	}
	data, err := readZipEntryLimited(target, MaxXLSXEntryBytes)
	if err != nil {
		return xlsxWorksheet{}, err
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	var ws xlsxWorksheet
	totalCells := 0
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return xlsxWorksheet{}, fmt.Errorf("ssh: decode worksheet: %w", err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "row" {
			continue
		}
		if len(ws.Rows) >= MaxXLSXRows {
			return xlsxWorksheet{}, fmt.Errorf("%w: worksheet exceeds %d rows", ErrXLSXLimitExceeded, MaxXLSXRows)
		}
		var row xlsxRow
		if err := dec.DecodeElement(&row, &se); err != nil {
			return xlsxWorksheet{}, fmt.Errorf("ssh: decode worksheet row: %w", err)
		}
		totalCells += len(row.Cells)
		if totalCells > MaxXLSXCells {
			return xlsxWorksheet{}, fmt.Errorf("%w: worksheet exceeds %d cells", ErrXLSXLimitExceeded, MaxXLSXCells)
		}
		ws.Rows = append(ws.Rows, row)
	}
	return ws, nil
}

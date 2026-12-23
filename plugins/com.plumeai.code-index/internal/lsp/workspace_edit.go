// workspace_edit.go 负责解析 LSP WorkspaceEdit、生成脱敏只读重命名预览，
// 并经宿主受控 CAS 能力（workspace.file_read_lock + workspace.file_commit）原子落盘与记账。
package lsp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	maxPreviewReadBytes       int64 = 1024 * 1024
	maxWorkspaceEditFileBytes int64 = 4 * 1024 * 1024
)

// WorkspaceCommitter 抽象宿主工作区两阶段乐观 CAS 读写能力（由 pluginsdk.WorkspaceClient 实现）。
type WorkspaceCommitter interface {
	FileReadLock(ctx context.Context, path string) (pluginsdk.FileReadResult, error)
	FileCommit(ctx context.Context, req pluginsdk.FileCommitRequest) (pluginsdk.FileCommitResult, error)
}

type workspaceFileEditGroup struct {
	canonPath string
	rawPaths  []string
	edits     []TextEdit
	lstat     os.FileInfo
	isSymlink bool
}

func collectWorkspaceFileEdits(edit *WorkspaceEdit) ([]workspaceFileEditGroup, error) {
	if edit == nil {
		return nil, nil
	}
	var groups []workspaceFileEditGroup
	add := func(rawURI string, edits []TextEdit) error {
		rawPath, err := URIToPath(rawURI)
		if err != nil {
			return err
		}
		linfo, lerr := os.Lstat(rawPath)
		isSym := lerr == nil && linfo.Mode()&os.ModeSymlink != 0
		canon := rawPath
		if !isSym {
			canon = canonicalPath(rawPath)
		}
		if !isSym {
			for i := range groups {
				if groups[i].isSymlink {
					continue
				}
				same := false
				if lerr == nil && groups[i].lstat != nil {
					same = os.SameFile(linfo, groups[i].lstat)
				} else {
					same = sameFilePath(canon, groups[i].canonPath)
				}
				if same {
					groups[i].rawPaths = appendUniquePath(groups[i].rawPaths, rawPath)
					groups[i].edits = append(groups[i].edits, edits...)
					return nil
				}
			}
		}
		groups = append(groups, workspaceFileEditGroup{
			canonPath: canon,
			rawPaths:  []string{rawPath},
			edits:     append([]TextEdit(nil), edits...),
			lstat:     linfo,
			isSymlink: isSym,
		})
		return nil
	}
	for _, uri := range sortedKeys(edit.Changes) {
		if err := add(uri, edit.Changes[uri]); err != nil {
			return nil, err
		}
	}
	for _, raw := range edit.DocumentChanges {
		var kindProbe struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(raw, &kindProbe); err != nil {
			return nil, fmt.Errorf("invalid documentChange entry: %w", err)
		}
		if kind := strings.TrimSpace(kindProbe.Kind); kind != "" {
			return nil, fmt.Errorf("unsupported workspace edit file operation %q", kind)
		}
		var tde TextDocumentEdit
		if err := json.Unmarshal(raw, &tde); err != nil {
			return nil, fmt.Errorf("invalid textDocumentEdit entry: %w", err)
		}
		if strings.TrimSpace(tde.TextDocument.URI) == "" {
			return nil, errors.New("textDocumentEdit missing textDocument.uri")
		}
		if len(tde.Edits) == 0 {
			continue
		}
		if err := add(tde.TextDocument.URI, tde.Edits); err != nil {
			return nil, err
		}
	}
	sort.SliceStable(groups, func(i, j int) bool {
		return groups[i].canonPath < groups[j].canonPath
	})
	return groups, nil
}

func appendUniquePath(dst []string, p string) []string {
	for _, existing := range dst {
		if existing == p {
			return dst
		}
	}
	return append(dst, p)
}

// FormatWorkspaceEditPreview 将重命名返回的 WorkspaceEdit 格式化为带读边界、大小上限与脱敏护栏的只读变更计划。
func FormatWorkspaceEditPreview(workspaceRoot string, edit *WorkspaceEdit, locale string) (string, int, int, error) {
	c := copyForLocale(locale)
	groups, err := collectWorkspaceFileEdits(edit)
	if err != nil {
		return "", 0, 0, err
	}
	if len(groups) == 0 {
		return c.renameNoChanges, 0, 0, nil
	}
	canRead := defaultQuietReadFilter(workspaceRoot)
	totalEdits := 0
	var b strings.Builder
	for _, grp := range groups {
		p := grp.canonPath
		edits := append([]TextEdit(nil), grp.edits...)
		sort.SliceStable(edits, func(i, j int) bool {
			if edits[i].Range.Start.Line != edits[j].Range.Start.Line {
				return edits[i].Range.Start.Line < edits[j].Range.Start.Line
			}
			return edits[i].Range.Start.Character < edits[j].Range.Start.Character
		})
		totalEdits += len(edits)
		shown := displayPath(workspaceRoot, p)
		text := ""
		if raw, ok := readFileBoundedSafe(p, canRead, maxPreviewReadBytes); ok {
			text = string(raw)
		}
		fmt.Fprintf(&b, c.renameFileGroupFmt, shown, len(edits))
		for _, ed := range edits {
			oldSeg := ""
			if text != "" {
				if s, e := PositionToOffset(text, ed.Range.Start), PositionToOffset(text, ed.Range.End); s <= e && e <= len(text) {
					oldSeg = redactText(text[s:e])
				}
			}
			fmt.Fprintf(&b, "\n  - %s:%d:%d  %q → %q", shown, ed.Range.Start.Line+1, ed.Range.Start.Character+1, oldSeg, redactText(ed.NewText))
		}
	}
	header := fmt.Sprintf(c.renamePreviewHeaderFmt, len(groups), totalEdits)
	return redactText(header + b.String()), len(groups), totalEdits, nil
}

func validateWorkspaceEditTarget(canonRoot, rawTarget string) (string, error) {
	if canonRoot == "" {
		return "", fmt.Errorf("%w: workspace root is empty", ErrUnauthorized)
	}
	if strings.TrimSpace(rawTarget) == "" {
		return "", fmt.Errorf("%w: empty target path", ErrUnauthorized)
	}
	if realEsc, escaped := checkSymlinkEscape(canonRoot, rawTarget); escaped {
		return "", fmt.Errorf("%w: symlink write escape rejected (%s -> %s)", ErrUnauthorized, rawTarget, realEsc)
	}
	canon := canonicalPath(rawTarget)
	if !withinOrIs(canonRoot, canon) {
		return "", fmt.Errorf("%w: refusing to edit outside workspace root: %s", ErrUnauthorized, rawTarget)
	}
	if isSecretPath(canon) {
		return "", fmt.Errorf("%w: refusing to edit secret file: %s", ErrUnauthorized, rawTarget)
	}
	linfo, err := os.Lstat(rawTarget)
	if err != nil {
		return "", fmt.Errorf("stat target %s: %w", rawTarget, err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%w: refusing to write symlink target: %s", ErrUnauthorized, rawTarget)
	}
	if !linfo.Mode().IsRegular() {
		return "", fmt.Errorf("%w: refusing to write non-regular file: %s", ErrUnauthorized, rawTarget)
	}
	return canon, nil
}

// ApplyWorkspaceEditViaHost 在全量边界预检与内存编辑预演通过后，经宿主受控 CAS 能力（FileReadLock + FileCommit）提交改动。
// 宿主侧统一执行写边界复核、计划模式硬拦截、权限弹窗审批、防 TOCTOU 与 FileChanges 追踪。
func ApplyWorkspaceEditViaHost(
	ctx context.Context,
	workspaceRoot string,
	edit *WorkspaceEdit,
	committer WorkspaceCommitter,
	locale string,
) (string, []string, error) {
	c := copyForLocale(locale)
	if committer == nil {
		return "", nil, fmt.Errorf("%w: host workspace commit capability unavailable", ErrUnauthorized)
	}
	groups, err := collectWorkspaceFileEdits(edit)
	if err != nil {
		return "", nil, err
	}
	if len(groups) == 0 {
		return c.renameNoChanges, nil, nil
	}
	canonRoot := canonicalPath(strings.TrimSpace(workspaceRoot))
	if canonRoot == "" {
		return "", nil, fmt.Errorf("%w: workspace root is required", ErrUnauthorized)
	}

	targets := make([]string, len(groups))
	for i, grp := range groups {
		var canon string
		for _, rawPath := range grp.rawPaths {
			c, verr := validateWorkspaceEditTarget(canonRoot, rawPath)
			if verr != nil {
				return "", nil, verr
			}
			canon = c
		}
		targets[i] = canon
	}

	// 1. 经宿主 FileReadLock 获取全部待改文件的最新内容与 CAS FileStamp，并在内存全量预演编辑（任一失败则零落盘）。
	type plannedCommit struct {
		path    string
		content string
		stamp   pluginsdk.FileStamp
		count   int
	}
	plans := make([]plannedCommit, 0, len(groups))
	totalEdits := 0
	for i, grp := range groups {
		target := targets[i]
		readRes, rerr := committer.FileReadLock(ctx, target)
		if rerr != nil {
			return "", nil, fmt.Errorf("read lock %s: %w", displayPath(workspaceRoot, target), rerr)
		}
		if int64(len(readRes.Content)) > maxWorkspaceEditFileBytes {
			return "", nil, fmt.Errorf("file %s exceeds 4 MiB workspace commit limit", displayPath(workspaceRoot, target))
		}
		updated, count, aerr := applyTextEditsPreserveLayout([]byte(readRes.Content), grp.edits)
		if aerr != nil {
			return "", nil, fmt.Errorf("apply edits to %s: %w", displayPath(workspaceRoot, target), aerr)
		}
		plans = append(plans, plannedCommit{
			path:    target,
			content: string(updated),
			stamp:   readRes.Stamp,
			count:   count,
		})
		totalEdits += count
	}

	// 2. 全部预检通过后逐文件经宿主 FileCommit 乐观 CAS 落盘。
	modified := make([]string, 0, len(plans))
	for _, pl := range plans {
		stamp := pl.stamp
		if _, cerr := committer.FileCommit(ctx, pluginsdk.FileCommitRequest{
			Path:          pl.path,
			Content:       pl.content,
			ExpectedStamp: &stamp,
		}); cerr != nil {
			return "", modified, fmt.Errorf("commit %s: %w", displayPath(workspaceRoot, pl.path), cerr)
		}
		modified = append(modified, pl.path)
	}

	var b strings.Builder
	fmt.Fprintf(&b, c.renameAppliedHeaderFmt, len(modified), totalEdits)
	for _, p := range modified {
		fmt.Fprintf(&b, "\n  - %s", displayPath(workspaceRoot, p))
	}
	return b.String(), modified, nil
}

func applyTextEditsPreserveLayout(raw []byte, edits []TextEdit) ([]byte, int, error) {
	hasBOM := bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	body := raw
	if hasBOM {
		body = raw[3:]
	}
	eol := "\n"
	if bytes.Contains(body, []byte("\r\n")) && bytes.Count(body, []byte("\r\n"))*2 >= bytes.Count(body, []byte("\n")) {
		eol = "\r\n"
	}
	norm := strings.ReplaceAll(string(body), "\r\n", "\n")

	type spanEdit struct {
		start, end int
		newText    string
	}
	spans := make([]spanEdit, 0, len(edits))
	for _, ed := range edits {
		s, e := PositionToOffset(norm, ed.Range.Start), PositionToOffset(norm, ed.Range.End)
		if s > e || s < 0 || e > len(norm) {
			return nil, 0, errors.New("invalid edit range")
		}
		spans = append(spans, spanEdit{start: s, end: e, newText: strings.ReplaceAll(ed.NewText, "\r\n", "\n")})
	}
	sort.SliceStable(spans, func(i, j int) bool {
		if spans[i].start != spans[j].start {
			return spans[i].start > spans[j].start
		}
		return spans[i].end > spans[j].end
	})
	prevStart, out := len(norm)+1, norm
	for _, sp := range spans {
		if sp.end > prevStart {
			return nil, 0, errors.New("overlapping text edits returned by language server")
		}
		out = out[:sp.start] + sp.newText + out[sp.end:]
		prevStart = sp.start
	}
	if eol == "\r\n" {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	res := []byte(out)
	if hasBOM {
		res = append([]byte{0xEF, 0xBB, 0xBF}, res...)
	}
	return res, len(spans), nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

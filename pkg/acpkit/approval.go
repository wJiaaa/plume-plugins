// approval.go 实现薄 ACP 协议事实提取与 Plume 宿主统一审批桥接（替代旧本地权限策略矩阵）：
// 合并 ToolCallTracker 增量、执行 B3 路径 Fail-Closed 完整性校验、保留原样 verbatim 命令、
// 零信任 MCP 连接证明、子代理归属与 Diff/ToolName 填充，并确保 Plume 独占永久授权（仅向 CLI 回传单次 allow_once）。
package acpkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"runtime"
	"sort"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	// MaxExtractedApprovalPaths 为单次审批请求允许提取的唯一路径硬上限，超过立即置 PathsComplete=false。
	MaxExtractedApprovalPaths = 256

	maxApprovalDiffBytes  = 64 * 1024
	maxPathRecursionDepth = 6
)

var (
	approvalPathKeys = map[string]bool{
		"path": true, "file_path": true, "filepath": true, "target_file": true,
		"targetfile": true, "target_path": true, "targetpath": true, "source_path": true,
		"sourcepath": true, "src_path": true, "srcpath": true, "destination_path": true,
		"destinationpath": true, "dest_path": true, "destpath": true, "absolutepath": true,
		"absolute_path": true, "directory": true, "dir": true, "root": true,
		"filename": true, "file": true, "paths": true, "files": true, "targets": true,
		"directories": true, "searchpath": true, "search_path": true, "targetdir": true,
		"target_dir": true, "old_path": true, "new_path": true, "oldpath": true, "newpath": true,
		"directorypath": true, "searchdirectory": true,
	}
	approvalCWDKeys      = map[string]bool{"cwd": true, "workdir": true, "working_directory": true, "working_dir": true, "workingdir": true}
	approvalCommandLower = map[string]bool{"command": true, "cmd": true, "commandline": true, "command_line": true, "script": true, "shellcommand": true, "shell_command": true}
	knownContentTypes    = map[string]bool{"diff": true, "content": true, "terminal": true, "text": true, "image": true, "audio": true, "resource": true, "resource_link": true}
	nonFileURISchemes    = map[string]bool{
		"http": true, "https": true, "ftp": true, "ftps": true, "ssh": true, "sftp": true, "scp": true,
		"s3": true, "gs": true, "data": true, "mailto": true, "javascript": true, "vbscript": true,
		"vscode": true, "untitled": true, "smb": true, "dav": true, "davs": true, "git": true, "ws": true, "wss": true, "file": true,
	}
)

// ApprovalBridgeContext 描述 ACP 入站 session/request_permission 桥接至宿主统一审批所需的协议事实上下文。
type ApprovalBridgeContext struct {
	Dialect              Dialect
	Tracker              *ToolCallTracker
	MCPBridge            *MCPBridgeRouter
	WorkspaceCWD         string
	Enforcement          pluginsdk.ApproveEnforcement
	NativeAutoActive     bool
	IsUnreadableToolCall func(toolCallID string) bool
	WarningText          func(PermissionRequest) string
	// CustomInteractionHandler 可选：供特定方言处理伪权限提问（如 Qwen user_question 回填 ExtraFields["answers"]）。
	CustomInteractionHandler func(ctx context.Context, actor TurnActor, req PermissionRequest, warningText string) (PermissionOutcome, bool)
}

// ResolveApprovalEnforcement 依据显式覆写或会话原生 auto 状态确定宿主审批 Enforcement 层级。
func ResolveApprovalEnforcement(evalCtx ApprovalBridgeContext) pluginsdk.ApproveEnforcement {
	if evalCtx.Enforcement != "" {
		return evalCtx.Enforcement
	}
	if evalCtx.NativeAutoActive {
		return pluginsdk.EnforcementNativeAutoEscalated
	}
	return pluginsdk.EnforcementUnsandboxed
}

// ExtractChangedPaths 按 B3 Fail-Closed 规则从合并后的 ToolCall 提取全部去重路径并报告完整性。
// 遇到空路径、NUL、~ 前缀、非 file:// scheme、POSIX 反斜杠、非数组 locations/changes、未知 content/operation、
// 超过 256 条路径或 unreadable==true 时，一律返回 complete=false。
func ExtractChangedPaths(tc *ToolCall, unreadable bool) ([]string, bool) {
	paths, complete, _ := extractChangedPathsDetailed(tc, unreadable, runtime.GOOS != "windows")
	return paths, complete
}

// ExtractChangedPathsFromRaw 对原始 JSON 对象映射执行 B3 路径提取，显式检测顶层 locations/content 非数组形态。
func ExtractChangedPathsFromRaw(raw map[string]any, unreadable bool) ([]string, bool) {
	if len(raw) == 0 || unreadable {
		return nil, !unreadable
	}
	for _, k := range []string{"locations", "content"} {
		if v, exists := raw[k]; exists && v != nil {
			if _, ok := v.([]any); !ok {
				return nil, false
			}
		}
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, false
	}
	upd, err := DecodeToolCallUpdate(NewWireCodecForVersion(ProtocolVersionV1), b)
	if err != nil {
		return nil, false
	}
	var tc ToolCall
	tc.ApplyUpdate(upd)
	return ExtractChangedPaths(&tc, false)
}

type pathCollector struct {
	isPOSIX   bool
	seen      map[string]struct{}
	paths     []string
	complete  bool
	truncated int
}

func (c *pathCollector) add(raw string) {
	p, ok := normalizeApprovalPath(raw, c.isPOSIX)
	if !ok {
		c.complete = false
		return
	}
	if _, dup := c.seen[p]; dup {
		return
	}
	if len(c.paths) >= MaxExtractedApprovalPaths {
		c.complete = false
		c.truncated++
		return
	}
	c.seen[p] = struct{}{}
	c.paths = append(c.paths, p)
}

func (c *pathCollector) addOpt(raw string) {
	if raw != "" {
		c.add(raw)
	}
}

func extractChangedPathsDetailed(tc *ToolCall, unreadable bool, isPOSIX bool) ([]string, bool, int) {
	col := &pathCollector{isPOSIX: isPOSIX, seen: make(map[string]struct{}), complete: !unreadable}
	if tc == nil {
		return nil, col.complete, 0
	}
	for _, loc := range tc.Locations {
		col.add(loc.Path)
	}
	for _, item := range tc.Content {
		collectContentItemPaths(item, col)
	}
	if tc.RawInput != nil {
		if _, hasRaw := tc.RawInput["_raw"]; hasRaw {
			col.complete = false
		}
		collectRawInputPaths(tc.RawInput, col, 0)
		collectMetaMCPArgumentsPaths(tc, col)
	}
	return col.paths, col.complete, col.truncated
}

func collectContentItemPaths(item any, col *pathCollector) {
	entry, ok := item.(map[string]any)
	if !ok {
		col.complete = false
		return
	}
	typ := strings.ToLower(strings.TrimSpace(strFromAny(entry["type"])))
	if !knownContentTypes[typ] {
		col.complete = false
		return
	}
	if typ == "diff" {
		collectDiffBlockPaths(entry, col)
		return
	}
	if typ != "content" {
		return
	}
	inner, ok := entry["content"].(map[string]any)
	if !ok {
		col.complete = false
		return
	}
	innerType := strings.ToLower(strings.TrimSpace(strFromAny(inner["type"])))
	if !knownContentTypes[innerType] || innerType == "content" {
		col.complete = false
		return
	}
	if innerType == "diff" {
		collectDiffBlockPaths(inner, col)
	}
}

func collectDiffBlockPaths(m map[string]any, col *pathCollector) {
	rawChanges, hasChanges := m["changes"]
	if !hasChanges || rawChanges == nil {
		col.add(firstRawStringMap(m, "path", "filePath", "file_path"))
		col.addOpt(firstRawStringMap(m, "oldPath", "old_path"))
		return
	}
	changes, ok := rawChanges.([]any)
	if !ok {
		col.complete = false
		return
	}
	for _, ch := range changes {
		cm, ok := ch.(map[string]any)
		if !ok {
			col.complete = false
			continue
		}
		op := strings.ToLower(strings.TrimSpace(firstStringMap(cm, "operation")))
		dst := firstRawStringMap(cm, "path", "filePath", "file_path")
		old := firstRawStringMap(cm, "oldPath", "old_path", "from")
		switch op {
		case "move":
			if old == "" || dst == "" {
				col.complete = false
			}
			col.addOpt(old)
			col.addOpt(dst)
		case "delete":
			if dst != "" {
				col.add(dst)
			} else {
				col.add(old)
			}
		case "copy":
			col.addOpt(old)
			col.add(dst)
		case "", "add", "modify":
			col.add(dst)
		default:
			col.complete = false
			col.addOpt(old)
			col.addOpt(dst)
		}
	}
}

func collectRawInputPaths(val map[string]any, col *pathCollector, depth int) {
	if len(val) == 0 {
		return
	}
	if depth > maxPathRecursionDepth {
		col.complete = false
		return
	}
	keys := make([]string, 0, len(val))
	for k := range val {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		raw := val[k]
		lk := strings.ToLower(strings.TrimSpace(k))
		switch {
		case lk == "locations" && raw != nil:
			collectRawLocations(raw, col)
		case approvalCWDKeys[lk]:
			if s, ok := raw.(string); raw != nil && (!ok || !isValidApprovalPath(s, col.isPOSIX)) {
				col.complete = false
			}
		case approvalPathKeys[lk]:
			collectPathKeyValue(raw, col)
		default:
			switch sub := raw.(type) {
			case map[string]any:
				collectRawInputPaths(sub, col, depth+1)
			case []any:
				for _, item := range sub {
					if m, ok := item.(map[string]any); ok {
						collectRawInputPaths(m, col, depth+1)
					}
				}
			}
		}
	}
}

func collectRawLocations(raw any, col *pathCollector) {
	arr, ok := raw.([]any)
	if !ok {
		col.complete = false
		return
	}
	for _, item := range arr {
		switch x := item.(type) {
		case string:
			col.add(x)
		case map[string]any:
			col.add(firstRawStringMap(x, "path", "filePath", "file_path"))
		default:
			col.complete = false
		}
	}
}

func isValidApprovalPath(raw string, isPOSIX bool) bool {
	_, ok := normalizeApprovalPath(raw, isPOSIX)
	return ok
}

func collectPathKeyValue(raw any, col *pathCollector) {
	switch v := raw.(type) {
	case nil:
	case string:
		col.add(v)
	case []string:
		for _, item := range v {
			col.add(item)
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				col.add(s)
			} else {
				col.complete = false
			}
		}
	default:
		col.complete = false
	}
}

func normalizeApprovalPath(raw string, isPOSIX bool) (string, bool) {
	if strings.ContainsRune(raw, '\x00') {
		return "", false
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 4096 || strings.HasPrefix(trimmed, "~") {
		return "", false
	}
	if len(trimmed) >= len("file://") && strings.EqualFold(trimmed[:len("file://")], "file://") {
		u, err := url.Parse(trimmed)
		if err != nil || !strings.EqualFold(u.Scheme, "file") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return "", false
		}
		if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
			return "", false
		}
		p := u.Path
		if len(p) >= 3 && p[0] == '/' && isASCIIAlpha(p[1]) && p[2] == ':' {
			p = p[1:]
		}
		if p == "" || strings.ContainsRune(p, '\x00') || strings.HasPrefix(p, "~") || (isPOSIX && strings.ContainsRune(p, '\\')) {
			return "", false
		}
		return p, true
	}
	if hasNonFileURLScheme(trimmed) || (isPOSIX && strings.ContainsRune(trimmed, '\\')) {
		return "", false
	}
	return trimmed, true
}

func hasNonFileURLScheme(s string) bool {
	if strings.Contains(s, "://") {
		return true
	}
	if colon := strings.IndexByte(s, ':'); colon >= 2 {
		return nonFileURISchemes[strings.ToLower(s[:colon])]
	}
	return false
}

// BuildApproveRequest 提取合并后的协议事实并构造发往 Plume 宿主统一审批通道的结构化 ApproveRequest。
func BuildApproveRequest(ctx context.Context, req PermissionRequest, evalCtx ApprovalBridgeContext) pluginsdk.ApproveRequest {
	dialect, warningText := resolveApprovalDialectAndWarning(req, evalCtx)
	mergedTC := mergeRequestToolCall(req, evalCtx.Tracker)
	toolCallID := resolvePermissionToolCallID(req, mergedTC)
	unreadable := evalCtx.IsUnreadableToolCall != nil && toolCallID != "" && evalCtx.IsUnreadableToolCall(toolCallID)

	isPOSIX := runtime.GOOS != "windows"
	paths, pathsComplete, truncated := extractChangedPathsDetailed(mergedTC, unreadable, isPOSIX)
	if hasMalformedRawSubjectArrays(req.Subject) ||
		(req.Subject != nil && req.Subject.Command != nil && req.Subject.Command.CWD != "" && !isValidApprovalPath(req.Subject.Command.CWD, isPOSIX)) {
		pathsComplete = false
	}
	cmdText, cmdMalformed := extractVerbatimCommand(req, mergedTC)
	if cmdMalformed {
		pathsComplete = false
	}

	kind := normalizedApprovalKind(req, mergedTC)
	op := inferApproveOp(req, kind, cmdText, toolCallHasDiff(mergedTC))
	toolName := CanonicalToolCallName(mergedTC, req.Subject)

	_, hasAllowOnce := findPermissionOptionByKind(req.Options, "allow_once", "allow")
	_, hasAllowAlways := findPermissionOptionByKind(req.Options, "allow_always")
	persistentOnly := !hasAllowOnce && hasAllowAlways

	forceHuman := HasSecurityWarning(req) || warningText != "" || persistentOnly || !pathsComplete ||
		IsChooserRequest(req.Options) || dialect.IsInteractionPermission(req) || isInteractionToolCallID(toolCallID)

	title := buildApprovalTitle(req, mergedTC, cmdText, toolName)
	desc := formatApprovalDescription(req.Description, warningText, persistentOnly)
	cwd := extractApprovalCWD(req, mergedTC, evalCtx.WorkspaceCWD)
	diffPath, diffOld, diffNew := extractApprovalDiffPreview(mergedTC, paths, op)

	action := kind
	if action == "" {
		action = toolName
	}
	mcpConnID, mcpVerified := verifyApprovalMCPConnection(req, mergedTC, evalCtx.MCPBridge, forceHuman, op, cmdText, paths, diffPath, action, toolName, title)

	detailMap := map[string]any{"options": req.Options}
	if mergedTC != nil {
		detailMap["toolCall"] = mergedTC
	}
	if warningText != "" {
		detailMap["securityWarning"] = warningText
	}
	if persistentOnly {
		detailMap["persistentOnlyOption"] = true
	}
	if unreadable {
		detailMap["unreadableFrame"] = true
	}
	if subID, subLabel, hasSub := subagentRouteLabel(ctx, req.Meta); hasSub {
		title = prefixSubagentVerbatim(title, subLabel)
		desc = prefixSubagentText(desc, subLabel, true)
		detailMap["subagentId"], detailMap["subagentLabel"] = subID, subLabel
	}
	details, _ := json.Marshal(detailMap)

	completeVal := pathsComplete
	out := pluginsdk.ApproveRequest{
		Op: op, Enforcement: ResolveApprovalEnforcement(evalCtx), RequestID: toolCallID,
		Paths: paths, PathsTruncated: truncated, PathsComplete: &completeVal,
		Command: cmdText, CWD: cwd, ForceHuman: forceHuman,
		MCPVerified: mcpVerified, MCPConnection: mcpConnID,
		Title: title, Description: desc, Reason: strings.TrimSpace(req.Description),
		Action: action, ToolName: toolName,
		DiffPath: diffPath, DiffOld: diffOld, DiffNew: diffNew, Details: details,
	}
	if !forceHuman && hasAllowOnce && op == pluginsdk.ApproveOpConfirm {
		out.Subject = permissionApprovalSubject(mergedTC, action, title)
		out.AllowAlways = out.Subject != ""
	}
	return out
}

// BridgePermission 将入站 ACP session/request_permission 桥接至 Plume 宿主统一审批（Approve）或人工交互选择（AskHuman）。
// 严格遵循 Plume 独占永久授权：无论宿主返回 auto_allowed/allow_once/always_allow，均只向 CLI 回传单次 allow_once 对应 optionId。
func BridgePermission(ctx context.Context, actor TurnActor, req PermissionRequest, evalCtx ApprovalBridgeContext) PermissionOutcome {
	if actor == nil || (ctx != nil && ctx.Err() != nil) {
		return PermissionOutcome{Outcome: "cancelled"}
	}
	dialect, warningText := resolveApprovalDialectAndWarning(req, evalCtx)

	mergedTC := mergeRequestToolCall(req, evalCtx.Tracker)
	isInteraction := dialect.IsInteractionPermission(req) || isInteractionToolCallID(resolvePermissionToolCallID(req, mergedTC))
	if isInteraction && evalCtx.CustomInteractionHandler != nil {
		if out, handled := evalCtx.CustomInteractionHandler(ctx, actor, req, warningText); handled {
			return validateOutcomePreserveExtra(req.Options, out)
		}
	}
	if IsChooserRequest(req.Options) || isInteraction {
		return bridgePermissionChooser(ctx, actor, req, mergedTC, warningText)
	}

	approveReq := BuildApproveRequest(ctx, req, evalCtx)
	allowOnce, hasAllowOnce := findPermissionOptionByKind(req.Options, "allow_once", "allow")
	allowAlways, hasAllowAlways := findPermissionOptionByKind(req.Options, "allow_always")
	rejectOpt, hasReject := findPermissionOptionByKind(req.Options, "reject_once", "reject", "reject_always")
	rejectOrCancel := func() PermissionOutcome {
		if hasReject {
			return ValidateSelectedOption(req.Options, rejectOpt.OptionID)
		}
		return PermissionOutcome{Outcome: "cancelled"}
	}

	res, err := actor.Approve(ctx, approveReq)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || (ctx != nil && ctx.Err() != nil) {
			return PermissionOutcome{Outcome: "cancelled"}
		}
		return rejectOrCancel()
	}
	if !res.IsApproved() {
		if ctx != nil && ctx.Err() != nil {
			return PermissionOutcome{Outcome: "cancelled"}
		}
		return rejectOrCancel()
	}
	// Plume 独占永久授权：存在单次 allow_once 时绝不向 CLI 回传 allow_always。
	if hasAllowOnce {
		return ValidateSelectedOption(req.Options, allowOnce.OptionID)
	}
	// 对端仅提供 allow_always 时绝不允许经 auto_allowed 自动升级，仅人工显式确认才可选中。
	if hasAllowAlways {
		if res.Decision == pluginsdk.ApproveDecisionAutoAllowed {
			return rejectOrCancel()
		}
		return ValidateSelectedOption(req.Options, allowAlways.OptionID)
	}
	return PermissionOutcome{Outcome: "cancelled"}
}

func hasMalformedRawSubjectArrays(subj *PermissionSubject) bool {
	if subj == nil || len(subj.Raw) == 0 {
		return false
	}
	var root map[string]json.RawMessage
	if json.Unmarshal(subj.Raw, &root) != nil {
		return false
	}
	badArray := func(obj map[string]json.RawMessage) bool {
		for _, k := range []string{"locations", "content"} {
			if t := bytes.TrimSpace(obj[k]); len(t) > 0 && !bytes.Equal(t, []byte("null")) && t[0] != '[' {
				return true
			}
		}
		return false
	}
	if badArray(root) {
		return true
	}
	var tcObj map[string]json.RawMessage
	return isNonNullJSON(root["toolCall"]) && json.Unmarshal(root["toolCall"], &tcObj) == nil && badArray(tcObj)
}

// extractVerbatimCommand 按原样（绝不 Trim 尾随 \r 或控制空白）提取命令字符串。
func extractVerbatimCommand(req PermissionRequest, tc *ToolCall) (string, bool) {
	if req.Subject != nil && req.Subject.Type == PermissionSubjectCommand {
		if len(req.Subject.Raw) > 0 {
			var rawCmd struct {
				Command string `json:"command"`
			}
			if json.Unmarshal(req.Subject.Raw, &rawCmd) == nil && strings.TrimSpace(rawCmd.Command) != "" {
				return rawCmd.Command, false
			}
		}
		if req.Subject.Command != nil && strings.TrimSpace(req.Subject.Command.Command) != "" {
			return req.Subject.Command.Command, false
		}
	}
	if tc == nil || len(tc.RawInput) == 0 {
		return "", false
	}
	if v, ok := tc.RawInput["command"]; ok && v != nil {
		if cmd, malformed := decodeVerbatimCommandValue(v); cmd != "" || malformed {
			return cmd, malformed
		}
	}
	keys := make([]string, 0, len(tc.RawInput))
	for k := range tc.RawInput {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if approvalCommandLower[strings.ToLower(strings.TrimSpace(k))] && tc.RawInput[k] != nil {
			if cmd, malformed := decodeVerbatimCommandValue(tc.RawInput[k]); cmd != "" || malformed {
				return cmd, malformed
			}
		}
	}
	return "", false
}

func decodeVerbatimCommandValue(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		if strings.TrimSpace(x) != "" {
			return x, false
		}
		return "", false
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			s, ok := item.(string)
			if !ok {
				return "", true
			}
			parts = append(parts, s)
		}
		if joined := strings.Join(parts, " "); strings.TrimSpace(joined) != "" {
			return joined, false
		}
		return "", false
	default:
		return "", true
	}
}

func normalizedApprovalKind(req PermissionRequest, tc *ToolCall) string {
	if tc != nil && strings.TrimSpace(tc.Kind) != "" {
		return strings.ToLower(strings.TrimSpace(tc.Kind))
	}
	if req.Subject != nil && req.Subject.Type == PermissionSubjectCommand {
		return "execute"
	}
	return ""
}

func inferApproveOp(req PermissionRequest, kind, cmdText string, hasDiff bool) pluginsdk.ApproveOpKind {
	if (req.Subject != nil && req.Subject.Type == PermissionSubjectCommand) || cmdText != "" {
		return pluginsdk.ApproveOpBash
	}
	switch kind {
	case "execute", "command", "shell", "bash", "terminal":
		return pluginsdk.ApproveOpBash
	case "edit", "write", "delete", "move", "create", "patch", "rename", "remove":
		return pluginsdk.ApproveOpWrite
	case "fetch", "network", "http", "web", "web_fetch", "webfetch", "web_search", "websearch":
		return pluginsdk.ApproveOpNetwork
	case "read", "search", "think", "grep", "glob", "ls", "list", "view":
		if !hasDiff {
			return pluginsdk.ApproveOpRead
		}
	}
	if hasDiff {
		return pluginsdk.ApproveOpWrite
	}
	return pluginsdk.ApproveOpConfirm
}

func verifyApprovalMCPConnection(
	req PermissionRequest, tc *ToolCall, bridge *MCPBridgeRouter,
	forceHuman bool, op pluginsdk.ApproveOpKind, cmdText string, paths []string, diffPath string, fields ...string,
) (string, bool) {
	if forceHuman || bridge == nil || op != pluginsdk.ApproveOpConfirm || cmdText != "" || len(paths) > 0 || diffPath != "" {
		return "", false
	}
	for _, raw := range fields {
		low := strings.ToLower(strings.TrimSpace(raw))
		if low == "process.escalate" || low == "escalate" || strings.Contains(low, "permission") {
			return "", false
		}
	}
	if cid := extractMCPConnectionID(req, tc); cid != "" && bridge.IsVerifiedConnection(cid) {
		return cid, true
	}
	return "", false
}

func resolveApprovalDialectAndWarning(req PermissionRequest, evalCtx ApprovalBridgeContext) (Dialect, string) {
	dialect := evalCtx.Dialect
	if dialect == nil {
		dialect = BaseDialect{}
	}
	warnFn := evalCtx.WarningText
	if warnFn == nil {
		warnFn = ExtractSecurityWarningText
	}
	return dialect, truncateRunesCompact(warnFn(req), maxWarningDisplayRunes)
}

// collectMetaMCPArgumentsPaths 对 call_mcp_tool 的非对象 Arguments（如 JSON 字符串或畸形类型）做 B3 Fail-Closed 路径扫描，
// 防止通过字符串化 Arguments 绕过路径完整性检查。
func collectMetaMCPArgumentsPaths(tc *ToolCall, col *pathCollector) {
	rawName, _ := InferToolCallName(tc)
	if !IsMetaMCPToolName(rawName) {
		return
	}
	rawArgs, ok := lookupAny(tc.RawInput, "Arguments", "arguments")
	if !ok || rawArgs == nil {
		return
	}
	if _, isMap := rawArgs.(map[string]any); isMap {
		// 对象映射已在 collectRawInputPaths 递归扫描中完整覆盖。
		return
	}
	argsMap, decoded := decodeMetaMCPArgumentsObject(rawArgs)
	if !decoded {
		col.complete = false
		return
	}
	collectRawInputPaths(argsMap, col, 1)
}

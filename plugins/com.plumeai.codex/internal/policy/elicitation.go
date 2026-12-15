// elicitation.go 实现用户多题问答（requestUserInput）与 MCP 外链/表单审批处理。
package policy

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func (r *ServerRequestRouter) handleToolRequestUserInput(ctx context.Context, params map[string]any, rc ServerRequestContext) map[string]any {
	empty := map[string]any{"answers": map[string]any{}}
	if ctx.Err() != nil || rc.Actor == nil {
		return empty
	}
	rawQuestions, _ := params["questions"].([]any)
	answers := make(map[string]any, len(rawQuestions))

	for i, rawQ := range rawQuestions {
		if ctx.Err() != nil {
			return empty
		}
		q, ok := rawQ.(map[string]any)
		if !ok || q == nil {
			continue
		}
		id := nonEmptyStr(q["id"])
		if id == "" {
			id = fmt.Sprintf("question_%d", i+1)
		}
		header := nonEmptyStr(q["header"])
		body := nonEmptyStr(q["question"])
		if body == "" {
			body = header
		}
		if body == "" {
			body = id
		}
		isSecret, _ := q["isSecret"].(bool)
		isOther, _ := q["isOther"].(bool)

		var optLabels []string
		var optDetails []string
		if rawOpts, ok := q["options"].([]any); ok {
			for _, rawOpt := range rawOpts {
				if s, ok := rawOpt.(string); ok {
					if trimmed := strings.TrimSpace(s); trimmed != "" {
						optLabels = append(optLabels, trimmed)
					}
					continue
				}
				if rec, ok := rawOpt.(map[string]any); ok {
					label := nonEmptyStr(rec["label"])
					if label == "" {
						continue
					}
					optLabels = append(optLabels, label)
					if desc := nonEmptyStr(rec["description"]); desc != "" {
						optDetails = append(optDetails, fmt.Sprintf("- %s：%s", label, desc))
					}
				}
			}
		}

		prefix := ""
		if len(rawQuestions) > 1 {
			prefix = fmt.Sprintf("[%d/%d] ", i+1, len(rawQuestions))
		}
		headLine := prefix + body
		if header != "" && header != body {
			headLine = fmt.Sprintf("%s%s：%s", prefix, header, body)
		}
		lines := []string{headLine}
		lines = append(lines, optDetails...)
		if isOther {
			lines = append(lines, "提示：除上述选项外，可自由输入其他内容。")
		}
		if isSecret {
			lines = append(lines, "注意：此项为敏感信息，请勿外泄或粘贴到公开位置。")
		}

		res, err := rc.Actor.AskHuman(ctx, pluginsdk.AskHumanRequest{
			Question:         strings.Join(lines, "\n"),
			Options:          optLabels,
			AllowCustomInput: len(optLabels) == 0 || isOther,
			Multiline:        len(optLabels) == 0 && !isSecret,
		})
		if err != nil || ctx.Err() != nil {
			return empty
		}
		if res.Declined || res.Skipped || !res.Answered {
			answers[id] = map[string]any{"answers": []string{}}
		} else if len(res.Answers) > 0 {
			cleaned := make([]string, 0, len(res.Answers))
			for _, a := range res.Answers {
				if a != "" {
					cleaned = append(cleaned, a)
				}
			}
			answers[id] = map[string]any{"answers": cleaned}
		} else if res.Answer != "" {
			answers[id] = map[string]any{"answers": []string{res.Answer}}
		} else {
			answers[id] = map[string]any{"answers": []string{}}
		}
	}

	if ctx.Err() != nil {
		return empty
	}
	return map[string]any{"answers": answers}
}

func (r *ServerRequestRouter) handleMcpElicitation(ctx context.Context, reqID protocol.RPCID, params map[string]any, rc ServerRequestContext) map[string]any {
	cancelResp := map[string]any{"action": "cancel", "content": nil, "_meta": nil}
	if ctx.Err() != nil || rc.Actor == nil {
		return cancelResp
	}

	mode := nonEmptyStr(params["mode"])
	serverName := nonEmptyStr(params["serverName"])
	message := nonEmptyStr(params["message"])

	if mode == "url" {
		return r.handleMcpURLElicitation(ctx, serverName, message, nonEmptyStr(params["url"]), rc)
	}

	meta, _ := params["_meta"].(map[string]any)
	approvalKind := nonEmptyStr(meta["codex_approval_kind"])
	reqSchema, _ := params["requestedSchema"].(map[string]any)
	isFormMode := mode == "form" || mode == "openai/form" || mode == "openaiForm" ||
		(mode == "" && (reqSchema != nil || approvalKind == "mcp_tool_call"))
	if !isFormMode {
		return cancelResp
	}

	props, _ := reqSchema["properties"].(map[string]any)
	// 仅当 requestedSchema.properties 为空时走纯审批快捷路径（与 orca 一致）；携带表单字段时须先采集字段。
	if len(props) == 0 {
		return r.handleMcpToolCallApproval(ctx, reqID, serverName, message, meta, rc)
	}

	requiredSet := make(map[string]bool)
	if rawReq, ok := reqSchema["required"].([]any); ok {
		for _, item := range rawReq {
			if s, ok := item.(string); ok {
				requiredSet[s] = true
			}
		}
	}

	fieldNames := make([]string, 0, len(props))
	for name := range props {
		fieldNames = append(fieldNames, name)
	}
	sort.Strings(fieldNames)

	// 预检全部必填字段，存在不支持的非标量类型时立刻 fail-closed。
	for _, name := range fieldNames {
		if !requiredSet[name] {
			continue
		}
		ps, _ := props[name].(map[string]any)
		if normalizeScalarSchemaType(ps["type"], ps) == "" {
			return cancelResp
		}
	}

	content := make(map[string]any)
	promptedAny := false
	for _, name := range fieldNames {
		if ctx.Err() != nil {
			return cancelResp
		}
		ps, _ := props[name].(map[string]any)
		isReq := requiredSet[name]
		propType := normalizeScalarSchemaType(ps["type"], ps)
		if propType == "" {
			if isReq {
				return cancelResp
			}
			continue
		}
		val, omit, action, ok := promptFormField(ctx, rc, serverName, message, !promptedAny, name, ps, propType, isReq)
		promptedAny = true
		if action != "" {
			return map[string]any{"action": action, "content": nil, "_meta": nil}
		}
		if !ok {
			return cancelResp
		}
		if !omit {
			content[name] = val
		}
	}

	if ctx.Err() != nil {
		return cancelResp
	}
	return map[string]any{"action": "accept", "content": content, "_meta": nil}
}

func (r *ServerRequestRouter) handleMcpURLElicitation(ctx context.Context, serverName, message, urlStr string, rc ServerRequestContext) map[string]any {
	cancelResp := map[string]any{"action": "cancel", "content": nil, "_meta": nil}
	var lines []string
	if serverName != "" {
		lines = append(lines, fmt.Sprintf("MCP 服务「%s」需要外部授权确认：", serverName))
	} else {
		lines = append(lines, "MCP 服务需要外部授权确认：")
	}
	if message != "" {
		lines = append(lines, message)
	}
	if urlStr != "" {
		lines = append(lines, "授权链接："+urlStr)
	}
	lines = append(lines, "请在浏览器完成授权后选择结果。（注：「取消」仅跳过本次不保存记录；「永久拒绝」会被 Codex 记为当前线程拒绝该站点）")

	askReq := pluginsdk.AskHumanRequest{
		Question:  strings.Join(lines, "\n"),
		Options:   []string{"已完成授权", "取消（仅本次）", "永久拒绝该站点"},
		Multiline: false,
	}
	if isSafeHTTPSURL(urlStr) {
		askReq.ActionURL = urlStr
		askReq.ActionLabel = "打开授权链接"
	}
	res, err := rc.Actor.AskHuman(ctx, askReq)
	if err != nil || ctx.Err() != nil {
		return cancelResp
	}
	return map[string]any{"action": parseURLElicitationDecision(res), "content": nil, "_meta": nil}
}

func promptFormField(
	ctx context.Context,
	rc ServerRequestContext,
	serverName, message string,
	includeHeader bool,
	name string,
	ps map[string]any,
	propType string,
	isReq bool,
) (any, bool, string, bool) {
	title := nonEmptyStr(ps["title"])
	if title == "" {
		title = name
	}
	desc := nonEmptyStr(ps["description"])
	defVal, hasDef := ps["default"]

	options, allowedOpts := extractFormOptions(ps, propType)
	if len(options) == 0 && propType == "boolean" {
		options = []string{"true", "false"}
	}

	var lines []string
	if includeHeader && (serverName != "" || message != "") {
		if serverName != "" {
			lines = append(lines, fmt.Sprintf("MCP 服务「%s」请求补充表单信息：", serverName))
		}
		if message != "" {
			lines = append(lines, message)
		}
	}
	reqLabel := "选填"
	if isReq {
		reqLabel = "必填"
	}
	lines = append(lines, fmt.Sprintf("字段：%s（%s，%s）", title, propType, reqLabel))
	if desc != "" {
		lines = append(lines, "说明："+desc)
	}
	if hasDef && defVal != nil {
		lines = append(lines, fmt.Sprintf("默认值：%v", defVal))
	}

	res, err := rc.Actor.AskHuman(ctx, pluginsdk.AskHumanRequest{
		Question:         strings.Join(lines, "\n"),
		Options:          options,
		AllowCustomInput: len(options) == 0,
		AllowSkip:        !isReq,
		Multiline:        false,
	})
	if err != nil || ctx.Err() != nil || res.Expired {
		return nil, false, "cancel", false
	}
	if res.Declined {
		return nil, false, "decline", false
	}
	if res.Skipped {
		if !isReq {
			return nil, true, "", true
		}
		return nil, false, "cancel", false
	}
	if !res.Answered {
		return nil, false, "cancel", false
	}
	rawAns := res.Answer
	if rawAns == "" && len(res.Answers) > 0 {
		rawAns = res.Answers[0]
	}
	if len(allowedOpts) > 0 {
		if strings.TrimSpace(rawAns) == "" {
			if hasDef && defVal != nil {
				return normalizeFormScalarValue(defVal, propType), false, "", true
			}
			if !isReq {
				return nil, true, "", true
			}
			return nil, false, "", false
		}
		matched, ok := matchFormOption(rawAns, allowedOpts)
		if !ok {
			return nil, false, "", false
		}
		return matched, false, "", true
	}
	val, omit, ok := coerceScalarFieldAnswer(rawAns, propType, isReq, defVal, hasDef)
	return val, omit, "", ok
}

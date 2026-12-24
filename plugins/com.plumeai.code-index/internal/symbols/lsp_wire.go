// lsp_wire.go 将 internal/lsp 引擎接入 pluginsdk.Server：注册 lsp/lsp_rename 双工具、
// tool.execute(after) 写后诊断拦截器、会话/退出生命周期清理与 lsp.probe 设置页 RPC。
package symbols

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.code-index/internal/lsp"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const rpcMethodLSPProbe = "lsp.probe"

func (s *Service) registerLSPHandlers() error {
	if err := s.srv.Tool(lsp.ReadToolName, lsp.ReadToolInputSchema(), s.handleLSPReadTool); err != nil {
		return err
	}
	if err := s.srv.Tool(lsp.RenameToolName, lsp.RenameToolInputSchema(), s.handleLSPRenameTool); err != nil {
		return err
	}
	if err := s.srv.OnIntercept(pluginapi.InterceptToolExecute, pluginapi.PhaseAfter, s.handlePostWriteDiagnostics); err != nil {
		return err
	}
	if err := s.srv.OnHook(string(pluginapi.EventSessionClosed), s.handleSessionDetachEvent); err != nil {
		return err
	}
	if err := s.srv.OnHook(string(pluginapi.EventSessionDeleted), s.handleSessionDetachEvent); err != nil {
		return err
	}
	if err := s.srv.OnHook(string(pluginapi.EventSessionArchived), s.handleSessionDetachEvent); err != nil {
		return err
	}
	return nil
}

func (s *Service) resolveToolWorkspace(ctx context.Context, run pluginsdk.ToolRun) string {
	wsRoot := strings.TrimSpace(run.Call.CWD)
	if wsRoot == "" && run.Host != nil {
		if active, err := run.Host.Sessions().Active(ctx); err == nil {
			wsRoot = strings.TrimSpace(active.CWD)
		}
	}
	return wsRoot
}

func localeOfHost(host *pluginsdk.Host) string {
	if host != nil {
		if loc := strings.TrimSpace(host.Locale()); loc != "" {
			return loc
		}
	}
	return pluginapi.LocaleZhHans
}

func (s *Service) handleLSPReadTool(ctx context.Context, run pluginsdk.ToolRun) (pluginapi.ToolResult, error) {
	locale := localeOfHost(run.Host)
	req, err := lsp.ParseToolRequest(run.Call.Input)
	if err != nil {
		return pluginapi.ToolResult{
			Content: err.Error(),
			IsError: true,
			Summary: copyForLocale(locale).lspInvalidArgs,
		}, nil
	}
	wsRoot := s.resolveToolWorkspace(ctx, run)
	if sid := strings.TrimSpace(run.Call.SessionID); sid != "" && wsRoot != "" {
		s.lspMgr.AttachSession(sid, wsRoot)
	}
	res := s.lspMgr.ExecuteReadTool(ctx, req, lsp.ExecuteOptions{
		WorkspaceRoot: wsRoot,
		Locale:        locale,
	})
	return mapLSPToolResult(res), nil
}

func (s *Service) handleLSPRenameTool(ctx context.Context, run pluginsdk.ToolRun) (pluginapi.ToolResult, error) {
	locale := localeOfHost(run.Host)
	req, err := lsp.ParseToolRequest(run.Call.Input)
	if err != nil {
		return pluginapi.ToolResult{
			Content: err.Error(),
			IsError: true,
			Summary: copyForLocale(locale).lspRenameInvalidArgs,
		}, nil
	}
	wsRoot := s.resolveToolWorkspace(ctx, run)
	if sid := strings.TrimSpace(run.Call.SessionID); sid != "" && wsRoot != "" {
		s.lspMgr.AttachSession(sid, wsRoot)
	}

	// 跨文件重命名串行化，防止并发调用互相踩踏同一工作区文件。
	s.renameMu.Lock()
	defer s.renameMu.Unlock()

	var committer lsp.WorkspaceCommitter
	if run.Host != nil {
		committer = run.Workspace()
	}
	res := s.lspMgr.ExecuteRenameTool(ctx, req, lsp.ExecuteOptions{
		WorkspaceRoot: wsRoot,
		Locale:        locale,
		Committer:     committer,
	})
	return mapLSPToolResult(res), nil
}

func mapLSPToolResult(res lsp.ToolResult) pluginapi.ToolResult {
	details, _ := json.Marshal(res.Details)
	return pluginapi.ToolResult{
		Content: res.Output,
		IsError: res.IsError,
		Summary: res.Summary,
		Details: details,
	}
}

func (s *Service) handlePostWriteDiagnostics(
	ctx context.Context,
	req pluginapi.HookInterceptRequest,
	host *pluginsdk.Host,
) (pluginapi.HookInterceptResponse, error) {
	if s.lspMgr == nil || len(req.Payload) == 0 {
		return pluginapi.HookInterceptResponse{}, nil
	}
	var payload struct {
		Tool   string          `json:"tool"`
		CWD    string          `json:"cwd"`
		Input  json.RawMessage `json:"input"`
		Output struct {
			IsError bool `json:"isError"`
		} `json:"output"`
	}
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return pluginapi.HookInterceptResponse{}, nil
	}
	if payload.Output.IsError || (payload.Tool != "write" && payload.Tool != "edit") {
		return pluginapi.HookInterceptResponse{}, nil
	}
	cwd := strings.TrimSpace(payload.CWD)
	if cwd == "" {
		return pluginapi.HookInterceptResponse{}, nil
	}
	targetPath := extractTargetPathFromInput(payload.Input)
	if targetPath == "" {
		return pluginapi.HookInterceptResponse{}, nil
	}
	diagRes, err := s.lspMgr.CollectPostWriteDiagnostics(ctx, cwd, targetPath, localeOfHost(host))
	if err != nil || strings.TrimSpace(diagRes.Formatted) == "" {
		return pluginapi.HookInterceptResponse{}, nil
	}
	patch, err := json.Marshal(map[string]string{
		"appendContent": diagRes.Formatted,
	})
	if err != nil {
		return pluginapi.HookInterceptResponse{}, nil
	}
	return pluginapi.HookInterceptResponse{Patch: patch}, nil
}

func extractTargetPathFromInput(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return ""
	}
	for _, key := range []string{"path", "file", "filePath", "file_path"} {
		if v, ok := m[key].(string); ok {
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		}
	}
	return ""
}

func (s *Service) handleSessionDetachEvent(_ context.Context, ev pluginapi.HookEvent) error {
	if s.lspMgr == nil || strings.TrimSpace(ev.SessionID) == "" {
		return nil
	}
	if ev.Name == pluginapi.EventSessionArchived {
		p, err := pluginapi.DecodeSessionArchivedPayload(ev)
		if err != nil || !p.Archived {
			// 取消归档（archived=false）保留温热 LSP 进程池，仅真正归档才解绑会话。
			return nil
		}
	}
	s.lspMgr.DetachSession(ev.SessionID)
	return nil
}

type lspProbeResponse struct {
	WorkspaceRoot string            `json:"workspaceRoot"`
	Platform      string            `json:"platform"`
	Servers       []lsp.ProbeStatus `json:"servers"`
}

func (s *Service) rpcLSPProbe(req pluginapi.UIRPCRequest) (pluginapi.UIRPCResponse, error) {
	var in struct {
		WorkspaceRoot string `json:"workspaceRoot"`
	}
	if len(req.Args) > 0 {
		if err := json.Unmarshal(req.Args, &in); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, fmt.Sprintf("invalid lsp.probe args: %v", err))
		}
	}
	wsRoot := strings.TrimSpace(in.WorkspaceRoot)
	return marshalRPCResponse(lspProbeResponse{
		WorkspaceRoot: wsRoot,
		Platform:      runtime.GOOS,
		Servers:       s.lspMgr.ProbeServers(wsRoot),
	})
}

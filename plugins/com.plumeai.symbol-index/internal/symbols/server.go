// server.go 装配 com.plumeai.symbol-index 的 pluginsdk.Server、只读 symbol 工具与同步 ui.rpc 处理器。
package symbols

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	rpcMethodBootstrap = "symbols.bootstrap"
	rpcMethodStats     = "symbols.stats"
	rpcMethodRebuild   = "symbols.rebuild"
	rpcMethodSearch    = "symbols.search"
	rpcMethodOpenFile  = "symbols.openFile"
)

// ServiceOptions 配置符号索引插件的身份标识、插件私有数据目录与索引器选项。
type ServiceOptions struct {
	Identity       pluginapi.Identity
	DataDir        string
	IndexerOptions IndexerOptions
}

// Service 承载工作区符号索引器与 pluginsdk.Server。
type Service struct {
	srv     *pluginsdk.Server
	indexer *Indexer
}

// NewService 构造并注册 com.plumeai.symbol-index 的全部工具与 UI RPC 处理器。
func NewService(opts ServiceOptions) (*Service, error) {
	id := opts.Identity
	if strings.TrimSpace(id.ID) == "" {
		id.ID = PluginID
	}
	if strings.TrimSpace(id.Version) == "" {
		id.Version = DefaultVersion
	}
	if id.API == (pluginapi.VersionRange{}) {
		id.API = pluginapi.V2_9Range
	}

	ixOpts := opts.IndexerOptions
	if strings.TrimSpace(ixOpts.CacheDir) == "" && strings.TrimSpace(opts.DataDir) != "" {
		ixOpts.CacheDir = filepath.Join(strings.TrimSpace(opts.DataDir), "cache")
	}

	svc := &Service{
		srv: pluginsdk.New(pluginapi.Identity{
			ID:      id.ID,
			Version: id.Version,
			API:     id.API,
		}),
		indexer: NewIndexer(ixOpts),
	}
	if err := svc.registerHandlers(); err != nil {
		return nil, err
	}
	return svc, nil
}

// Server 返回底层 pluginsdk.Server 供 main.go 或 plugintest 驱动。
func (s *Service) Server() *pluginsdk.Server { return s.srv }

// Indexer 返回底层符号索引器实例，便于单测直接校验缓存状态。
func (s *Service) Indexer() *Indexer { return s.indexer }

// Close 预留优雅退出钩子（无常驻后台协程或文件监听）。
func (s *Service) Close() {}

func (s *Service) registerHandlers() error {
	if err := s.srv.Tool(ToolName, symbolInputSchema(), s.handleSymbolTool); err != nil {
		return err
	}
	if err := s.srv.OnUIMount(func(context.Context, pluginapi.UIMountRequest, *pluginsdk.Host) error {
		return nil
	}); err != nil {
		return err
	}
	if err := s.srv.OnUIUnmount(func(context.Context, pluginapi.UIUnmountBody, *pluginsdk.Host) error {
		return nil
	}); err != nil {
		return err
	}
	if err := s.srv.OnUIRPC(s.handleUIRPC); err != nil {
		return err
	}
	return nil
}

func symbolInputSchema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "query": {
      "type": "string",
      "description": "Symbol name or fuzzy query (exact, prefix, camelCase/snake_case initials, substring, or subsequence)."
    },
    "exact": {
      "type": "boolean",
      "description": "Only return exact symbol name matches (case-insensitive)."
    },
    "language": {
      "type": "string",
      "description": "Optional language filter (e.g. go, typescript, python, rust, java, cpp)."
    },
    "kind": {
      "type": "string",
      "description": "Optional symbol kind filter (func, method, class, struct, interface, type, enum, const, var, trait, module, table)."
    },
    "path_prefix": {
      "type": "string",
      "description": "Optional workspace-relative path prefix (e.g. internal/core/)."
    },
    "limit": {
      "type": "integer",
      "minimum": 1,
      "maximum": 200,
      "description": "Maximum number of matches to return (default 50, max 200)."
    }
  }
}`)
}

type symbolToolInput struct {
	Query      string `json:"query"`
	Name       string `json:"name"`
	Symbol     string `json:"symbol"`
	Pattern    string `json:"pattern"`
	Exact      bool   `json:"exact"`
	Language   string `json:"language"`
	Lang       string `json:"lang"`
	Kind       string `json:"kind"`
	Type       string `json:"type"`
	PathPrefix string `json:"path_prefix"`
	PathCamel  string `json:"pathPrefix"`
	Path       string `json:"path"`
	Limit      int    `json:"limit"`
}

func (in symbolToolInput) toQueryOptions() QueryOptions {
	query := firstNonEmpty(in.Query, in.Name, in.Symbol, in.Pattern)
	language := firstNonEmpty(in.Language, in.Lang)
	kind := firstNonEmpty(in.Kind, in.Type)
	pathPrefix := firstNonEmpty(in.PathPrefix, in.PathCamel, in.Path)
	return QueryOptions{
		Query:      query,
		Exact:      in.Exact,
		Language:   language,
		Kind:       kind,
		PathPrefix: pathPrefix,
		Limit:      in.Limit,
	}
}

func (s *Service) handleSymbolTool(ctx context.Context, run pluginsdk.ToolRun) (pluginapi.ToolResult, error) {
	locale := pluginapi.LocaleZhHans
	if run.Host != nil {
		locale = run.Host.Locale()
	}
	cp := copyForLocale(locale)

	var in symbolToolInput
	if len(run.Call.Input) > 0 {
		if err := json.Unmarshal(run.Call.Input, &in); err != nil {
			return pluginapi.ToolResult{
				Content: cp.toolInvalidArgs,
				IsError: true,
			}, nil
		}
	}

	opts := in.toQueryOptions()
	wsRoot := strings.TrimSpace(run.Call.CWD)
	if wsRoot == "" && run.Host != nil {
		if active, err := run.Host.Sessions().Active(ctx); err == nil {
			wsRoot = strings.TrimSpace(active.CWD)
		}
	}
	if wsRoot == "" {
		return pluginapi.ToolResult{
			Content: cp.workspaceMissing,
			IsError: true,
		}, nil
	}

	res, err := QueryWorkspace(ctx, s.indexer, wsRoot, opts)
	if err != nil {
		if errors.Is(err, ErrEmptyQuery) {
			return pluginapi.ToolResult{
				Content: cp.toolMissingQuery,
				IsError: true,
			}, nil
		}
		return pluginapi.ToolResult{
			Content: err.Error(),
			IsError: true,
		}, nil
	}

	details, _ := json.Marshal(map[string]any{
		"query":        res.Query,
		"totalMatches": res.TotalMatches,
		"shown":        len(res.Hits),
		"truncated":    res.Truncated,
		"fileCount":    res.Stats.FileCount,
		"symbolCount":  res.Stats.SymbolCount,
	})
	return pluginapi.ToolResult{
		Content: FormatToolResult(res),
		Summary: formatToolSummary(locale, res.Query),
		Details: details,
	}, nil
}

func (s *Service) handleUIRPC(ctx context.Context, req pluginapi.UIRPCRequest, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	switch strings.TrimSpace(req.Method) {
	case rpcMethodBootstrap:
		return s.rpcBootstrap(ctx, req, host)
	case rpcMethodStats:
		return s.rpcStats(req)
	case rpcMethodRebuild:
		return s.rpcRebuild(ctx, req)
	case rpcMethodSearch:
		return s.rpcSearch(ctx, req, host)
	case rpcMethodOpenFile:
		return s.rpcOpenFile(ctx, req, host)
	default:
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, fmt.Sprintf("unknown ui.rpc method %q", req.Method))
	}
}

type bootstrapResponse struct {
	Projects           []ProjectChoice `json:"projects"`
	WorkspaceRoot      string          `json:"workspaceRoot"`
	WorkspaceName      string          `json:"workspaceName"`
	Stats              *IndexStats     `json:"stats,omitempty"`
	MaxSymbols         int             `json:"maxSymbols"`
	SupportedLanguages int             `json:"supportedLanguages"`
}

func (s *Service) rpcBootstrap(ctx context.Context, req pluginapi.UIRPCRequest, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var in struct {
		WorkspaceRoot string `json:"workspaceRoot"`
	}
	if len(req.Args) > 0 {
		_ = json.Unmarshal(req.Args, &in)
	}

	projects, err := fetchHostProjects(ctx, host)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, fmt.Sprintf("list projects: %v", err))
	}
	var active pluginapi.ActiveSessionContext
	if host != nil {
		if cur, actErr := host.Sessions().Active(ctx); actErr == nil {
			active = cur
		}
	}

	wsRoot, wsName := resolveActiveWorkspace(in.WorkspaceRoot, active, projects)
	var statsPtr *IndexStats
	if wsRoot != "" {
		if st, ok := s.indexer.Stats(wsRoot); ok {
			statsPtr = &st
		}
	}
	return marshalRPCResponse(bootstrapResponse{
		Projects:           projects,
		WorkspaceRoot:      wsRoot,
		WorkspaceName:      wsName,
		Stats:              statsPtr,
		MaxSymbols:         MaxSymbols,
		SupportedLanguages: len(SupportedLanguages()),
	})
}

func (s *Service) rpcStats(req pluginapi.UIRPCRequest) (pluginapi.UIRPCResponse, error) {
	var in struct {
		WorkspaceRoot string `json:"workspaceRoot"`
	}
	if len(req.Args) > 0 {
		if err := json.Unmarshal(req.Args, &in); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid stats args")
		}
	}
	wsRoot := strings.TrimSpace(in.WorkspaceRoot)
	var statsPtr *IndexStats
	if wsRoot != "" {
		if st, ok := s.indexer.Stats(wsRoot); ok {
			statsPtr = &st
		}
	}
	return marshalRPCResponse(map[string]any{
		"workspaceRoot": wsRoot,
		"stats":         statsPtr,
	})
}

func (s *Service) rpcRebuild(ctx context.Context, req pluginapi.UIRPCRequest) (pluginapi.UIRPCResponse, error) {
	var in struct {
		WorkspaceRoot string `json:"workspaceRoot"`
	}
	if len(req.Args) > 0 {
		if err := json.Unmarshal(req.Args, &in); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid rebuild args")
		}
	}
	wsRoot := strings.TrimSpace(in.WorkspaceRoot)
	if wsRoot == "" {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, ErrWorkspaceRequired.Error())
	}
	idx, err := s.indexer.Rebuild(ctx, wsRoot)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
	}
	st := idx.Stats.Clone()
	return marshalRPCResponse(map[string]any{
		"workspaceRoot": idx.Root,
		"stats":         &st,
	})
}

func (s *Service) rpcSearch(ctx context.Context, req pluginapi.UIRPCRequest, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var in struct {
		WorkspaceRoot string `json:"workspaceRoot"`
		Query         string `json:"query"`
		Exact         bool   `json:"exact"`
		Language      string `json:"language"`
		Kind          string `json:"kind"`
		PathPrefix    string `json:"pathPrefix"`
		Limit         int    `json:"limit"`
	}
	if len(req.Args) > 0 {
		if err := json.Unmarshal(req.Args, &in); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid search args")
		}
	}
	wsRoot := strings.TrimSpace(in.WorkspaceRoot)
	if wsRoot == "" {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, ErrWorkspaceRequired.Error())
	}
	limit := in.Limit
	if limit <= 0 {
		limit = DefaultSearchLimit
	}
	res, err := QueryWorkspace(ctx, s.indexer, wsRoot, QueryOptions{
		Query:       in.Query,
		Exact:       in.Exact,
		Language:    in.Language,
		Kind:        in.Kind,
		PathPrefix:  in.PathPrefix,
		Limit:       limit,
		Interactive: true,
	})
	if err != nil {
		if errors.Is(err, ErrQueryTooShort) {
			locale := pluginapi.LocaleZhHans
			if host != nil {
				locale = host.Locale()
			}
			return marshalRPCResponse(map[string]any{
				"tooShort": true,
				"message":  copyForLocale(locale).queryTooShort,
				"query":    strings.TrimSpace(in.Query),
			})
		}
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
	}
	return marshalRPCResponse(res)
}

func (s *Service) rpcOpenFile(ctx context.Context, req pluginapi.UIRPCRequest, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	if host == nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeUnsupported, "host client unavailable")
	}
	var in struct {
		WorkspaceRoot string `json:"workspaceRoot"`
		File          string `json:"file"`
		Line          int    `json:"line"`
		GestureToken  string `json:"gestureToken"`
	}
	if len(req.Args) > 0 {
		if err := json.Unmarshal(req.Args, &in); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid openFile args")
		}
	}
	absTarget, err := resolveSafeWorkspaceFile(in.WorkspaceRoot, in.File)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, err.Error())
	}
	line := in.Line
	if line < 0 {
		line = 0
	}
	payload := map[string]any{
		"path": absTarget,
	}
	if line > 0 {
		payload["line"] = line
	}
	if sid := strings.TrimSpace(req.SessionID); sid != "" {
		payload["sessionId"] = sid
	}
	if err := host.HostAction(ctx, uischema.HostAction{
		Kind:         uischema.HostActionOpenPanel,
		Target:       "file_preview",
		Payload:      payload,
		GestureToken: strings.TrimSpace(in.GestureToken),
	}); err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
	}
	return marshalRPCResponse(map[string]any{
		"ok":   true,
		"path": absTarget,
		"line": line,
	})
}

func resolveSafeWorkspaceFile(workspaceRoot, relFile string) (string, error) {
	root, err := normalizeWorkspaceRoot(workspaceRoot)
	if err != nil {
		return "", err
	}
	rel := strings.TrimSpace(relFile)
	if rel == "" {
		return "", errors.New("file path is required")
	}
	nativeRel := filepath.FromSlash(rel)
	if filepath.IsAbs(nativeRel) {
		return "", errors.New("file path must be relative to workspace")
	}
	joined := filepath.Clean(filepath.Join(root, nativeRel))
	checkRel, err := filepath.Rel(root, joined)
	if err != nil || checkRel == "." || checkRel == ".." || strings.HasPrefix(checkRel, ".."+string(filepath.Separator)) {
		return "", errors.New("file path escapes workspace root")
	}
	if realTarget, err := filepath.EvalSymlinks(joined); err == nil {
		realTarget = filepath.Clean(realTarget)
		realRel, relErr := filepath.Rel(root, realTarget)
		if relErr != nil || realRel == "." || realRel == ".." || strings.HasPrefix(realRel, ".."+string(filepath.Separator)) {
			return "", errors.New("file symlink escapes workspace root")
		}
		return realTarget, nil
	}
	return joined, nil
}

func fetchHostProjects(ctx context.Context, host *pluginsdk.Host) ([]ProjectChoice, error) {
	if host == nil {
		return nil, nil
	}
	res, err := host.Capability(ctx, pluginapi.CapSessionsRead, "projects", "", "", nil)
	if err != nil {
		return nil, err
	}
	if len(res.Data) == 0 {
		return nil, nil
	}
	var env struct {
		Projects []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			Path string `json:"path"`
			Root string `json:"root"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(res.Data, &env); err != nil {
		return nil, err
	}
	out := make([]ProjectChoice, 0, len(env.Projects))
	for _, p := range env.Projects {
		root := firstNonEmpty(p.Path, p.Root)
		if root == "" {
			continue
		}
		name := strings.TrimSpace(p.Name)
		if name == "" {
			name = filepath.Base(root)
		}
		out = append(out, ProjectChoice{
			ID:       strings.TrimSpace(p.ID),
			Name:     name,
			RootPath: root,
		})
	}
	return out, nil
}

func resolveActiveWorkspace(requested string, active pluginapi.ActiveSessionContext, projects []ProjectChoice) (string, string) {
	if reqRoot := strings.TrimSpace(requested); reqRoot != "" {
		for _, p := range projects {
			if p.RootPath == reqRoot {
				return p.RootPath, p.Name
			}
		}
		return reqRoot, filepath.Base(reqRoot)
	}
	if pid := strings.TrimSpace(active.ProjectID); pid != "" {
		for _, p := range projects {
			if p.ID == pid {
				return p.RootPath, p.Name
			}
		}
	}
	if cwd := strings.TrimSpace(active.CWD); cwd != "" {
		for _, p := range projects {
			if p.RootPath == cwd {
				return p.RootPath, p.Name
			}
		}
		return cwd, filepath.Base(cwd)
	}
	if len(projects) > 0 {
		return projects[0].RootPath, projects[0].Name
	}
	return "", ""
}

func marshalRPCResponse(v any) (pluginapi.UIRPCResponse, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
	}
	return pluginapi.UIRPCResponse{Result: raw}, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

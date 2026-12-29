// server.go 实现 com.plumeai.image 的纯 v2 契约插件服务端装配（NewServer / ContractSpec）：
// 按需激活，注册 image_generate 工具、image-card 槽位生命周期追踪、image.action 受控交互 RPC 与 OnLocaleChanged 语言同步。
package image

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type mountedSurface struct {
	surfaceID string
	slotID    string
	mountSeq  uint64
	ctx       context.Context
	cancel    context.CancelFunc
}

type imageService struct {
	pluginID string

	// mu 保护宿主句柄与界面语言标识 locale，绝不跨 RPC 持有。
	mu     sync.Mutex
	host   *pluginsdk.Host
	locale string

	// lifecycleMu 仅保护表面挂载追踪表与单调卸载水位，绝不跨 IO 或 cancel 回调持有。
	lifecycleMu  sync.Mutex
	surfaces     map[string]*mountedSurface
	unmountedSeq map[string]uint64
}

// NewServer 构造发行身份参数化的 AI 生图纯契约插件服务端与对应 v2.15 清单。
func NewServer(id pluginapi.Identity) (*pluginsdk.Server, pluginapi.Manifest) {
	normID := normalizeIdentity(id)
	manifest := BuildManifest(normID)
	srv := pluginsdk.New(normID)

	svc := &imageService{
		pluginID:     normID.ID,
		locale:       srv.Locale(),
		surfaces:     make(map[string]*mountedSurface),
		unmountedSeq: make(map[string]uint64),
	}

	if err := srv.Tool(ToolName, imageGenerateInputSchema, svc.handleGenerateTool); err != nil {
		panic("image: register tool " + ToolName + ": " + err.Error())
	}
	// 以下回调在未启动的新 Server 上仅校验非空处理器，恒定成功。
	_ = srv.OnStarted(svc.handleStarted)
	_ = srv.OnUIMount(svc.handleUIMount)
	_ = srv.OnUIUnmount(svc.handleUIUnmount)
	_ = srv.OnUIRPC(svc.handleUIRPC)
	_ = srv.OnLocaleChanged(svc.handleLocaleChanged)

	return srv, manifest
}

// ContractSpec 返回便于无进程测试或流式运行器直接启动的契约清单与双向流入口。
// 每次调用 RunStream 都会构造独立 Server 实例，确保热停用后重启用时状态干净收敛。
func ContractSpec(id pluginapi.Identity) (pluginapi.Manifest, func(context.Context, io.Reader, io.Writer) error) {
	normID := normalizeIdentity(id)
	manifest := BuildManifest(normID)
	return manifest, func(ctx context.Context, in io.Reader, out io.Writer) error {
		srv, _ := NewServer(normID)
		return srv.RunStream(ctx, in, out)
	}
}

func (s *imageService) handleStarted(_ context.Context, host *pluginsdk.Host) {
	s.mu.Lock()
	s.host = host
	if host != nil {
		if loc := strings.TrimSpace(host.Locale()); loc != "" {
			s.locale = loc
		}
	}
	s.mu.Unlock()
}

func (s *imageService) resolveHost(host *pluginsdk.Host) *pluginsdk.Host {
	if host != nil {
		s.mu.Lock()
		if s.host == nil {
			s.host = host
		}
		s.mu.Unlock()
		return host
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.host
}

func (s *imageService) handleUIMount(_ context.Context, req pluginapi.UIMountRequest, host *pluginsdk.Host) error {
	surfaceID := strings.TrimSpace(req.SurfaceID)
	if surfaceID == "" {
		return pluginapi.NewError(pluginapi.CodeInvalidArgument, "surfaceId is required")
	}
	if req.Kind != "" && req.Kind != pluginapi.UISlotToolCard {
		return pluginapi.NewError(pluginapi.CodeNotFound, fmt.Sprintf("unsupported ui slot kind %q", req.Kind))
	}
	slotID := strings.TrimSpace(req.SlotID)
	if slotID != "" && slotID != ToolCardSlotID {
		return pluginapi.NewError(pluginapi.CodeNotFound, fmt.Sprintf("unknown ui slot %q", slotID))
	}
	if slotID == "" {
		slotID = ToolCardSlotID
	}

	var prevCancel context.CancelFunc
	s.lifecycleMu.Lock()
	if req.MountSeq > 0 {
		if req.MountSeq <= s.unmountedSeq[surfaceID] {
			s.lifecycleMu.Unlock()
			return nil
		}
		if cur := s.surfaces[surfaceID]; cur != nil && cur.mountSeq > 0 && req.MountSeq < cur.mountSeq {
			s.lifecycleMu.Unlock()
			return nil
		}
	}
	if prev := s.surfaces[surfaceID]; prev != nil {
		prevCancel = prev.cancel
	}
	surfCtx, surfCancel := context.WithCancel(context.Background())
	s.surfaces[surfaceID] = &mountedSurface{
		surfaceID: surfaceID,
		slotID:    slotID,
		mountSeq:  req.MountSeq,
		ctx:       surfCtx,
		cancel:    surfCancel,
	}
	s.lifecycleMu.Unlock()

	if host != nil {
		_ = s.resolveHost(host)
	}
	if prevCancel != nil {
		prevCancel()
	}
	return nil
}

func (s *imageService) handleUIUnmount(_ context.Context, body pluginapi.UIUnmountBody, _ *pluginsdk.Host) error {
	surfaceID := strings.TrimSpace(body.SurfaceID)
	if surfaceID == "" {
		return nil
	}

	var cancel context.CancelFunc
	s.lifecycleMu.Lock()
	cur := s.surfaces[surfaceID]
	if body.MountSeq > 0 {
		if body.MountSeq > s.unmountedSeq[surfaceID] {
			s.unmountedSeq[surfaceID] = body.MountSeq
		}
		if cur == nil || (cur.mountSeq > 0 && body.MountSeq < cur.mountSeq) {
			s.lifecycleMu.Unlock()
			return nil
		}
	} else {
		if cur == nil {
			s.lifecycleMu.Unlock()
			return nil
		}
		if cur.mountSeq > s.unmountedSeq[surfaceID] {
			s.unmountedSeq[surfaceID] = cur.mountSeq
		}
	}
	delete(s.surfaces, surfaceID)
	cancel = cur.cancel
	s.lifecycleMu.Unlock()

	if cancel != nil {
		cancel()
	}
	return nil
}

func (s *imageService) bindSurfaceContext(ctx context.Context, surfaceID string) (context.Context, func()) {
	sid := strings.TrimSpace(surfaceID)
	if sid == "" {
		return ctx, func() {}
	}
	s.lifecycleMu.Lock()
	var surfCtx context.Context
	if cur := s.surfaces[sid]; cur != nil {
		surfCtx = cur.ctx
	}
	s.lifecycleMu.Unlock()
	if surfCtx == nil {
		return ctx, func() {}
	}
	merged, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(surfCtx, cancel)
	return merged, func() {
		stop()
		cancel()
	}
}

func (s *imageService) handleUIRPC(
	ctx context.Context,
	req pluginapi.UIRPCRequest,
	host *pluginsdk.Host,
) (pluginapi.UIRPCResponse, error) {
	rpcCtx, release := s.bindSurfaceContext(ctx, req.SurfaceID)
	defer release()

	switch strings.TrimSpace(req.Method) {
	case RPCMethodAction:
		return s.handleAction(rpcCtx, req.Args, req.SessionID, host)
	default:
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, "unknown image rpc method")
	}
}

func (s *imageService) handleLocaleChanged(_ context.Context, locale string, host *pluginsdk.Host) error {
	s.mu.Lock()
	if clean := strings.TrimSpace(locale); clean != "" {
		s.locale = clean
	}
	if s.host == nil && host != nil {
		s.host = host
	}
	s.mu.Unlock()
	return nil
}

func (s *imageService) currentLocale(host *pluginsdk.Host) string {
	if host != nil {
		if loc := strings.TrimSpace(host.Locale()); loc != "" {
			return loc
		}
	}
	s.mu.Lock()
	loc := s.locale
	s.mu.Unlock()
	return loc
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

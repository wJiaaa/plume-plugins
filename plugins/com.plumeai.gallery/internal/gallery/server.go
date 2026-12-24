// server.go 实现 com.plumeai.gallery 服务端装配（NewServer）、UI 表面生命周期追踪，
// 以及 gallery.list 与 gallery.detail RPC 请求路由。
package gallery

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	maxGalleryFetchTotal = 2000
	defaultListPageLimit = pluginapi.MaxViewListLimit
)

type mountedSurface struct {
	surfaceID string
	slotID    string
	mountSeq  uint64
	ctx       context.Context
	cancel    context.CancelFunc
}

type galleryService struct {
	opMu   sync.Mutex
	host   *pluginsdk.Host
	locale string
	revs   map[string]uint64

	// lifecycleMu 仅保护表面挂载追踪表与单调卸载水位，绝不跨 IO 或 cancel 回调持有。
	lifecycleMu  sync.Mutex
	surfaces     map[string]*mountedSurface
	unmountedSeq map[string]uint64
}

// NewServer 构造 com.plumeai.gallery 外置通用画廊插件服务端及其 v2.12 契约清单。
func NewServer(id pluginapi.Identity) (*pluginsdk.Server, pluginapi.Manifest) {
	normID := normalizeIdentity(id)
	manifest := BuildManifest(normID)
	srv := pluginsdk.New(normID)

	svc := &galleryService{
		locale:       srv.Locale(),
		revs:         make(map[string]uint64),
		surfaces:     make(map[string]*mountedSurface),
		unmountedSeq: make(map[string]uint64),
	}

	_ = srv.OnStarted(svc.handleStarted)
	_ = srv.OnUIMount(svc.handleUIMount)
	_ = srv.OnUIUnmount(svc.handleUIUnmount)
	_ = srv.OnUIRPC(svc.handleUIRPC)
	_ = srv.OnLocaleChanged(svc.handleLocaleChanged)

	return srv, manifest
}

func (s *galleryService) handleStarted(_ context.Context, host *pluginsdk.Host) {
	s.opMu.Lock()
	s.host = host
	if host != nil {
		s.locale = host.Locale()
	}
	s.opMu.Unlock()
}

func (s *galleryService) handleLocaleChanged(_ context.Context, locale string, host *pluginsdk.Host) error {
	if clean := strings.TrimSpace(locale); clean != "" {
		s.opMu.Lock()
		s.locale = clean
		if s.host == nil && host != nil {
			s.host = host
		}
		s.opMu.Unlock()
	}
	return nil
}

func (s *galleryService) currentLocale(host *pluginsdk.Host) string {
	s.opMu.Lock()
	loc := s.locale
	if loc == "" && host != nil {
		loc = host.Locale()
	}
	if s.host == nil && host != nil {
		s.host = host
	}
	s.opMu.Unlock()
	return loc
}

func (s *galleryService) resolveHost(host *pluginsdk.Host) *pluginsdk.Host {
	if host != nil {
		s.opMu.Lock()
		if s.host == nil {
			s.host = host
		}
		s.opMu.Unlock()
		return host
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()
	return s.host
}

func (s *galleryService) handleUIMount(ctx context.Context, req pluginapi.UIMountRequest, host *pluginsdk.Host) error {
	surfaceID := strings.TrimSpace(req.SurfaceID)
	if surfaceID == "" {
		return pluginapi.NewError(pluginapi.CodeInvalidArgument, "surfaceId is required")
	}
	slotID := strings.TrimSpace(req.SlotID)
	if req.Kind != "" && req.Kind != pluginapi.UISlotPage {
		return pluginapi.NewError(pluginapi.CodeNotFound, "unsupported ui slot kind")
	}
	if slotID != "" && slotID != PageSlotID {
		return pluginapi.NewError(pluginapi.CodeNotFound, "unknown ui slot")
	}
	if slotID == "" {
		slotID = PageSlotID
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

func (s *galleryService) handleUIUnmount(_ context.Context, body pluginapi.UIUnmountBody, _ *pluginsdk.Host) error {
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

func (s *galleryService) bindSurfaceContext(ctx context.Context, surfaceID string) (context.Context, func()) {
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

func (s *galleryService) publishSurfaceEvent(ctx context.Context, host *pluginsdk.Host, event string, payload any) {
	topic := strings.TrimSpace(event)
	targetHost := s.resolveHost(host)
	if topic == "" || targetHost == nil {
		return
	}
	s.lifecycleMu.Lock()
	targets := make([]mountedSurface, 0, len(s.surfaces))
	for _, surf := range s.surfaces {
		if surf != nil {
			targets = append(targets, *surf)
		}
	}
	s.lifecycleMu.Unlock()
	if len(targets) == 0 {
		return
	}
	slices.SortFunc(targets, func(a, b mountedSurface) int {
		return cmp.Compare(a.surfaceID, b.surfaceID)
	})
	raw, err := json.Marshal(payload)
	if err != nil {
		raw = json.RawMessage(`{}`)
	}

	s.opMu.Lock()
	defer s.opMu.Unlock()
	for _, surf := range targets {
		s.revs[surf.surfaceID]++
		// 尽力通知全部已挂载画廊表面，单个表面发送失败不阻断其余表面更新。
		_ = targetHost.PublishUI(ctx, pluginapi.UIPublishBody{
			SurfaceID: surf.surfaceID,
			SlotID:    surf.slotID,
			MountSeq:  surf.mountSeq,
			Revision:  s.revs[surf.surfaceID],
			Event:     topic,
			Payload:   raw,
		})
	}
}

func (s *galleryService) handleUIRPC(
	ctx context.Context,
	req pluginapi.UIRPCRequest,
	host *pluginsdk.Host,
) (pluginapi.UIRPCResponse, error) {
	rpcCtx, release := s.bindSurfaceContext(ctx, req.SurfaceID)
	defer release()

	switch strings.TrimSpace(req.Method) {
	case RPCMethodList:
		return s.handleList(rpcCtx, req.Args, host)
	case RPCMethodDetail:
		return s.handleDetail(rpcCtx, req.Args, host)
	case RPCMethodAction:
		return s.handleAction(rpcCtx, req.Args, host)
	case RPCMethodPanelWidth:
		return s.handlePanelWidth(rpcCtx, req.Args, host)
	default:
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, "unknown gallery rpc method")
	}
}

func (s *galleryService) handleList(
	ctx context.Context,
	rawArgs json.RawMessage,
	host *pluginsdk.Host,
) (pluginapi.UIRPCResponse, error) {
	var req ListRequest
	if trimmed := bytes.TrimSpace(rawArgs); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &req); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid gallery.list args")
		}
	}
	targetHost := s.resolveHost(host)
	if targetHost == nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeProcessExited, "host transport is not initialized")
	}

	kindFilter := normalizeKindFilter(req.Kind)
	sourceFilter := strings.TrimSpace(req.Source)
	sessionFilter := strings.TrimSpace(req.SessionID)
	queryFilter := strings.TrimSpace(req.Query)
	hasFilter := kindFilter != "" || sourceFilter != "" || sessionFilter != "" || queryFilter != ""

	// 优先请求当前筛选条件对应的受控资产；无筛选时一次性拉取全量（上限 2000 条）以产出分类计数与来源会话表。
	rawItems, total, hasMore, err := fetchMediaAssets(ctx, targetHost, pluginapi.MediaAssetQueryRequest{
		Kind:      kindFilter,
		Source:    sourceFilter,
		SessionID: sessionFilter,
		Query:     queryFilter,
		Offset:    max(0, req.Offset),
		Limit:     clampListLimit(req.Limit),
	}, req.Offset == 0 && req.Limit == 0)
	if err != nil {
		return pluginapi.UIRPCResponse{}, err
	}

	sessionsMap := loadSessionSummaryMap(ctx, targetHost)
	// 先在包含 reference 节点的完整批次上计算兜底 FamilySize 与批次计数，避免主列表过滤参考图后丢失家族步数。
	familySizes := ComputeFamilySizes(rawItems)
	batchCounts := computeBatchCounts(rawItems)

	includeReference := kindFilter == KindReference
	items := make([]GalleryItem, 0, len(rawItems))
	skippedReferences := 0

	for _, raw := range rawItems {
		item := mapAssetItem(raw, sessionsMap, familySizes, batchCounts)
		// 对齐旧版画廊主网格规则：默认主相册不混入纯参考原图（kind="reference"），
		// 仅在详情衍生谱系树或显式按 kind="reference" 筛选时展示。
		if !includeReference && item.Kind == KindReference {
			skippedReferences++
			continue
		}
		items = append(items, item)
	}

	visibleTotal := max(0, total-skippedReferences)
	if !hasMore && req.Offset == 0 {
		visibleTotal = len(items)
	}

	// 始终基于无筛选全库基线统计 counts、sessions 与 libraryTotal，避免筛选态下其他分类计数归零或来源会话下拉塌陷。
	baselineItems := items
	if hasFilter || includeReference {
		if probeRaw, _, _, pErr := fetchMediaAssets(ctx, targetHost, pluginapi.MediaAssetQueryRequest{}, true); pErr == nil {
			probeFam := ComputeFamilySizes(probeRaw)
			probeBatch := computeBatchCounts(probeRaw)
			baselineItems = make([]GalleryItem, 0, len(probeRaw))
			for _, raw := range probeRaw {
				mapped := mapAssetItem(raw, sessionsMap, probeFam, probeBatch)
				if mapped.Kind == KindReference {
					continue
				}
				baselineItems = append(baselineItems, mapped)
			}
		}
	}

	counts, sessions := summarizeAlbumBaseline(baselineItems)
	libraryTotal := counts[KindAll]
	if !hasFilter && !includeReference && hasMore && visibleTotal > libraryTotal {
		libraryTotal = visibleTotal
	}

	limit := clampListLimit(req.Limit)
	return marshalRPCResult(ListResponse{
		Items:        items,
		Total:        visibleTotal,
		LibraryTotal: libraryTotal,
		EmptyLibrary: libraryTotal == 0,
		Offset:       max(0, req.Offset),
		Limit:        limit,
		HasMore:      hasMore,
		Counts:       counts,
		Sessions:     sessions,
	})
}

func (s *galleryService) handleDetail(
	ctx context.Context,
	rawArgs json.RawMessage,
	host *pluginsdk.Host,
) (pluginapi.UIRPCResponse, error) {
	var req DetailRequest
	if trimmed := bytes.TrimSpace(rawArgs); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &req); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid gallery.detail args")
		}
	}
	targetHost := s.resolveHost(host)
	if targetHost == nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeProcessExited, "host transport is not initialized")
	}

	mediaRef := strings.TrimSpace(req.MediaRef)
	if mediaRef == "" {
		itemID := strings.TrimSpace(req.ItemID)
		if pluginapi.IsSafeMediaRef(itemID) {
			mediaRef = itemID
		} else if itemID != "" {
			resolved, err := lookupMediaRefByObjectID(ctx, targetHost, itemID)
			if err != nil {
				return pluginapi.UIRPCResponse{}, err
			}
			mediaRef = resolved
		}
	}
	if !pluginapi.IsSafeMediaRef(mediaRef) {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "gallery.detail requires valid mediaRef or itemId")
	}

	linResp, err := targetHost.Media().Lineage(ctx, pluginapi.MediaAssetLineageRequest{MediaRef: mediaRef})
	if err != nil {
		return pluginapi.UIRPCResponse{}, err
	}

	sessionsMap := loadSessionSummaryMap(ctx, targetHost)
	allRaw := make([]pluginapi.MediaAssetItem, 0, len(linResp.Items)+1)
	seenRoot := false
	for _, it := range linResp.Items {
		if it.ObjectID == linResp.Root.ObjectID {
			seenRoot = true
		}
		allRaw = append(allRaw, it)
	}
	if !seenRoot && linResp.Root.ObjectID != "" {
		allRaw = append(allRaw, linResp.Root)
	}

	familySizes := ComputeFamilySizes(allRaw)
	batchCounts := computeBatchCounts(allRaw)

	familyItems := make([]GalleryItem, 0, len(allRaw))
	for _, raw := range allRaw {
		item := mapAssetItem(raw, sessionsMap, familySizes, batchCounts)
		if item.FamilySize < len(allRaw) {
			item.FamilySize = len(allRaw)
		}
		familyItems = append(familyItems, item)
	}

	rootItem := mapAssetItem(linResp.Root, sessionsMap, familySizes, batchCounts)
	if rootItem.FamilySize < len(allRaw) {
		rootItem.FamilySize = len(allRaw)
	}

	tree := BuildLineageTree(familyItems, linResp.Edges, rootItem.ID)
	openSID := resolveOpenSessionID(rootItem, tree.Order, linResp.Edges)

	return marshalRPCResult(DetailResponse{
		Item:          rootItem,
		Family:        tree.Order,
		Nodes:         tree.Nodes,
		Links:         tree.Links,
		Lanes:         tree.Lanes,
		Edges:         linResp.Edges,
		HasSession:    openSID != "",
		OpenSessionID: openSID,
	})
}

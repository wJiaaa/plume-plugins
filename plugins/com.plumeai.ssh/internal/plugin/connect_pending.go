// connect_pending.go 管理在途 SSH 建连尝试的登记、防重入、取消与状态快照广播。
package sshplugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.ssh/internal/sshcore"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// PendingConnectSnapshot 描述一条正在建立中的 SSH 连接尝试（用于左侧栏加载态与主舞台临时连接页）。
type PendingConnectSnapshot struct {
	AttemptID string `json:"attemptId"`
	HostID    string `json:"hostId"`
	HostName  string `json:"hostName"`
	User      string `json:"user"`
	Addr      string `json:"addr"`
	StartedAt int64  `json:"startedAt"`
}

type pendingConnectEntry struct {
	snap      PendingConnectSnapshot
	cancel    context.CancelFunc
	cancelled atomic.Bool
}

func formatPublicEndpoint(address string, port int) string {
	host := strings.TrimSpace(address)
	if port <= 0 {
		port = 22
	}
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		return fmt.Sprintf("[%s]:%d", host, port)
	}
	return fmt.Sprintf("%s:%d", host, port)
}

// beginPendingConnect 登记一条新的在途连接；当 forceNew 为 false 且同 hostId 已有未取消尝试时直接返回既有快照。
func (s *Service) beginPendingConnect(
	parent context.Context,
	host sshcore.PublicHost,
	forceNew bool,
) (entry *pendingConnectEntry, dialCtx context.Context, existing *PendingConnectSnapshot, all []PendingConnectSnapshot) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()

	if !forceNew {
		for _, cur := range s.pending {
			if cur.snap.HostID == host.ID && !cur.cancelled.Load() {
				cp := cur.snap
				return nil, nil, &cp, s.listPendingConnectsLocked()
			}
		}
	}

	s.pendingSeq++
	attemptID := fmt.Sprintf("conn-%d", s.pendingSeq)
	dialCtx, cancel := context.WithCancel(parent)
	entry = &pendingConnectEntry{
		snap: PendingConnectSnapshot{
			AttemptID: attemptID,
			HostID:    host.ID,
			HostName:  host.Name,
			User:      host.User,
			Addr:      formatPublicEndpoint(host.Address, host.Port),
			StartedAt: time.Now().UnixMilli(),
		},
		cancel: cancel,
	}
	s.pending[attemptID] = entry
	return entry, dialCtx, nil, s.listPendingConnectsLocked()
}

// finishPendingConnect 在建连结束时移除在途记录并释放其取消函数，返回是否曾被主动取消。
func (s *Service) finishPendingConnect(entry *pendingConnectEntry) (bool, []PendingConnectSnapshot) {
	if entry == nil {
		return false, s.listPendingConnects()
	}
	s.pendingMu.Lock()
	if cur, ok := s.pending[entry.snap.AttemptID]; ok && cur == entry {
		delete(s.pending, entry.snap.AttemptID)
	}
	wasCancelled := entry.cancelled.Load()
	remaining := s.listPendingConnectsLocked()
	s.pendingMu.Unlock()

	if entry.cancel != nil {
		entry.cancel()
	}
	return wasCancelled, remaining
}

// cancelPendingConnect 按 attemptId 或 hostId 取消在途建连，立即摘除记录并在锁外中止拨号上下文。
func (s *Service) cancelPendingConnect(attemptID, hostID string) ([]PendingConnectSnapshot, []PendingConnectSnapshot) {
	aid := strings.TrimSpace(attemptID)
	hid := strings.TrimSpace(hostID)
	if aid == "" && hid == "" {
		return nil, s.listPendingConnects()
	}

	var matched []*pendingConnectEntry
	s.pendingMu.Lock()
	for id, cur := range s.pending {
		if (aid != "" && id == aid) || (aid == "" && hid != "" && cur.snap.HostID == hid) {
			cur.cancelled.Store(true)
			delete(s.pending, id)
			matched = append(matched, cur)
		}
	}
	remaining := s.listPendingConnectsLocked()
	s.pendingMu.Unlock()

	cancelled := make([]PendingConnectSnapshot, 0, len(matched))
	for _, cur := range matched {
		if cur.cancel != nil {
			cur.cancel()
		}
		cancelled = append(cancelled, cur.snap)
	}
	return cancelled, remaining
}

// cancelAllPendingConnects 在插件关闭时中止全部尚未完成的 SSH 拨号与握手。
func (s *Service) cancelAllPendingConnects() {
	s.pendingMu.Lock()
	matched := make([]*pendingConnectEntry, 0, len(s.pending))
	for id, cur := range s.pending {
		cur.cancelled.Store(true)
		delete(s.pending, id)
		matched = append(matched, cur)
	}
	s.pendingMu.Unlock()

	for _, cur := range matched {
		if cur.cancel != nil {
			cur.cancel()
		}
	}
}

func (s *Service) listPendingConnects() []PendingConnectSnapshot {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	return s.listPendingConnectsLocked()
}

func (s *Service) listPendingConnectsLocked() []PendingConnectSnapshot {
	out := make([]PendingConnectSnapshot, 0, len(s.pending))
	for _, cur := range s.pending {
		if cur.cancelled.Load() {
			continue
		}
		out = append(out, cur.snap)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartedAt != out[j].StartedAt {
			return out[i].StartedAt < out[j].StartedAt
		}
		return out[i].AttemptID < out[j].AttemptID
	})
	return out
}

func (s *Service) rpcConnectCancel(ctx context.Context, raw json.RawMessage) (pluginapi.UIRPCResponse, error) {
	var in struct {
		AttemptID string `json:"attemptId,omitempty"`
		HostID    string `json:"hostId,omitempty"`
	}
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	cancelled, remaining := s.cancelPendingConnect(in.AttemptID, in.HostID)
	for _, item := range cancelled {
		s.publishEvent(ctx, "ssh.connect_cancelled", map[string]any{
			"attemptId":          item.AttemptID,
			"hostId":             item.HostID,
			"pendingConnections": remaining,
		})
	}
	return marshalRPC(map[string]any{
		"ok":                 true,
		"cancelled":          len(cancelled),
		"pendingConnections": remaining,
	})
}

func (s *Service) rpcConnect(ctx context.Context, raw json.RawMessage, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var in struct {
		HostID   string `json:"hostId"`
		Cols     int    `json:"cols,omitempty"`
		Rows     int    `json:"rows,omitempty"`
		ForceNew bool   `json:"forceNew,omitempty"`
	}
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	hostID := strings.TrimSpace(in.HostID)
	if hostID == "" {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "hostId is required")
	}

	var (
		pendingEntry *pendingConnectEntry
		attemptID    string
		dialCtx      = ctx
	)
	if pub, ok := s.core.Store().GetPublic(hostID); ok {
		entry, dctx, existing, all := s.beginPendingConnect(ctx, pub, in.ForceNew)
		if existing != nil {
			s.publishEvent(context.Background(), "ssh.connecting", map[string]any{
				"attempt":            *existing,
				"pendingConnections": all,
			})
			return marshalRPC(map[string]any{
				"connecting":        true,
				"alreadyConnecting": true,
				"attempt":           *existing,
			})
		}
		pendingEntry = entry
		attemptID = entry.snap.AttemptID
		dialCtx = dctx
		s.publishEvent(context.Background(), "ssh.connecting", map[string]any{
			"attempt":            entry.snap,
			"pendingConnections": all,
		})
	}

	ls, err := s.core.Connect(dialCtx, hostID, sshcore.ConnectOptions{Cols: in.Cols, Rows: in.Rows})
	if err != nil {
		wasCancelled, remaining := s.finishPendingConnect(pendingEntry)
		if wasCancelled || errors.Is(err, context.Canceled) {
			s.publishEvent(context.Background(), "ssh.connect_cancelled", map[string]any{
				"attemptId":          attemptID,
				"hostId":             hostID,
				"pendingConnections": remaining,
			})
			return marshalRPC(map[string]any{
				"cancelled": true,
				"attemptId": attemptID,
			})
		}
		var unk *sshcore.HostKeyUnknownError
		if errors.As(err, &unk) {
			tofu := map[string]any{
				"attemptId":          attemptID,
				"hostId":             hostID,
				"addr":               unk.Addr,
				"keyType":            unk.KeyType,
				"fingerprint":        unk.Fingerprint,
				"pendingConnections": remaining,
			}
			s.publishEvent(ctx, "ssh.tofu_required", tofu)
			return marshalRPC(map[string]any{
				"hostKeyUnknown": true,
				"tofu":           tofu,
			})
		}
		var mis *sshcore.HostKeyMismatchError
		if errors.As(err, &mis) {
			mismatchPayload := map[string]any{
				"attemptId":           attemptID,
				"hostId":              hostID,
				"hostKeyMismatch":     true,
				"addr":                mis.Addr,
				"keyType":             mis.KeyType,
				"fingerprint":         mis.ActualFP,
				"expectedFingerprint": mis.ExpectedFP,
				"message":             mis.Error(),
				"pendingConnections":  remaining,
			}
			s.publishEvent(ctx, "ssh.connect_error", mismatchPayload)
			return marshalRPC(mismatchPayload)
		}
		s.publishEvent(ctx, "ssh.connect_error", map[string]any{
			"attemptId":          attemptID,
			"hostId":             hostID,
			"hostKeyMismatch":    false,
			"message":            err.Error(),
			"pendingConnections": remaining,
		})
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
	}

	if pendingEntry != nil && pendingEntry.cancelled.Load() {
		_ = s.core.Disconnect(ls.ID)
		_, remaining := s.finishPendingConnect(pendingEntry)
		s.publishEvent(context.Background(), "ssh.connect_cancelled", map[string]any{
			"attemptId":          attemptID,
			"hostId":             hostID,
			"pendingConnections": remaining,
		})
		return marshalRPC(map[string]any{
			"cancelled": true,
			"attemptId": attemptID,
		})
	}

	if err := s.attachPTYBridge(ctx, host, ls, in.Cols, in.Rows); err != nil {
		_ = s.core.Disconnect(ls.ID)
		_, remaining := s.finishPendingConnect(pendingEntry)
		s.publishEvent(context.Background(), "ssh.connect_error", map[string]any{
			"attemptId":          attemptID,
			"hostId":             hostID,
			"hostKeyMismatch":    false,
			"message":            err.Error(),
			"pendingConnections": remaining,
		})
		return pluginapi.UIRPCResponse{}, err
	}
	wasCancelled, remaining := s.finishPendingConnect(pendingEntry)
	if wasCancelled {
		s.stopPTYBridge(ls.ID)
		_ = s.core.Disconnect(ls.ID)
		s.publishEvent(context.Background(), "ssh.connect_cancelled", map[string]any{
			"attemptId":          attemptID,
			"hostId":             hostID,
			"pendingConnections": remaining,
		})
		return marshalRPC(map[string]any{
			"cancelled": true,
			"attemptId": attemptID,
		})
	}
	snap := ls.Snapshot()
	s.mu.Lock()
	s.activeConnID = snap.ConnectionID
	shouldActivate := s.pageVisible && (s.pageFocused || !s.settings.AutoPauseMetricsOnBlur)
	s.mu.Unlock()
	if shouldActivate {
		s.setMetricsActive(true, snap.ConnectionID)
	}
	s.publishEvent(ctx, "ssh.connected", map[string]any{
		"attemptId":          attemptID,
		"session":            snap,
		"activeConnectionId": snap.ConnectionID,
		"pendingConnections": remaining,
	})
	return marshalRPC(map[string]any{
		"connected":          true,
		"attemptId":          attemptID,
		"session":            snap,
		"activeConnectionId": snap.ConnectionID,
	})
}

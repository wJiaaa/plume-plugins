// panel_width.go 实现画廊详情右侧信息栏宽度的范围校验、默认值回落与插件 KV 持久化（gallery.panel_width）。
package gallery

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	// DefaultPanelWidth 为宽屏下右侧详情信息栏默认宽度（px）。
	DefaultPanelWidth = 340.0
	// MinPanelWidth 为宽屏下右侧详情信息栏允许拖拽的最小宽度（px）。
	MinPanelWidth = 280.0
	// MaxPanelWidth 为宽屏下右侧详情信息栏允许拖拽的最大宽度（px）。
	MaxPanelWidth = 520.0

	storeKeyPanelWidth = "gallery.panel_width"
)

func clampPanelWidth(w float64) float64 {
	if math.IsNaN(w) || math.IsInf(w, 0) || w <= 0 {
		return DefaultPanelWidth
	}
	if w < MinPanelWidth {
		return MinPanelWidth
	}
	if w > MaxPanelWidth {
		return MaxPanelWidth
	}
	return math.Round(w)
}

func isValidPanelWidthInput(w float64) bool {
	return !math.IsNaN(w) && !math.IsInf(w, 0) && w >= MinPanelWidth && w <= MaxPanelWidth
}

func (s *galleryService) loadPanelWidth(ctx context.Context, host *pluginsdk.Host) float64 {
	targetHost := s.resolveHost(host)
	if targetHost == nil {
		return DefaultPanelWidth
	}
	raw, found, err := targetHost.Store().Get(ctx, storeKeyPanelWidth)
	if err != nil || !found || len(bytes.TrimSpace(raw)) == 0 {
		return DefaultPanelWidth
	}
	var payload struct {
		Width float64 `json:"width"`
	}
	if json.Unmarshal(raw, &payload) == nil && payload.Width > 0 {
		return clampPanelWidth(payload.Width)
	}
	var num float64
	if json.Unmarshal(raw, &num) == nil && num > 0 {
		return clampPanelWidth(num)
	}
	return DefaultPanelWidth
}

func (s *galleryService) handlePanelWidth(
	ctx context.Context,
	rawArgs json.RawMessage,
	host *pluginsdk.Host,
) (pluginapi.UIRPCResponse, error) {
	var req PanelWidthRequest
	if trimmed := bytes.TrimSpace(rawArgs); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &req); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid gallery.panel_width args")
		}
	}

	op := strings.ToLower(strings.TrimSpace(req.Op))
	if op == "" {
		if req.Width > 0 {
			op = "set"
		} else {
			op = "get"
		}
	}

	switch op {
	case "get":
		w := s.loadPanelWidth(ctx, host)
		return marshalRPCResult(PanelWidthResponse{Width: w})

	case "set":
		if !isValidPanelWidthInput(req.Width) {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "panel width must be between 280 and 520")
		}
		targetHost := s.resolveHost(host)
		if targetHost == nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeProcessExited, "host transport is not initialized")
		}
		saved := clampPanelWidth(req.Width)
		if err := targetHost.Store().Set(ctx, storeKeyPanelWidth, PanelWidthResponse{Width: saved}); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		return marshalRPCResult(PanelWidthResponse{Width: saved})

	default:
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "unsupported gallery.panel_width op")
	}
}

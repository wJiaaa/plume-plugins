// packages_ui.go 构建设置页中的 Pi 第三方包管理分区并处理刷新、安装、移除、全部更新与二次确认动作。
package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/engine"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/translator"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	ControlPackageSource      = "package_source"
	ActionRefreshPackages     = "refresh_packages"
	ActionUpdatePackages      = "update_packages"
	ActionInstallPackage      = "install_package"
	ActionRemovePackagePrefix = "remove_package_"
	ActionConfirmPackageOp    = "confirm_package_op"
	ActionCancelPackageOp     = "cancel_package_op"

	pendingPkgKindInstall = "install"
	pendingPkgKindRemove  = "remove"

	maxSettingsPackagesShown = 8
	packageMutateTimeout     = 130 * time.Second
	packageRefreshTimeout    = 20 * time.Second
)

// PendingPackageOp 保存等待用户二次确认的高风险 Pi 包变更请求。
type PendingPackageOp struct {
	Kind   string
	Source string
}

func buildPackagesSectionNodes(m uiMessages, s SettingsSnapshot) []uischema.Node {
	nodes := []uischema.Node{
		{Kind: uischema.NodeDivider, Label: enginekit.SanitizeUILabel(m.tabPackages, "Pi Packages")},
	}

	badge := uischema.Node{Kind: uischema.NodeBadge, Text: m.pkgBadgeUnloaded, Tone: uischema.ToneNeutral}
	switch {
	case s.PackagesLoading:
		badge = uischema.Node{Kind: uischema.NodeBadge, Text: m.pkgBadgeLoading, Tone: uischema.ToneInfo}
	case len(s.Packages) > 0:
		badge = uischema.Node{Kind: uischema.NodeBadge, Text: fmt.Sprintf(m.pkgBadgeCountFmt, len(s.Packages)), Tone: uischema.ToneInfo}
	case s.PackagesLoaded:
		badge = uischema.Node{Kind: uischema.NodeBadge, Text: m.pkgBadgeEmpty, Tone: uischema.ToneNeutral}
	}

	refreshLabel := m.btnRefreshPackages
	if s.PackagesLoading {
		refreshLabel = m.btnRefreshingPackages
	}
	updateLabel := m.btnUpdatePackages
	if s.PkgOpRunning {
		updateLabel = m.btnUpdatingPackages
	}
	disableHeaderBtns := !s.CLI.Found || s.PackagesLoading || s.PkgOpRunning
	nodes = append(nodes, uischema.Node{
		Kind:  uischema.NodeRow,
		Align: "between",
		Gap:   8,
		Wrap:  true,
		Children: []uischema.Node{
			badge,
			{
				Kind: uischema.NodeRow,
				Gap:  8,
				Children: []uischema.Node{
					{
						Kind:     uischema.NodeButton,
						ID:       ActionRefreshPackages,
						Label:    enginekit.SanitizeUILabel(refreshLabel, ActionRefreshPackages),
						Style:    uischema.StyleSecondary,
						Disabled: disableHeaderBtns,
					},
					{
						Kind:     uischema.NodeButton,
						ID:       ActionUpdatePackages,
						Label:    enginekit.SanitizeUILabel(updateLabel, ActionUpdatePackages),
						Style:    uischema.StyleSecondary,
						Disabled: !s.CLI.Found || s.PkgOpRunning,
					},
				},
			},
		},
	})

	if errMsg := strings.TrimSpace(s.PackagesError); errMsg != "" {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Title: m.pkgErrTitle,
			Text:  enginekit.SanitizeUIText(errMsg, "-"),
			Tone:  uischema.ToneDanger,
		})
	}
	if fb := strings.TrimSpace(s.PkgFeedbackMsg); fb != "" {
		title := m.pkgFeedbackOKTitle
		tone := s.PkgFeedbackTone
		if tone == "" {
			tone = uischema.ToneInfo
		}
		if tone == uischema.ToneDanger {
			title = m.pkgFeedbackErrTitle
		}
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Title: title,
			Text:  enginekit.SanitizeUIText(fb, "-"),
			Tone:  tone,
		})
	}

	if s.PendingPkgOp != nil && strings.TrimSpace(s.PendingPkgOp.Source) != "" {
		nodes = append(nodes, buildPendingPackageConfirmNode(m, *s.PendingPkgOp, s.PkgOpRunning))
	}

	if len(s.Packages) == 0 {
		emptyMsg := m.pkgUnloadedText
		if s.PackagesLoaded {
			emptyMsg = m.pkgEmptyText
		}
		nodes = append(nodes, uischema.Node{Kind: uischema.NodeText, Text: emptyMsg, Muted: true})
	} else {
		shown := len(s.Packages)
		if shown > maxSettingsPackagesShown {
			shown = maxSettingsPackagesShown
		}
		for i := 0; i < shown; i++ {
			pkg := s.Packages[i]
			scopeLabel := m.pkgScopeUser
			if pkg.Scope == "project" {
				scopeLabel = m.pkgScopeProject
			}
			label := fmt.Sprintf("[%s] %s", scopeLabel, engine.PackageDisplayLabel(pkg.Source))
			tip := pkg.Source
			if pkg.ResolvedPath != "" && pkg.ResolvedPath != pkg.Source {
				tip = fmt.Sprintf("%s -> %s", pkg.Source, pkg.ResolvedPath)
			}
			var actionNode uischema.Node
			if pkg.Scope == "user" {
				actionNode = uischema.Node{
					Kind:     uischema.NodeButton,
					ID:       fmt.Sprintf("%s%d", ActionRemovePackagePrefix, i),
					Label:    enginekit.SanitizeUILabel(m.btnRemovePackage, "Remove"),
					Style:    uischema.StyleGhost,
					Disabled: !s.CLI.Found || s.PkgOpRunning,
				}
			} else {
				actionNode = uischema.Node{
					Kind: uischema.NodeBadge,
					Text: enginekit.SanitizeUILabel(m.pkgScopeProjectReadOnly, "project"),
					Tone: uischema.ToneNeutral,
				}
			}
			nodes = append(nodes, uischema.Node{
				Kind:  uischema.NodeRow,
				Align: "between",
				Gap:   8,
				Wrap:  true,
				Children: []uischema.Node{
					{
						Kind:    uischema.NodeText,
						Text:    enginekit.SanitizeUIText(label, pkg.Source),
						Tooltip: enginekit.SanitizeUITooltip(tip),
						Mono:    true,
					},
					actionNode,
				},
			})
		}
		if len(s.Packages) > shown {
			nodes = append(nodes, uischema.Node{
				Kind:  uischema.NodeText,
				Text:  fmt.Sprintf(m.pkgMoreFmt, len(s.Packages)-shown),
				Muted: true,
			})
		}
	}

	nodes = append(nodes, uischema.Node{
		Kind:        uischema.NodeInput,
		ID:          ControlPackageSource,
		Label:       m.fieldPkgSource,
		Value:       enginekit.SanitizeUIText(s.PkgSourceInput, ""),
		Placeholder: m.phPkgSource,
		Tooltip:     m.tipPkgSource,
		Disabled:    !s.CLI.Found || s.PkgOpRunning,
	})
	if errMsg := strings.TrimSpace(s.PkgSourceErr); errMsg != "" {
		nodes = append(nodes, uischema.Node{
			Kind: uischema.NodeText,
			Text: enginekit.SanitizeUIText(errMsg, "-"),
			Tone: uischema.ToneDanger,
		})
	}
	nodes = append(nodes, uischema.Node{
		Kind:  uischema.NodeRow,
		Align: "end",
		Gap:   8,
		Children: []uischema.Node{{
			Kind:     uischema.NodeButton,
			ID:       ActionInstallPackage,
			Label:    enginekit.SanitizeUILabel(m.btnInstallPackage, ActionInstallPackage),
			Style:    uischema.StyleSecondary,
			Disabled: !s.CLI.Found || s.PkgOpRunning,
		}},
	})
	return nodes
}

func buildPendingPackageConfirmNode(m uiMessages, op PendingPackageOp, running bool) uischema.Node {
	title := m.pkgConfirmInstallTitle
	text := fmt.Sprintf(m.pkgConfirmInstallFmt, op.Source)
	confirmLabel := m.btnConfirmInstallPkg
	confirmStyle := uischema.StylePrimary
	if op.Kind == pendingPkgKindRemove {
		title = m.pkgConfirmRemoveTitle
		text = fmt.Sprintf(m.pkgConfirmRemoveFmt, op.Source)
		confirmLabel = m.btnConfirmRemovePkg
		confirmStyle = uischema.StyleDanger
	}
	return uischema.Node{
		Kind:  uischema.NodeCallout,
		Title: enginekit.SanitizeUILabel(title, title),
		Text:  enginekit.SanitizeUIText(text, op.Source),
		Tone:  uischema.ToneWarning,
		Children: []uischema.Node{{
			Kind:  uischema.NodeRow,
			Align: "end",
			Gap:   8,
			Children: []uischema.Node{
				{
					Kind:     uischema.NodeButton,
					ID:       ActionCancelPackageOp,
					Label:    enginekit.SanitizeUILabel(m.btnCancelPkgOp, ActionCancelPackageOp),
					Style:    uischema.StyleGhost,
					Disabled: running,
				},
				{
					Kind:            uischema.NodeButton,
					ID:              ActionConfirmPackageOp,
					Label:           enginekit.SanitizeUILabel(confirmLabel, ActionConfirmPackageOp),
					Style:           confirmStyle,
					Disabled:        running,
					RequiresGesture: true,
				},
			},
		}},
	}
}

func (p *Plugin) capturePackageSourceInput(values map[string]json.RawMessage) {
	if len(values) == 0 {
		return
	}
	raw, ok := values[ControlPackageSource]
	if !ok {
		return
	}
	var src string
	if json.Unmarshal(raw, &src) == nil {
		p.mu.Lock()
		p.pkgSourceInput = src
		p.mu.Unlock()
	}
}

func (p *Plugin) triggerRefreshPackagesAsync(h *pluginsdk.Host) {
	if p.packages == nil {
		return
	}
	p.mu.Lock()
	if p.packagesLoading {
		p.mu.Unlock()
		return
	}
	p.packagesLoading = true
	p.packagesErr = ""
	p.mu.Unlock()
	p.publishNativeSettings(context.Background(), h)

	go func() {
		defer func() {
			p.mu.Lock()
			p.packagesLoading = false
			mounted := p.settingsMounted
			p.mu.Unlock()
			if mounted {
				p.publishNativeSettings(context.Background(), h)
			}
		}()
		bgCtx, cancel := context.WithTimeout(context.Background(), packageRefreshTimeout)
		defer cancel()
		pkgs, err := p.packages.ListPackages(bgCtx)
		p.mu.Lock()
		if err != nil {
			p.packagesErr = translator.FormatErrorMessage(err)
		} else {
			p.lastPackages = pkgs
			p.packagesLoaded = true
			p.packagesErr = ""
		}
		p.mu.Unlock()
	}()
}

func (p *Plugin) requestInstallPackage(ctx context.Context, h *pluginsdk.Host, values map[string]json.RawMessage) {
	p.capturePackageSourceInput(values)
	p.mu.Lock()
	if p.pkgOpRunning {
		p.pkgFeedbackTone = uischema.ToneWarning
		p.pkgFeedbackMsg = messagesFor(hostLocale(h)).pkgOpBusy
		p.mu.Unlock()
		p.publishNativeSettings(ctx, h)
		return
	}
	raw := p.pkgSourceInput
	p.mu.Unlock()

	norm, err := engine.ValidatePackageSource(raw)
	p.mu.Lock()
	if err != nil {
		p.pkgSourceErr = err.Error()
		p.pendingPkgOp = nil
	} else {
		p.pkgSourceInput = norm
		p.pkgSourceErr = ""
		p.pkgFeedbackMsg = ""
		p.pendingPkgOp = &PendingPackageOp{Kind: pendingPkgKindInstall, Source: norm}
	}
	p.mu.Unlock()
	p.publishNativeSettings(ctx, h)
}

func (p *Plugin) requestRemovePackage(ctx context.Context, h *pluginsdk.Host, actionID string) {
	idxStr := strings.TrimPrefix(actionID, ActionRemovePackagePrefix)
	idx, err := strconv.Atoi(idxStr)
	if err != nil || idx < 0 {
		p.publishNativeSettings(ctx, h)
		return
	}
	p.mu.Lock()
	if p.pkgOpRunning {
		p.pkgFeedbackTone = uischema.ToneWarning
		p.pkgFeedbackMsg = messagesFor(hostLocale(h)).pkgOpBusy
		p.mu.Unlock()
		p.publishNativeSettings(ctx, h)
		return
	}
	if idx < len(p.lastPackages) && p.lastPackages[idx].Scope == "user" {
		p.pendingPkgOp = &PendingPackageOp{
			Kind:   pendingPkgKindRemove,
			Source: p.lastPackages[idx].Source,
		}
		p.pkgFeedbackMsg = ""
		p.pkgSourceErr = ""
	}
	p.mu.Unlock()
	p.publishNativeSettings(ctx, h)
}

func (p *Plugin) cancelPendingPackageOp(ctx context.Context, h *pluginsdk.Host) {
	p.mu.Lock()
	p.pendingPkgOp = nil
	p.mu.Unlock()
	p.publishNativeSettings(ctx, h)
}

func (p *Plugin) confirmPendingPackageOpAsync(h *pluginsdk.Host) {
	if p.packages == nil {
		return
	}
	p.mu.Lock()
	if p.pkgOpRunning {
		p.pkgFeedbackTone = uischema.ToneWarning
		p.pkgFeedbackMsg = messagesFor(hostLocale(h)).pkgOpBusy
		p.mu.Unlock()
		p.publishNativeSettings(context.Background(), h)
		return
	}
	if p.pendingPkgOp == nil || strings.TrimSpace(p.pendingPkgOp.Source) == "" {
		p.mu.Unlock()
		p.publishNativeSettings(context.Background(), h)
		return
	}
	op := *p.pendingPkgOp
	p.pendingPkgOp = nil
	p.pkgOpRunning = true
	p.pkgFeedbackMsg = ""
	p.mu.Unlock()
	p.publishNativeSettings(context.Background(), h)

	go p.executePackageMutation(h, op)
}

func (p *Plugin) triggerUpdatePackagesAsync(h *pluginsdk.Host) {
	if p.packages == nil {
		return
	}
	p.mu.Lock()
	if p.pkgOpRunning {
		p.pkgFeedbackTone = uischema.ToneWarning
		p.pkgFeedbackMsg = messagesFor(hostLocale(h)).pkgOpBusy
		p.mu.Unlock()
		p.publishNativeSettings(context.Background(), h)
		return
	}
	p.pendingPkgOp = nil
	p.pkgOpRunning = true
	p.pkgFeedbackMsg = ""
	p.mu.Unlock()
	p.publishNativeSettings(context.Background(), h)

	go p.executePackageMutation(h, PendingPackageOp{Kind: "update"})
}

func (p *Plugin) executePackageMutation(h *pluginsdk.Host, op PendingPackageOp) {
	bgCtx, cancel := context.WithTimeout(context.Background(), packageMutateTimeout)
	defer cancel()

	var err error
	switch op.Kind {
	case pendingPkgKindInstall:
		_, err = p.packages.InstallPackage(bgCtx, op.Source)
	case pendingPkgKindRemove:
		_, err = p.packages.RemovePackage(bgCtx, op.Source)
	default:
		_, err = p.packages.UpdateExtensions(bgCtx)
	}

	m := messagesFor(hostLocale(h))
	var tone uischema.Tone
	var msg string
	if err != nil {
		tone = uischema.ToneDanger
		errText := translator.FormatErrorMessage(err)
		switch op.Kind {
		case pendingPkgKindInstall:
			msg = fmt.Sprintf(m.pkgInstallFailFmt, op.Source, errText)
		case pendingPkgKindRemove:
			msg = fmt.Sprintf(m.pkgRemoveFailFmt, op.Source, errText)
		default:
			msg = fmt.Sprintf(m.pkgUpdateFailFmt, errText)
		}
	} else {
		tone = uischema.ToneSuccess
		switch op.Kind {
		case pendingPkgKindInstall:
			msg = fmt.Sprintf(m.pkgInstallDoneFmt, op.Source)
		case pendingPkgKindRemove:
			msg = fmt.Sprintf(m.pkgRemoveDoneFmt, op.Source)
		default:
			msg = m.pkgUpdateDone
		}
		// 包变更后立即回收活跃 Pi 会话、清理扩展轻槽位并失效模型/命令目录缓存。
		p.pool.ShutdownAll("packages_updated")
		if p.extUI != nil {
			p.extUI.ClearAll()
		}
		p.discovery.InvalidateAll(bgCtx)
		if h != nil {
			_ = h.NotifyProviderChanged(bgCtx, "packages_updated")
		}
		if refreshed, rerr := p.packages.ListPackages(bgCtx); rerr == nil {
			p.mu.Lock()
			p.lastPackages = refreshed
			p.packagesLoaded = true
			p.packagesErr = ""
			if op.Kind == pendingPkgKindInstall {
				p.pkgSourceInput = ""
			}
			p.mu.Unlock()
		}
	}

	p.mu.Lock()
	p.pkgOpRunning = false
	p.pkgFeedbackTone = tone
	p.pkgFeedbackMsg = msg
	mounted := p.settingsMounted
	p.mu.Unlock()

	if h != nil && msg != "" {
		_ = h.HostAction(bgCtx, uischema.HostAction{
			Kind:    uischema.HostActionNotify,
			Payload: map[string]any{"message": msg, "tone": string(tone)},
		})
	}
	if mounted {
		p.publishNativeSettings(bgCtx, h)
	}
}

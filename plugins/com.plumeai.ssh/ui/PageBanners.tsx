import { Box, Column, For, Row, Spacer, Text, Show } from "mygo/ui"
import { PlumeButton, PlumeCallout, PlumeChatPane, PlumeIcon, PlumeIconButton, PlumeResizer, PlumeSelect } from "mygo/go"
import {
  formatBytes,
  type ConnectErrorState,
  type PendingConnect,
  type SSHCopy,
  type SSHMetrics,
  type SSHSession,
} from "./i18n"
import { PendingTabPill, SessionTabPill } from "./SessionTabPill"
import { terminalThemeSelectOptions, withAlpha, type ThemeTokens } from "./theme"

// TopBarActionButton 为中栏顶栏工具按钮提供轻主题色（accentDim / 轻强调）与默认描边态，保持 Satin 密度一致。
function TopBarActionButton(props: {
  key: string
  icon: string
  text: () => string
  active?: () => boolean
  accentSubtle?: boolean
  disabled?: () => boolean
  th: () => ThemeTokens
  onClick: () => void
}) {
  const isDisabled = () => Boolean(props.disabled?.())
  const isActive = () => !isDisabled() && Boolean(props.active?.())
  const isSubtleAccent = () => !isDisabled() && Boolean(props.accentSubtle) && !isActive()

  return (
    <Row
      key={props.key}
      style={{
        height: 26,
        padding: [0, 9, 0, 9],
        gap: 5,
        align: "center",
        noShrink: true,
        borderWidth: 1,
        radius: () => props.th().radiusBtn,
        cursor: () => (isDisabled() ? "default" : "pointer"),
        opacity: () => (isDisabled() ? 0.45 : 1),
        background: () => {
          const t = props.th()
          if (isActive()) return t.accentDim
          if (isSubtleAccent()) return withAlpha(t.accent, t.dark ? 0.11 : 0.08)
          return "transparent"
        },
        borderColor: () => {
          const t = props.th()
          if (isActive()) return withAlpha(t.accent, t.dark ? 0.44 : 0.34)
          if (isSubtleAccent()) return withAlpha(t.accent, t.dark ? 0.32 : 0.24)
          return t.lineSoft
        },
        hover: () => {
          if (isDisabled()) return {}
          const t = props.th()
          if (isActive()) return { background: withAlpha(t.accent, t.dark ? 0.24 : 0.18) }
          if (isSubtleAccent()) return { background: withAlpha(t.accent, t.dark ? 0.19 : 0.14) }
          return { background: t.cardHover, borderColor: t.line }
        },
        pressed: () => {
          if (isDisabled()) return {}
          const t = props.th()
          if (isActive() || isSubtleAccent()) {
            return { background: withAlpha(t.accent, t.dark ? 0.28 : 0.21) }
          }
          return { background: t.elevated }
        },
      }}
      onClick={() => {
        if (!isDisabled()) props.onClick()
      }}
    >
      <PlumeIcon
        name={props.icon}
        size={13}
        tone={() => (isActive() || isSubtleAccent() ? "accent" : "muted")}
      />
      <Text
        style={{
          fontSize: 12,
          fontWeight: () => (isActive() || isSubtleAccent() ? "medium" : "regular"),
          singleLine: true,
          color: () => {
            const t = props.th()
            if (isActive() || isSubtleAccent()) return t.accent
            return t.inkMuted
          },
        }}
      >
        {() => props.text()}
      </Text>
    </Row>
  )
}

export function PageTopBar(props: {
  sessions: () => SSHSession[]
  pendingConnects: () => PendingConnect[]
  activeSession: () => SSHSession | null
  activePendingId: () => string
  sftpOpen: () => boolean
  chatOpen: () => boolean
  assistantLabel: () => string
  copy: () => SSHCopy
  th: () => ThemeTokens
  onSelectSession: (cid: string) => void
  onCloseSession: (cid: string) => void
  onSelectPending: (attemptId: string) => void
  onCancelPending: (attemptId: string) => void
  onToggleSFTP: () => void
  onAskAI: () => void
  onToggleChat: () => void
}) {
  const viewingPending = () => props.activePendingId() !== ""
  return (
    <Row
      key="ssh-term-topbar"
      style={{
        width: "fill",
        height: 38,
        padding: [0, 10, 0, 10],
        gap: 6,
        align: "center",
        borderWidth: [0, 0, 1, 0],
        borderColor: () => props.th().lineSoft,
        noShrink: true,
      }}
    >
      <Row
        key="ssh-tab-strip"
        style={{
          grow: 1,
          minWidth: 0,
          height: "fill",
          gap: 4,
          align: "center",
          overflow: "scroll-x",
        }}
      >
        <For each={() => props.sessions()} keyFn={(s: SSHSession) => s.connectionId}>
          {(s: SSHSession) => (
            <SessionTabPill
              session={() => props.sessions().find((x) => x.connectionId === s.connectionId) || s}
              active={() => !viewingPending() && props.activeSession()?.connectionId === s.connectionId}
              copy={props.copy}
              th={props.th}
              onSelect={() => props.onSelectSession(s.connectionId)}
              onClose={() => props.onCloseSession(s.connectionId)}
            />
          )}
        </For>
        <For each={() => props.pendingConnects()} keyFn={(p: PendingConnect) => p.attemptId}>
          {(p: PendingConnect) => (
            <PendingTabPill
              pending={() => props.pendingConnects().find((x) => x.attemptId === p.attemptId) || p}
              active={() => props.activePendingId() === p.attemptId}
              copy={props.copy}
              th={props.th}
              onSelect={() => props.onSelectPending(p.attemptId)}
              onCancel={() => props.onCancelPending(p.attemptId)}
            />
          )}
        </For>
      </Row>

      <Row key="ssh-term-actions" style={{ gap: 6, align: "center", noShrink: true }}>
        <TopBarActionButton
          key="ssh-sftp-toggle-btn"
          text={() => props.copy().sftp}
          icon="folder"
          active={props.sftpOpen}
          disabled={() => {
            if (viewingPending()) return true
            const s = props.activeSession()
            return !s || !s.connected
          }}
          th={props.th}
          onClick={() => props.onToggleSFTP()}
        />
        <TopBarActionButton
          key="ssh-ask-ai-btn"
          text={() => props.copy().askAI}
          icon="sparkles"
          accentSubtle
          disabled={() => viewingPending() || props.activeSession() === null}
          th={props.th}
          onClick={() => props.onAskAI()}
        />
        <TopBarActionButton
          key="ssh-assistant-toggle-btn"
          text={() => props.assistantLabel()}
          icon="bot"
          active={props.chatOpen}
          th={props.th}
          onClick={() => props.onToggleChat()}
        />
      </Row>
    </Row>
  )
}

// ConnectErrorBanner 统一承载主舞台建连失败、主机指纹变更（替换指纹并重连）与常规重试恢复条。
export function ConnectErrorBanner(props: {
  error: () => ConnectErrorState | null
  copy: () => SSHCopy
  onCopy: (text: string) => void
  onRetry: (hostId: string) => void
  onReplaceKey: (err: ConnectErrorState) => void
  onDismiss: () => void
}) {
  const fullText = () => {
    const e = props.error()
    if (!e) return ""
    if (e.hostKeyMismatch && e.fingerprint) {
      const exp = e.expectedFingerprint ? ` (expected ${e.expectedFingerprint})` : ""
      return `${e.message} [${e.keyType || "hostkey"} ${e.fingerprint}${exp}]`
    }
    return e.message
  }

  return (
    <Show when={() => props.error() !== null}>
      <Box key="ssh-connect-err-wrap" style={{ width: "fill", padding: [6, 10, 6, 10], noShrink: true }}>
        <PlumeCallout
          tone="danger"
          icon={() => (props.error()?.hostKeyMismatch ? "shield-alert" : "triangle-alert")}
          text={() => fullText()}
        >
          <Row style={{ width: "fill", justify: "end", align: "center", gap: 6 }}>
            <Show when={() => Boolean(props.error()?.hostKeyMismatch && props.error()?.addr && props.error()?.fingerprint)}>
              <PlumeButton
                key="ssh-err-replace-key"
                text={() => props.copy().replaceKeyReconnect}
                icon="shield-check"
                tone="danger-outline"
                size="xs"
                onClick={() => {
                  const e = props.error()
                  if (e) props.onReplaceKey(e)
                }}
              />
            </Show>
            <Show when={() => Boolean(props.error()?.hostId)}>
              <PlumeButton
                key="ssh-err-retry"
                text={() => props.copy().retry}
                icon="refresh-cw"
                tone="outline"
                size="xs"
                onClick={() => {
                  const hid = props.error()?.hostId
                  if (hid) props.onRetry(hid)
                }}
              />
            </Show>
            <PlumeIconButton
              key="ssh-err-copy"
              icon="copy"
              label={() => props.copy().copy}
              tooltip={() => props.copy().copy}
              size={22}
              iconSize={12}
              onClick={() => props.onCopy(fullText())}
            />
            <PlumeIconButton
              key="ssh-err-dismiss"
              icon="x"
              label={() => props.copy().close}
              tooltip={() => props.copy().close}
              size={22}
              iconSize={12}
              onClick={() => props.onDismiss()}
            />
          </Row>
        </PlumeCallout>
      </Box>
    </Show>
  )
}

export function InfoNoticeBanner(props: {
  message: () => string
  copy: () => SSHCopy
  onDismiss: () => void
}) {
  return (
    <Show when={() => props.message() !== ""}>
      <Box key="ssh-info-wrap" style={{ width: "fill", padding: [4, 10, 4, 10], noShrink: true }}>
        <PlumeCallout tone="info" icon="check" text={() => props.message()}>
          <Row style={{ width: "fill", justify: "end" }}>
            <PlumeIconButton
              icon="x"
              label={() => props.copy().close}
              size={20}
              iconSize={11}
              onClick={() => props.onDismiss()}
            />
          </Row>
        </PlumeCallout>
      </Box>
    </Show>
  )
}

export function MetricsBar(props: {
  session: () => SSHSession | null
  metrics: () => SSHMetrics | null
  paused: () => boolean
  locale: () => string
  terminalTheme: () => string
  copy: () => SSHCopy
  th: () => ThemeTokens
  onChangeTerminalTheme: (id: string) => void
  onCopyTail: () => void
}) {
  const pctColor = (pct: number) => {
    const t = props.th()
    if (pct >= 85) return t.danger
    if (pct >= 65) return t.warning
    return t.inkMuted
  }

  return (
    <Row
      key="ssh-metrics-bar"
      style={{
        width: "fill",
        height: 28,
        noShrink: true,
        padding: [0, 12, 0, 12],
        gap: 10,
        align: "center",
        borderWidth: [0, 0, 1, 0],
        background: () => withAlpha(props.th().accent, props.th().dark ? 0.085 : 0.055),
        borderColor: () => withAlpha(props.th().accent, props.th().dark ? 0.24 : 0.18),
      }}
    >
      <Row style={{ gap: 5, align: "center", minWidth: 0 }}>
        <PlumeIcon
          name={() => (props.session()?.connected ? "server" : "circle-alert")}
          size={11.5}
          tone={() => (props.session()?.connected ? "accent" : "danger")}
        />
        <Text
          style={{
            fontSize: 11,
            fontWeight: "medium",
            singleLine: true,
            minWidth: 0,
            color: () => (props.session()?.connected ? props.th().accent : props.th().danger),
          }}
        >
          {() => {
            const s = props.session()
            return s ? `${s.user}@${s.addr}` : ""
          }}
        </Text>
      </Row>

      <Show when={() => props.paused()}>
        <Box
          style={{
            padding: [1, 6, 1, 6],
            radius: 4,
            background: () => withAlpha(props.th().accent, props.th().dark ? 0.14 : 0.09),
          }}
        >
          <Text style={{ fontSize: 10.5, singleLine: true, color: () => props.th().inkMuted }}>
            {() => props.copy().metricsPaused}
          </Text>
        </Box>
      </Show>

      <Show when={() => !props.paused()}>
        <Row key="ssh-metrics-values" style={{ gap: 12, align: "center" }}>
          <Text
            style={{
              fontSize: 11,
              singleLine: true,
              color: () => {
                const m = props.metrics()
                return m ? pctColor(m.cpuPercent) : props.th().inkMuted
              },
            }}
          >
            {() => {
              const m = props.metrics()
              return m ? `CPU ${m.cpuPercent.toFixed(1)}%` : "CPU --"
            }}
          </Text>
          <Text
            style={{
              fontSize: 11,
              singleLine: true,
              color: () => {
                const m = props.metrics()
                if (!m || m.memTotalBytes <= 0) return props.th().inkMuted
                return pctColor((m.memUsedBytes / m.memTotalBytes) * 100)
              },
            }}
          >
            {() => {
              const m = props.metrics()
              return m && m.memTotalBytes > 0
                ? `MEM ${formatBytes(m.memUsedBytes)}/${formatBytes(m.memTotalBytes)}`
                : "MEM --"
            }}
          </Text>
          <Text
            style={{
              fontSize: 11,
              singleLine: true,
              color: () => {
                const m = props.metrics()
                if (!m || m.diskTotalBytes <= 0) return props.th().inkMuted
                return pctColor((m.diskUsedBytes / m.diskTotalBytes) * 100)
              },
            }}
          >
            {() => {
              const m = props.metrics()
              return m && m.diskTotalBytes > 0
                ? `DISK ${formatBytes(m.diskUsedBytes)}/${formatBytes(m.diskTotalBytes)}`
                : "DISK --"
            }}
          </Text>
          <Text style={{ fontSize: 11, singleLine: true, color: () => props.th().inkMuted }}>
            {() => {
              const m = props.metrics()
              return m
                ? `NET ↓${formatBytes(Math.max(0, m.netRxBps))}/s ↑${formatBytes(Math.max(0, m.netTxBps))}/s`
                : "NET --"
            }}
          </Text>
        </Row>
      </Show>

      <Spacer />
      <PlumeSelect
        key="ssh-term-theme-select"
        label={() => props.copy().settingsTermTheme}
        value={() => props.terminalTheme()}
        options={() => terminalThemeSelectOptions(props.locale())}
        width={114}
        menuWidth={146}
        height={20}
        onChange={(v: string) => props.onChangeTerminalTheme(v)}
      />
      <PlumeIconButton
        key="ssh-copy-tail-btn"
        icon="copy"
        tone="active-accent"
        label={() => props.copy().copyTail}
        tooltip={() => props.copy().copyTail}
        size={20}
        iconSize={11.5}
        onClick={() => props.onCopyTail()}
      />
    </Row>
  )
}

export function DisconnectedBar(props: {
  session: () => SSHSession | null
  copy: () => SSHCopy
  th: () => ThemeTokens
  onReconnect: (sess: SSHSession) => void
}) {
  return (
    <Show when={() => props.session() !== null && !props.session()!.connected}>
      <Column key="ssh-disconn-wrap" style={{ width: "fill", noShrink: true }}>
        <Row
          key="ssh-disconn-bar"
          style={{
            noShrink: true,
            width: "fill",
            padding: [6, 12, 6, 12],
            gap: 8,
            align: "center",
            borderWidth: [1, 0, 0, 0],
            borderColor: () => props.th().lineSoft,
            background: () => props.th().card,
          }}
        >
          <Text
            style={{
              fontSize: 11.5,
              grow: 1,
              minWidth: 0,
              singleLine: true,
              ellipsis: true,
              color: () => props.th().danger,
            }}
          >
            {() => {
              const s = props.session()
              if (!s) return props.copy().disconnectedLabel
              const tail =
                typeof s.exitCode === "number" && s.exitCode !== 0
                  ? props.copy().disconnectedCode(s.exitCode)
                  : props.copy().disconnectedLabel
              return `${s.user}@${s.addr} · ${tail}`
            }}
          </Text>
          <PlumeButton
            key="ssh-reconnect-btn"
            text={() => props.copy().reconnect}
            icon="refresh-cw"
            tone="accent"
            size="xs"
            onClick={() => {
              const s = props.session()
              if (s) props.onReconnect(s)
            }}
          />
        </Row>
      </Column>
    </Show>
  )
}

export function AssistantSidebarPane(props: {
  open: () => boolean
  sessionId: () => string
  width: () => number
  defaultWidth: () => number
  copy: () => SSHCopy
  th: () => ThemeTokens
  onWidthChange: (w: number) => void
  onWidthCommit: (w: number) => void
  onClose: () => void
}) {
  return (
    <Show when={() => props.open()}>
      <Column
        key="ssh-right-col"
        style={{
          width: () => props.width(),
          minWidth: 260,
          maxWidth: "65%",
          height: "fill",
          noShrink: true,
          borderWidth: [0, 0, 0, 1],
          borderColor: () => props.th().lineSoft,
          background: () => props.th().shell,
          overflow: "clip",
        }}
      >
        <PlumeResizer
          key="ssh-assistant-resizer"
          axis="horizontal"
          edge="left"
          invert
          value={() => props.width()}
          min={260}
          max={720}
          defaultSize={() => props.defaultWidth()}
          label={() => props.copy().resizeAssistant}
          onChange={props.onWidthChange}
          onCommit={props.onWidthCommit}
        />
        <Row
          key="ssh-assistant-hdr"
          style={{
            width: "fill",
            height: 38,
            padding: [0, 12, 0, 12],
            gap: 8,
            align: "center",
            borderWidth: [0, 0, 1, 0],
            borderColor: () => props.th().lineSoft,
            noShrink: true,
          }}
        >
          <PlumeIcon name="bot" size={15} tone="accent" />
          <Text
            style={{
              fontSize: 12.5,
              fontWeight: "semibold",
              grow: 1,
              minWidth: 0,
              singleLine: true,
              ellipsis: true,
              color: () => props.th().ink,
            }}
          >
            {() => props.copy().assistantTitle}
          </Text>
          <PlumeIconButton
            key="ssh-assistant-close"
            icon="x"
            label={() => props.copy().assistant}
            tooltip={() => props.copy().close}
            size={24}
            iconSize={13}
            onClick={() => props.onClose()}
          />
        </Row>

        <PlumeChatPane
          key="ssh-ops-chat"
          paneId="ssh-ops"
          sessionId={props.sessionId}
          title={() => props.copy().assistantTitle}
          hidePermission
          claimApprovals
          style={{ width: "fill", grow: 1, minHeight: 0 }}
        />
      </Column>
    </Show>
  )
}


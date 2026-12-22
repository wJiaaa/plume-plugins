import { Box, Column, ProgressBar, Row, Spinner, Text, createSignal, onCleanup } from "mygo/ui"
import { PlumeButton, PlumeIcon } from "mygo/go"
import type { PendingConnect, SSHCopy } from "./i18n"
import { withAlpha, type ThemeTokens } from "./theme"

// syncPendingList 统一合并后端下发的在途连接列表或增量追加/移除指定尝试。
export function syncPendingList(
  cur: PendingConnect[],
  incoming?: PendingConnect[],
  addAttempt?: PendingConnect | null,
  removeAttemptId?: string,
): PendingConnect[] {
  if (Array.isArray(incoming)) {
    return incoming.slice()
  }
  let next = cur
  if (removeAttemptId) {
    next = next.filter((p) => p.attemptId !== removeAttemptId)
  }
  if (addAttempt && addAttempt.attemptId) {
    const exists = next.some((p) => p.attemptId === addAttempt.attemptId)
    next = exists
      ? next.map((p) => (p.attemptId === addAttempt.attemptId ? addAttempt : p))
      : [...next, addAttempt]
  }
  return next
}

// ConnectingStage 在主舞台居中呈现类似 Termius 的连接中进度卡片（主机信息 + 双向端点进度条 + 取消按钮）。
export function ConnectingStage(props: {
  pending: () => PendingConnect | null
  copy: () => SSHCopy
  th: () => ThemeTokens
  onCancel: (attemptId: string) => void
}) {
  const [nowMs, setNowMs] = createSignal(Date.now())
  const timer = setInterval(() => {
    setNowMs(Date.now())
  }, 1000)
  onCleanup(() => {
    clearInterval(timer)
  })

  const elapsedSec = () => {
    const p = props.pending()
    if (!p || !p.startedAt) return 0
    return Math.max(0, Math.floor((nowMs() - p.startedAt) / 1000))
  }

  return (
    <Box
      key="ssh-connecting-stage"
      style={{
        grow: 1,
        minHeight: 0,
        width: "fill",
        align: "center",
        justify: "center",
        padding: 24,
      }}
    >
      <Column
        key="ssh-connecting-card"
        style={{
          width: 420,
          maxWidth: "100%",
          gap: 18,
          padding: 22,
          radius: () => props.th().radiusCard,
          background: () => props.th().card,
          borderWidth: 1,
          borderColor: () => props.th().lineSoft,
        }}
      >
        <Row style={{ width: "fill", align: "center", gap: 12 }}>
          <Box
            style={{
              width: 38,
              height: 38,
              radius: 10,
              noShrink: true,
              align: "center",
              justify: "center",
              background: () => withAlpha(props.th().accent, props.th().dark ? 0.16 : 0.10),
              borderWidth: 1,
              borderColor: () => withAlpha(props.th().accent, props.th().dark ? 0.34 : 0.24),
            }}
          >
            <PlumeIcon name="server" size={18} tone="accent" />
          </Box>
          <Column style={{ grow: 1, minWidth: 0, gap: 2 }}>
            <Text
              style={{
                fontSize: 14.5,
                fontWeight: "semibold",
                singleLine: true,
                minWidth: 0,
                ellipsis: true,
                color: () => props.th().ink,
              }}
            >
              {() => {
                const p = props.pending()
                return p ? p.hostName || p.addr : ""
              }}
            </Text>
            <Text
              style={{
                fontSize: 12,
                singleLine: true,
                minWidth: 0,
                ellipsis: true,
                color: () => props.th().inkMuted,
              }}
            >
              {() => {
                const p = props.pending()
                return p ? `SSH ${p.user}@${p.addr}` : ""
              }}
            </Text>
          </Column>
        </Row>

        <Row style={{ width: "fill", align: "center", gap: 10 }}>
          <Box
            style={{
              width: 28,
              height: 28,
              radius: 14,
              noShrink: true,
              align: "center",
              justify: "center",
              background: () => props.th().accentDim,
              borderWidth: 1,
              borderColor: () => withAlpha(props.th().accent, props.th().dark ? 0.42 : 0.30),
            }}
          >
            <Spinner style={{ width: 14, height: 14, color: () => props.th().accent }} />
          </Box>

          <ProgressBar
            value={-1}
            style={{
              grow: 1,
              height: 4,
              radius: 2,
              background: () => withAlpha(props.th().accent, props.th().dark ? 0.20 : 0.14),
              color: () => props.th().accent,
            }}
          />

          <Box
            style={{
              width: 28,
              height: 28,
              radius: 14,
              noShrink: true,
              align: "center",
              justify: "center",
              background: () => props.th().elevated,
              borderWidth: 1,
              borderColor: () => props.th().line,
            }}
          >
            <PlumeIcon name="terminal" size={13} tone="muted" />
          </Box>
        </Row>

        <Row style={{ width: "fill", align: "center", gap: 10 }}>
          <Text
            style={{
              fontSize: 12,
              grow: 1,
              minWidth: 0,
              singleLine: true,
              ellipsis: true,
              color: () => props.th().inkMuted,
            }}
          >
            {() => {
              const sec = elapsedSec()
              return sec >= 2 ? `${props.copy().connectingHint} (${sec}s)` : props.copy().connectingHint
            }}
          </Text>
          <PlumeButton
            key="ssh-connecting-cancel-btn"
            text={() => props.copy().cancelConnect}
            icon="x"
            tone="outline"
            size="sm"
            onClick={() => {
              const p = props.pending()
              if (p) props.onCancel(p.attemptId)
            }}
          />
        </Row>
      </Column>
    </Box>
  )
}

import { Row, Spinner, Text } from "mygo/ui"
import { PlumeIcon, PlumeIconButton } from "mygo/go"
import type { copyForLocale, PendingConnect, SSHSession } from "./i18n"
import { withAlpha, type ThemeTokens } from "./theme"

export function SessionTabPill(props: {
  session: () => SSHSession
  active: () => boolean
  copy: () => ReturnType<typeof copyForLocale>
  th: () => ThemeTokens
  onSelect: () => void
  onClose: () => void
}) {
  return (
    <Row
      key={`ssh-tab-${props.session().connectionId}`}
      style={{
        height: 26,
        padding: [0, 8, 0, 8],
        gap: 6,
        align: "center",
        minWidth: 0,
        noShrink: true,
        radius: 6,
        cursor: "pointer",
        background: () => (props.active() ? props.th().accentDim : "transparent"),
        borderWidth: () => (props.active() ? 1 : 0),
        borderColor: () => withAlpha(props.th().accent, props.th().dark ? 0.44 : 0.34),
        hover: () => ({
          background: props.active()
            ? withAlpha(props.th().accent, props.th().dark ? 0.24 : 0.18)
            : props.th().cardHover,
        }),
      }}
      onClick={() => props.onSelect()}
    >
      <PlumeIcon
        name={() => (props.session().connected ? "terminal" : "circle-alert")}
        size={12}
        tone={() => (props.session().connected ? "success" : "danger")}
      />
      <Text
        style={{
          fontSize: 12,
          fontWeight: () => (props.active() ? "semibold" : "regular"),
          singleLine: true,
          color: () => (props.active() ? props.th().ink : props.th().inkMuted),
        }}
      >
        {() => {
          const s = props.session()
          return s.hostName || s.addr || s.connectionId
        }}
      </Text>
      <PlumeIconButton
        key={`ssh-tab-close-${props.session().connectionId}`}
        icon="x"
        label={() => props.copy().disconnect}
        tooltip={() => props.copy().disconnect}
        size={16}
        iconSize={10}
        onClick={() => props.onClose()}
      />
    </Row>
  )
}

export function PendingTabPill(props: {
  pending: () => PendingConnect
  active: () => boolean
  copy: () => ReturnType<typeof copyForLocale>
  th: () => ThemeTokens
  onSelect: () => void
  onCancel: () => void
}) {
  return (
    <Row
      key={`ssh-tab-pending-${props.pending().attemptId}`}
      style={{
        height: 26,
        padding: [0, 8, 0, 8],
        gap: 6,
        align: "center",
        minWidth: 0,
        noShrink: true,
        radius: 6,
        cursor: "pointer",
        background: () => (props.active() ? props.th().accentDim : "transparent"),
        borderWidth: () => (props.active() ? 1 : 0),
        borderColor: () => withAlpha(props.th().accent, props.th().dark ? 0.44 : 0.34),
        hover: () => ({
          background: props.active()
            ? withAlpha(props.th().accent, props.th().dark ? 0.24 : 0.18)
            : props.th().cardHover,
        }),
      }}
      onClick={() => props.onSelect()}
    >
      <Spinner style={{ width: 12, height: 12, color: () => props.th().accent }} />
      <Text
        style={{
          fontSize: 12,
          fontWeight: () => (props.active() ? "semibold" : "regular"),
          singleLine: true,
          color: () => (props.active() ? props.th().ink : props.th().inkMuted),
        }}
      >
        {() => {
          const p = props.pending()
          return p.hostName || p.addr
        }}
      </Text>
      <PlumeIconButton
        key={`ssh-tab-cancel-${props.pending().attemptId}`}
        icon="x"
        label={() => props.copy().cancelConnect}
        tooltip={() => props.copy().cancelConnect}
        size={16}
        iconSize={10}
        onClick={() => props.onCancel()}
      />
    </Row>
  )
}

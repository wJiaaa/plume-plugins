import { Column, Row, Box, Spinner, Text, Spacer, Show, createSignal } from "mygo/ui"
import { PlumeContextMenu, PlumeIcon, PlumeIconButton } from "mygo/go"
import type { copyForLocale, SSHHostView } from "./i18n"
import { formatEndpoint, inkTint, type ThemeTokens } from "./theme"

const SEC_PINNED = "__pinned__"
const SEC_UNGROUPED = "__ungrouped__"
const SEC_SEARCH = "__search__"

export interface HostSection {
  key: string
  title: string
  groupToAdd: string
  collapsible: boolean
  hosts: SSHHostView[]
}

export function filterAndSortHosts(hosts: SSHHostView[], pinnedIds: string[], rawQuery: string): SSHHostView[] {
  const q = rawQuery.trim().toLowerCase()
  const pinned = new Set(pinnedIds)
  const list = hosts.filter((h) => {
    if (!q) return true
    if (
      h.name.toLowerCase().includes(q) ||
      h.address.toLowerCase().includes(q) ||
      h.user.toLowerCase().includes(q) ||
      (h.group || "").toLowerCase().includes(q) ||
      (h.notes || "").toLowerCase().includes(q)
    ) {
      return true
    }
    return Array.isArray(h.tags) && h.tags.some((tag) => tag.toLowerCase().includes(q))
  })
  return list.slice().sort((a, b) => {
    const pa = pinned.has(a.id) ? 1 : 0
    const pb = pinned.has(b.id) ? 1 : 0
    if (pa !== pb) return pb - pa
    const la = a.lastConnectedAt || 0
    const lb = b.lastConnectedAt || 0
    if (la !== lb) return lb - la
    return a.name.toLowerCase().localeCompare(b.name.toLowerCase())
  })
}

export function buildHostSections(
  list: SSHHostView[],
  pinnedIds: string[],
  rawQuery: string,
  copy: ReturnType<typeof copyForLocale>,
): HostSection[] {
  if (list.length === 0) return []
  if (rawQuery.trim() !== "") {
    return [
      {
        key: SEC_SEARCH,
        title: `${copy.hostsTitle} (${list.length})`,
        groupToAdd: "",
        collapsible: false,
        hosts: list,
      },
    ]
  }
  const pinnedSet = new Set(pinnedIds)
  const pinned: SSHHostView[] = []
  const ungrouped: SSHHostView[] = []
  const byGroup = new Map<string, SSHHostView[]>()
  const groupOrder: string[] = []
  for (const h of list) {
    if (pinnedSet.has(h.id)) {
      pinned.push(h)
      continue
    }
    const g = (h.group || "").trim()
    if (!g) {
      ungrouped.push(h)
      continue
    }
    if (!byGroup.has(g)) {
      groupOrder.push(g)
      byGroup.set(g, [])
    }
    byGroup.get(g)!.push(h)
  }
  const out: HostSection[] = []
  if (pinned.length > 0) {
    out.push({ key: SEC_PINNED, title: copy.pinned, groupToAdd: "", collapsible: true, hosts: pinned })
  }
  for (const g of groupOrder) {
    out.push({ key: `grp-${g}`, title: g, groupToAdd: g, collapsible: true, hosts: byGroup.get(g) || [] })
  }
  if (ungrouped.length > 0) {
    out.push({
      key: SEC_UNGROUPED,
      title: groupOrder.length > 0 ? copy.ungrouped : copy.hostsTitle,
      groupToAdd: "",
      collapsible: true,
      hosts: ungrouped,
    })
  }
  return out
}

function formatHostTooltip(h: SSHHostView): string {
  let tip = `${h.user}@${formatEndpoint(h.address, h.port)}`
  if (h.group) tip += ` · ${h.group}`
  if (Array.isArray(h.tags) && h.tags.length > 0) tip += ` [${h.tags.join(", ")}]`
  if (h.notes) tip += `\n${h.notes}`
  return tip
}

export function SidebarOpsButton(props: {
  key?: string
  icon: string
  label: () => string
  th: () => ThemeTokens
  onClick: () => void
}) {
  return (
    <Row
      key={props.key}
      style={{
        grow: 1,
        minWidth: 0,
        height: 28,
        padding: [0, 6, 0, 6],
        gap: 5,
        align: "center",
        justify: "center",
        cursor: "pointer",
        radius: () => props.th().radiusBtn,
        background: () => inkTint(props.th(), 0.025, 0.065),
        hover: () => ({ background: props.th().cardHover }),
        pressed: () => ({ background: props.th().elevated }),
      }}
      onClick={props.onClick}
    >
      <PlumeIcon name={props.icon} size={13.5} tone="muted" />
      <Text
        style={{
          fontSize: 12,
          fontWeight: "regular",
          singleLine: true,
          minWidth: 0,
          ellipsis: true,
          color: () => props.th().inkMuted,
        }}
      >
        {() => props.label()}
      </Text>
    </Row>
  )
}

export function SectionHeader(props: {
  sec: HostSection
  open: () => boolean
  liveCount: () => number
  totalCount: () => number
  copy: () => ReturnType<typeof copyForLocale>
  th: () => ThemeTokens
  onToggle: () => void
  onAdd: () => void
}) {
  const [hovered, setHovered] = createSignal(false)
  const canAdd = props.sec.key !== SEC_SEARCH

  return (
    <Box
      key={`ssh-sec-${props.sec.key}`}
      style={{ width: "fill", height: 28 }}
      onHover={(inEl: boolean) => setHovered(inEl)}
    >
      <Row
        style={{
          width: "fill",
          height: 28,
          padding: [0, 8, 0, 8],
          gap: 4,
          align: "center",
          radius: () => props.th().radiusBtn,
          cursor: props.sec.collapsible ? "pointer" : "default",
        }}
        onClick={() => props.onToggle()}
      >
        <Text
          style={{
            fontSize: 13,
            fontWeight: "medium",
            singleLine: true,
            minWidth: 0,
            color: () => (hovered() ? props.th().inkMuted : props.th().inkFaint),
          }}
        >
          {props.sec.title}
        </Text>
        <Show when={props.sec.collapsible}>
          <PlumeIcon
            name={() => (props.open() ? "chevron-down" : "chevron-right")}
            size={12}
            tone={() => (hovered() ? "muted" : "faint")}
          />
        </Show>
        <Spacer />
        <Show when={() => (!hovered() || !canAdd) && (!props.open() || props.liveCount() > 0)}>
          <Text
            style={{
              fontSize: 11.5,
              singleLine: true,
              color: () => (props.liveCount() > 0 ? props.th().ok : props.th().inkFaint),
            }}
          >
            {() => (props.liveCount() > 0 ? `${props.liveCount()}/${props.totalCount()}` : String(props.totalCount()))}
          </Text>
        </Show>
      </Row>

      <Show when={() => canAdd && hovered()}>
        <Row
          style={{
            position: "absolute",
            right: 6,
            top: 0,
            bottom: 0,
            height: 28,
            align: "center",
            gap: 2,
          }}
        >
          <PlumeIconButton
            icon="plus"
            label={() => props.copy().newHost}
            tooltip={() => props.copy().newHost}
            size={22}
            iconSize={13}
            onClick={() => props.onAdd()}
          />
        </Row>
      </Show>
    </Box>
  )
}

// HostRow 1:1 对齐原版主机行：右键/Shift+F10 上下文菜单、完整分组/标签/备注 Tooltip、悬停三键快捷操作。
export function HostRow(props: {
  host: () => SSHHostView
  connected: () => boolean
  connecting: () => boolean
  active: () => boolean
  pinned: () => boolean
  copy: () => ReturnType<typeof copyForLocale>
  th: () => ThemeTokens
  onClick: () => void
  onNewConn: () => void
  onTogglePin: () => void
  onEdit: () => void
  onDelete: () => void
}) {
  const [hovered, setHovered] = createSignal(false)

  const rowBg = () => {
    const t = props.th()
    const act = props.active()
    const hov = hovered()
    if (act && hov) return inkTint(t, 0.085, 0.14)
    if (act) return inkTint(t, 0.06, 0.11)
    if (hov) return t.cardHover
    return "transparent"
  }

  const subLine = () => {
    const h = props.host()
    const base = `${h.user}@${formatEndpoint(h.address, h.port)}`
    if (!hovered() && Array.isArray(h.tags) && h.tags.length > 0 && h.tags[0]) {
      return `${base} · ${h.tags[0]}`
    }
    return base
  }

  const contextMenuItems = () => {
    const c = props.copy()
    const conn = props.connected()
    const pin = props.pinned()
    const items: any[] = []
    if (!props.connecting()) {
      items.push({ id: "connect", title: conn ? c.newConnection : c.connect, icon: "terminal" })
    }
    items.push(
      { id: "edit", title: c.editHost, icon: "pencil" },
      { id: "pin", title: pin ? c.unfavorite : c.favorite, icon: pin ? "star-filled" : "star" },
      { separator: true },
      { id: "delete", title: c.deleteHost, icon: "trash-2", danger: true },
    )
    return JSON.stringify(items)
  }

  const handleContextSelect = (id: string) => {
    switch (id) {
      case "connect":
        if (props.connecting()) return
        if (props.connected()) {
          props.onNewConn()
        } else {
          props.onClick()
        }
        break
      case "edit":
        props.onEdit()
        break
      case "pin":
        props.onTogglePin()
        break
      case "delete":
        props.onDelete()
        break
    }
  }

  return (
    <PlumeContextMenu
      key={`ssh-host-ctx-${props.host().id}`}
      label={() => props.host().name}
      items={() => contextMenuItems()}
      onSelect={handleContextSelect}
    >
      <Box
        key={`ssh-host-row-${props.host().id}`}
        style={{
          width: "fill",
          radius: () => props.th().radiusBtn,
          background: () => rowBg(),
          pressed: () => ({ background: props.th().elevated }),
        }}
        onHover={(inEl: boolean) => setHovered(inEl)}
      >
        <Row
          label={() => props.host().name}
          tooltip={() => formatHostTooltip(props.host())}
          focusable
          style={{
            width: "fill",
            padding: () => [6, hovered() ? (props.connecting() ? 54 : 78) : 8, 6, 10],
            gap: 8,
            align: "center",
            cursor: () => (props.connecting() ? "default" : "pointer"),
          }}
          onClick={() => {
            if (!props.connecting()) props.onClick()
          }}
        >
          <Show when={() => props.connecting()}>
            <Spinner style={{ width: 13, height: 13, color: () => props.th().accent }} />
          </Show>
          <Show when={() => !props.connecting()}>
            <PlumeIcon
              name="server"
              size={13}
              tone={() => (props.connected() ? "success" : "faint")}
            />
          </Show>
          <Column style={{ grow: 1, minWidth: 0, gap: 1 }}>
            <Row style={{ width: "fill", gap: 4, align: "center" }}>
              <Text
                style={{
                  fontSize: 13.5,
                  grow: 1,
                  minWidth: 0,
                  singleLine: true,
                  ellipsis: true,
                  fontWeight: () => (props.active() || props.connecting() ? "medium" : "regular"),
                  color: () => props.th().ink,
                }}
              >
                {() => props.host().name}
              </Text>
              <Show when={() => props.pinned() && !hovered()}>
                <PlumeIcon name="star-filled" size={10.5} tone="warning" />
              </Show>
            </Row>
            <Text
              style={{
                fontSize: 11.5,
                singleLine: true,
                minWidth: 0,
                ellipsis: true,
                color: () => (props.connecting() ? props.th().accent : props.th().inkMuted),
              }}
            >
              {() => (props.connecting() ? props.copy().connecting : subLine())}
            </Text>
          </Column>
        </Row>

        <Show when={() => hovered()}>
          <Row
            key={`ssh-host-hover-${props.host().id}`}
            style={{
              position: "absolute",
              right: 6,
              top: 0,
              bottom: 0,
              align: "center",
              gap: 2,
            }}
          >
            <Show when={() => !props.connecting()}>
              <PlumeIconButton
                icon="terminal"
                label={() => (props.connected() ? props.copy().newConnection : props.copy().connect)}
                tooltip={() => (props.connected() ? props.copy().newConnection : props.copy().connect)}
                size={22}
                iconSize={13}
                onClick={() => props.onNewConn()}
              />
            </Show>
            <PlumeIconButton
              icon={() => (props.pinned() ? "star-filled" : "star")}
              active={() => props.pinned()}
              label={() => (props.pinned() ? props.copy().unfavorite : props.copy().favorite)}
              tooltip={() => (props.pinned() ? props.copy().unfavorite : props.copy().favorite)}
              size={22}
              iconSize={13}
              onClick={() => props.onTogglePin()}
            />
            <PlumeIconButton
              icon="pencil"
              label={() => props.copy().editHost}
              tooltip={() => props.copy().editHost}
              size={22}
              iconSize={13}
              onClick={() => props.onEdit()}
            />
          </Row>
        </Show>
      </Box>
    </PlumeContextMenu>
  )
}

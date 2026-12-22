import { Column, Row, Text, Show, For } from "mygo/ui"
import { PlumeButton, PlumeIconButton, PlumeIcon, PlumeBadge, PlumeTextField } from "mygo/go"
import { formatBytes, type SFTPEntry, type SSHCopy, type SSHTransfer } from "./i18n"
import type { ThemeTokens } from "./theme"

const POINTER_PRESS = 1

function lastSegment(raw: string): string {
  const s = (raw || "").replace(/[\\/]+$/, "")
  const idx = Math.max(s.lastIndexOf("/"), s.lastIndexOf("\\"))
  return idx >= 0 && idx + 1 < s.length ? s.slice(idx + 1) : s
}

function transferBadge(state: string, copy: SSHCopy): { text: string; tone: string } {
  switch (state) {
    case "completed":
      return { text: copy.sftpStatusDone, tone: "success" }
    case "failed":
      return { text: copy.sftpStatusFailed, tone: "danger" }
    case "cancelled":
      return { text: copy.sftpStatusCancelled, tone: "warning" }
    case "running":
      return { text: copy.sftpStatusRunning, tone: "info" }
    default:
      return { text: copy.sftpStatusPending, tone: "info" }
  }
}

// SFTPEntryRow 对齐原版文件行：单击选中（不误进目录）、双击进目录、原位改名支持 Esc 取消。
export function SFTPEntryRow(props: {
  entry: SFTPEntry
  selected: () => boolean
  renaming: () => boolean
  renameVal: () => string
  setRenameVal: (v: string) => void
  copy: () => SSHCopy
  th: () => ThemeTokens
  onSelect: () => void
  onOpenDir: () => void
  onDownload: () => void
  onBeginRename: () => void
  onCommitRename: () => void
  onCancelRename: () => void
  onRequestDelete: () => void
}) {
  return (
    <Row
      key={`ssh-sftp-row-${props.entry.path}`}
      focusable
      style={{
        width: "fill",
        height: 28,
        padding: [0, 8, 0, 8],
        gap: 8,
        align: "center",
        radius: 6,
        cursor: "pointer",
        background: () => (props.selected() ? props.th().accentDim : "transparent"),
        hover: () => ({
          background: props.selected() ? props.th().accentDim : props.th().cardHover,
        }),
      }}
      onClick={() => props.onSelect()}
    >
      <Row
        style={{ grow: 1, minWidth: 0, height: "fill", gap: 8, align: "center" }}
        onPointer={(ev: any) => {
          if (!ev || ev.kind !== POINTER_PRESS || ev.button !== 0) return
          props.onSelect()
          if (ev.clicks === 2 && props.entry.isDir) {
            props.onOpenDir()
          }
        }}
      >
        <PlumeIcon
          name={props.entry.isDir ? "folder-closed" : "file-blank"}
          size={14}
          tone={props.entry.isDir ? "warning" : "muted"}
        />
        <Show when={() => props.renaming()}>
          <Row style={{ grow: 1, minWidth: 0, gap: 4, align: "center" }}>
            <PlumeTextField
              key={`ssh-sftp-ren-in-${props.entry.path}`}
              value={() => props.renameVal()}
              height={22}
              fontSize={12}
              autoFocus
              style={{ grow: 1, minWidth: 0 }}
              onChange={(v: string) => props.setRenameVal(v)}
              onSubmit={() => props.onCommitRename()}
              onEscape={() => props.onCancelRename()}
            />
            <PlumeIconButton icon="check" size={20} iconSize={11} onClick={() => props.onCommitRename()} />
            <PlumeIconButton icon="x" size={20} iconSize={11} onClick={() => props.onCancelRename()} />
          </Row>
        </Show>
        <Show when={() => !props.renaming()}>
          <Text
            style={{
              fontSize: 12.5,
              color: () => props.th().ink,
              grow: 1,
              minWidth: 0,
              singleLine: true,
              ellipsis: true,
            }}
          >
            {props.entry.name}
          </Text>
        </Show>
      </Row>
      <Show when={!props.entry.isDir}>
        <Text style={{ fontSize: 11, color: () => props.th().inkFaint, singleLine: true, noShrink: true }}>
          {formatBytes(props.entry.size)}
        </Text>
        <PlumeIconButton
          icon="download"
          label={() => props.copy().sftpDownload}
          tooltip={() => props.copy().sftpDownload}
          size={20}
          iconSize={12}
          onClick={() => props.onDownload()}
        />
      </Show>
      <PlumeIconButton
        icon="pencil"
        label={() => props.copy().sftpRename}
        tooltip={() => props.copy().sftpRename}
        size={20}
        iconSize={11.5}
        onClick={() => props.onBeginRename()}
      />
      <PlumeIconButton
        icon="trash-2"
        tone="danger"
        label={() => props.copy().sftpDelete}
        tooltip={() => props.copy().sftpDelete}
        size={20}
        iconSize={11.5}
        onClick={() => props.onRequestDelete()}
      />
    </Row>
  )
}

export function SFTPTransferList(props: {
  transfers: () => SSHTransfer[]
  copy: () => SSHCopy
  th: () => ThemeTokens
  onCancel: (transferId: string) => void
}) {
  return (
    <Show when={() => props.transfers().length > 0}>
      <Column
        key="ssh-sftp-transfers"
        style={{
          width: "fill",
          padding: [4, 10, 4, 10],
          gap: 4,
          noShrink: true,
          borderWidth: [1, 0, 0, 0],
          borderColor: () => props.th().lineSoft,
        }}
      >
        <For each={() => props.transfers()} keyFn={(t: SSHTransfer) => t.transferId}>
          {(t: SSHTransfer) => {
            const live = () => props.transfers().find((x) => x.transferId === t.transferId) || t
            const badge = () => transferBadge(live().state, props.copy())
            const summary = () => {
              const cur = live()
              const name = lastSegment(cur.remotePath || cur.localPath || cur.transferId)
              if (cur.state === "failed" && cur.error) return `${name} · ${cur.error}`
              if (cur.totalBytes > 0) {
                const pct = Math.min(100, Math.floor((cur.bytesDone * 100) / cur.totalBytes))
                return `${name} · ${formatBytes(cur.bytesDone)}/${formatBytes(cur.totalBytes)} (${pct}%)`
              }
              return `${name} · ${formatBytes(cur.bytesDone)}`
            }
            return (
              <Row style={{ width: "fill", height: 24, gap: 6, align: "center" }}>
                <PlumeIcon name={t.direction === "upload" ? "cloud-upload" : "download"} size={12} tone="muted" />
                <Text
                  style={{
                    fontSize: 11,
                    grow: 1,
                    minWidth: 0,
                    singleLine: true,
                    ellipsis: true,
                    color: () => (live().state === "failed" ? props.th().danger : props.th().ink),
                  }}
                >
                  {() => summary()}
                </Text>
                <PlumeBadge text={() => badge().text} tone={() => badge().tone} dot={false} />
                <Show when={() => live().state === "running" || live().state === "pending"}>
                  <PlumeButton
                    text={() => props.copy().cancel}
                    icon="x"
                    tone="danger-outline"
                    size="xs"
                    onClick={() => props.onCancel(t.transferId)}
                  />
                </Show>
              </Row>
            )
          }}
        </For>
      </Column>
    </Show>
  )
}

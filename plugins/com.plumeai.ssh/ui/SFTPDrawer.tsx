import { Column, Row, Text, Show, For, createSignal, createMemo, createEffect } from "mygo/ui"
import {
  PlumeHost,
  PlumeButton,
  PlumeIconButton,
  PlumeFileDropZone,
  PlumeKeyScope,
  PlumeResizer,
  PlumeScrollView,
  PlumeTextField,
  PlumeConfirmDialog,
  useSignal,
  onEvent,
} from "mygo/go"
import type { SFTPEntry, SSHCopy, SSHTransfer } from "./i18n"
import { SFTPEntryRow, SFTPTransferList } from "./SFTPRows"
import { defaultTheme, type ThemeTokens } from "./theme"

function parentDir(dir: string): string {
  const s = (dir || "/").replace(/\/+$/, "")
  if (!s || s === "/") return "/"
  const idx = s.lastIndexOf("/")
  return idx <= 0 ? "/" : s.slice(0, idx)
}

function joinRemote(dir: string, name: string): string {
  const base = (dir || "/").replace(/\/+$/, "")
  return `${base || ""}/${name}`
}

// SFTPDrawer 1:1 对齐原版底部可展开 SFTP 抽屉：34px 路径与操作栏 + 切标签自动刷新 + F2/Delete/Esc 快捷键 + 原位建目录/改名 + 整区拖放上传 + 底部传输进度条。
export function SFTPDrawer(props: {
  connectionId: () => string
  transfers: () => SSHTransfer[]
  height: () => number
  defaultHeight: () => number
  onHeightChange: (next: number) => void
  onHeightCommit: (final: number) => void
  copy: () => SSHCopy
  onDirChange?: (dir: string) => void
  onUploadPaths: (paths: string[], remoteDir: string) => Promise<void>
  onOptimisticCancel: (transferId: string) => void
  onClose: () => void
}) {
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const th = () => themeSig() || defaultTheme

  const [dir, setDir] = createSignal("")
  const [entries, setEntries] = createSignal<SFTPEntry[]>([])
  const [selectedPath, setSelectedPath] = createSignal("")
  const [showHidden, setShowHidden] = createSignal(false)
  const [errMsg, setErrMsg] = createSignal("")
  const [loading, setLoading] = createSignal(false)
  const [creatingDir, setCreatingDir] = createSignal(false)
  const [newDirName, setNewDirName] = createSignal("")
  const [renamingPath, setRenamingPath] = createSignal("")
  const [renameVal, setRenameVal] = createSignal("")
  const [deleteTarget, setDeleteTarget] = createSignal<SFTPEntry | null>(null)

  let loadSeq = 0

  const visibleEntries = createMemo(() => {
    const show = showHidden()
    return entries().filter((e) => show || !e.name.startsWith("."))
  })

  const selectedEntry = (): SFTPEntry | null => {
    const path = selectedPath()
    if (!path) return null
    return visibleEntries().find((e) => e.path === path) || null
  }

  const loadDir = async (targetDir: string, overrideCid?: string) => {
    const cid = overrideCid !== undefined ? overrideCid : props.connectionId()
    if (!cid) return
    const seq = ++loadSeq
    setLoading(true)
    setErrMsg("")
    try {
      const res = await PlumeHost.rpc("ssh.sftp.list", {
        connectionId: cid,
        dir: targetDir,
      })
      if (seq !== loadSeq || props.connectionId() !== cid) return
      const nextDir = String(res?.dir || "/")
      setDir(nextDir)
      props.onDirChange?.(nextDir)
      setEntries(Array.isArray(res?.entries) ? res.entries : [])
    } catch (e: any) {
      if (seq !== loadSeq) return
      setErrMsg(String(e?.message ?? e))
    } finally {
      if (seq === loadSeq) setLoading(false)
    }
  }

  // 活跃会话切换时自动重置选中与原位编辑态并重新拉取目标主机主目录。
  let lastConnId = ""
  createEffect(() => {
    const cid = props.connectionId()
    if (!cid || cid === lastConnId) return
    lastConnId = cid
    setDir("")
    setEntries([])
    setSelectedPath("")
    setCreatingDir(false)
    setNewDirName("")
    setRenamingPath("")
    setRenameVal("")
    setDeleteTarget(null)
    setErrMsg("")
    void loadDir("", cid)
  })

  // 异步上传完成或远端目录变更事件自动刷新当前目录。
  onEvent("ssh.transfer", (p: any) => {
    const cid = props.connectionId()
    if (!cid || !p?.sftpRefresh) return
    const evCid = String(p?.connectionId || p?.transfer?.connectionId || "")
    if (evCid === cid) {
      void loadDir(dir() || "")
    }
  })

  onEvent("ssh.sftp_changed", (p: any) => {
    const cid = props.connectionId()
    if (cid && String(p?.connectionId || "") === cid) {
      void loadDir(dir() || "")
    }
  })

  const handleDrawerKey = (keyName: string) => {
    if (keyName === "Escape") {
      if (renamingPath()) {
        setRenamingPath("")
        setRenameVal("")
        return
      }
      if (creatingDir()) {
        setCreatingDir(false)
        setNewDirName("")
      }
      return
    }
    if (creatingDir() || renamingPath() || deleteTarget() !== null) return
    const sel = selectedEntry()
    if (!sel) return
    if (keyName === "F2") {
      setRenamingPath(sel.path)
      setRenameVal(sel.name)
      return
    }
    if (keyName === "Delete" || keyName === "Backspace") {
      setDeleteTarget(sel)
    }
  }

  const handlePickUpload = async () => {
    setErrMsg("")
    try {
      const picked = await PlumeHost.pickFiles({ title: props.copy().sftpUpload, multiple: true })
      if (!picked || picked.status !== "ok" || !picked.paths?.length) return
      await props.onUploadPaths(picked.paths, dir() || "/")
      void loadDir(dir() || "")
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    }
  }

  const handleDownload = async (entry: SFTPEntry) => {
    const cid = props.connectionId()
    if (!cid) return
    setErrMsg("")
    try {
      const picked = await PlumeHost.pickDirectory({ title: props.copy().sftpDownload })
      if (!picked || picked.status !== "ok" || !picked.paths?.length) return
      await PlumeHost.rpc("ssh.sftp.download", {
        connectionId: cid,
        remotePath: entry.path,
        localDir: picked.paths[0],
      })
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    }
  }

  const handleCommitMkdir = async () => {
    const name = newDirName().trim()
    if (!name) return
    setErrMsg("")
    try {
      await PlumeHost.rpc("ssh.sftp.mkdir", {
        connectionId: props.connectionId(),
        remotePath: joinRemote(dir(), name),
      })
      setCreatingDir(false)
      setNewDirName("")
      void loadDir(dir() || "")
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    }
  }

  const handleCommitRename = async (entry: SFTPEntry) => {
    const next = renameVal().trim()
    if (!next || next === entry.name) {
      setRenamingPath("")
      return
    }
    setErrMsg("")
    try {
      await PlumeHost.rpc("ssh.sftp.rename", {
        connectionId: props.connectionId(),
        oldPath: entry.path,
        newPath: joinRemote(dir(), next),
      })
      setRenamingPath("")
      setRenameVal("")
      void loadDir(dir() || "")
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    }
  }

  const handleConfirmDelete = async () => {
    const target = deleteTarget()
    if (!target) return
    setErrMsg("")
    try {
      await PlumeHost.rpc("ssh.sftp.delete", {
        connectionId: props.connectionId(),
        remotePath: target.path,
        isDir: target.isDir,
      })
      setDeleteTarget(null)
      if (selectedPath() === target.path) setSelectedPath("")
      void loadDir(dir() || "")
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    }
  }

  const handleCancelTransfer = async (transferId: string) => {
    props.onOptimisticCancel(transferId)
    try {
      await PlumeHost.rpc("ssh.sftp.cancel", { transferId })
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    }
  }

  return (
    <PlumeFileDropZone
      key="ssh-sftp-drawer"
      wrapOnly
      multiple
      style={{
        width: "fill",
        height: () => props.height(),
        minHeight: 140,
        maxHeight: "65%",
        noShrink: true,
        borderWidth: [1, 0, 0, 0],
        borderColor: () => th().line,
        radius: 0,
        background: () => th().sidebar,
        overflow: "clip",
      }}
      onResult={(res: any) => {
        if (res && res.status === "ok" && Array.isArray(res.paths) && res.paths.length > 0) {
          void props.onUploadPaths(res.paths, dir() || "/").then(() => loadDir(dir() || ""))
        }
      }}
    >
      <PlumeResizer
        key="ssh-sftp-resizer"
        axis="vertical"
        edge="top"
        invert
        value={() => props.height()}
        min={140}
        max={560}
        defaultSize={() => props.defaultHeight()}
        label={() => props.copy().resizeSFTP}
        onChange={props.onHeightChange}
        onCommit={props.onHeightCommit}
      />

      <PlumeKeyScope
        key="ssh-sftp-keys"
        keys="F2,Delete,Backspace,Escape"
        focusable
        style={{ width: "fill", grow: 1, minHeight: 0 }}
        onKey={handleDrawerKey}
      >
        {/* 1. 34px 顶部工具栏 */}
        <Row
          key="ssh-sftp-bar"
          style={{
            width: "fill",
            height: 34,
            noShrink: true,
            padding: [0, 10, 0, 10],
            gap: 6,
            align: "center",
            borderWidth: [0, 0, 1, 0],
            borderColor: () => th().lineSoft,
          }}
        >
          <Text
            style={{
              fontSize: 12,
              fontWeight: "semibold",
              color: () => th().ink,
              singleLine: true,
              noShrink: true,
            }}
          >
            {() => props.copy().sftp}
          </Text>
          <Text
            key="ssh-sftp-cwd"
            style={{
              fontSize: 11,
              color: () => th().inkMuted,
              grow: 1,
              minWidth: 0,
              singleLine: true,
              ellipsis: true,
            }}
          >
            {() => dir() || "/"}
          </Text>
          <PlumeButton
            key="ssh-sftp-home"
            text={() => props.copy().sftpHome}
            tone="ghost"
            size="xs"
            onClick={() => {
              void loadDir("")
            }}
          />
          <PlumeButton
            key="ssh-sftp-up"
            text={() => props.copy().sftpUp}
            tone="ghost"
            size="xs"
            onClick={() => {
              void loadDir(parentDir(dir()))
            }}
          />
          <PlumeButton
            key="ssh-sftp-hidden"
            text={() => props.copy().sftpShowHidden}
            icon={() => (showHidden() ? "eye" : "eye-off")}
            tone={() => (showHidden() ? "soft" : "ghost")}
            size="xs"
            onClick={() => setShowHidden(!showHidden())}
          />
          <PlumeButton
            key="ssh-sftp-mkdir"
            text={() => props.copy().sftpNewFolder}
            icon="folder-plus"
            tone="ghost"
            size="xs"
            onClick={() => {
              setNewDirName("")
              setCreatingDir(true)
            }}
          />
          <PlumeButton
            key="ssh-sftp-refresh"
            text={() => props.copy().refresh}
            icon="refresh-cw"
            tone="ghost"
            size="xs"
            onClick={() => {
              void loadDir(dir() || "")
            }}
          />
          <PlumeButton
            key="ssh-sftp-upload"
            text={() => props.copy().sftpUpload}
            icon="cloud-upload"
            tone="outline"
            size="xs"
            onClick={() => {
              void handlePickUpload()
            }}
          />
          <PlumeIconButton
            key="ssh-sftp-close"
            icon="x"
            label={() => props.copy().close}
            tooltip={() => props.copy().close}
            size={22}
            iconSize={12}
            onClick={() => props.onClose()}
          />
        </Row>

        {/* 原位新建目录条（支持 Esc 取消） */}
        <Show when={() => creatingDir()}>
          <Row
            key="ssh-sftp-mkdir-row"
            style={{
              width: "fill",
              padding: [4, 10, 4, 10],
              gap: 6,
              align: "center",
              noShrink: true,
              borderWidth: [0, 0, 1, 0],
              borderColor: () => th().lineSoft,
            }}
          >
            <PlumeTextField
              key="ssh-sftp-mkdir-in"
              value={() => newDirName()}
              placeholder={() => props.copy().sftpNewFolderPlaceholder}
              height={24}
              fontSize={12}
              autoFocus
              style={{ grow: 1, minWidth: 0 }}
              onChange={(v: string) => setNewDirName(v)}
              onSubmit={() => {
                void handleCommitMkdir()
              }}
              onEscape={() => {
                setCreatingDir(false)
                setNewDirName("")
              }}
            />
            <PlumeButton
              key="ssh-sftp-mkdir-ok"
              text={() => props.copy().create}
              tone="primary"
              size="xs"
              onClick={() => {
                void handleCommitMkdir()
              }}
            />
            <PlumeIconButton
              key="ssh-sftp-mkdir-cancel"
              icon="x"
              label={() => props.copy().cancel}
              size={20}
              iconSize={12}
              onClick={() => {
                setCreatingDir(false)
                setNewDirName("")
              }}
            />
          </Row>
        </Show>

        <Show when={() => errMsg() !== ""}>
          <Text
            key="ssh-sftp-err"
            style={{
              fontSize: 11,
              padding: [4, 10, 4, 10],
              color: () => th().danger,
              noShrink: true,
            }}
          >
            {() => errMsg()}
          </Text>
        </Show>

        {/* 2. 文件列表 */}
        <PlumeScrollView
          key="ssh-sftp-scroll"
          topInset={2}
          bottomInset={2}
          style={{ width: "fill", grow: 1, minHeight: 0 }}
        >
          <Column style={{ width: "fill", padding: [6, 10, 6, 10], gap: 2 }}>
            <Show when={() => !loading() && visibleEntries().length === 0}>
              <Text style={{ fontSize: 11.5, padding: [8, 0, 8, 0], color: () => th().inkFaint }}>
                {() => props.copy().sftpEmpty}
              </Text>
            </Show>
            <For each={visibleEntries} keyFn={(e: SFTPEntry) => e.path}>
              {(entry: SFTPEntry) => (
                <SFTPEntryRow
                  entry={entry}
                  selected={() => selectedPath() === entry.path}
                  renaming={() => renamingPath() === entry.path}
                  renameVal={renameVal}
                  setRenameVal={setRenameVal}
                  copy={props.copy}
                  th={th}
                  onSelect={() => setSelectedPath(entry.path)}
                  onOpenDir={() => {
                    if (entry.isDir) {
                      setSelectedPath("")
                      void loadDir(entry.path)
                    }
                  }}
                  onDownload={() => {
                    void handleDownload(entry)
                  }}
                  onBeginRename={() => {
                    setRenamingPath(entry.path)
                    setRenameVal(entry.name)
                  }}
                  onCommitRename={() => {
                    void handleCommitRename(entry)
                  }}
                  onCancelRename={() => {
                    setRenamingPath("")
                    setRenameVal("")
                  }}
                  onRequestDelete={() => setDeleteTarget(entry)}
                />
              )}
            </For>
          </Column>
        </PlumeScrollView>

        <SFTPTransferList
          transfers={props.transfers}
          copy={props.copy}
          th={th}
          onCancel={(id) => {
            void handleCancelTransfer(id)
          }}
        />
      </PlumeKeyScope>

      <PlumeConfirmDialog
        key="ssh-sftp-delete-confirm"
        open={() => deleteTarget() !== null}
        title={() => props.copy().sftpDelete}
        detail={() => deleteTarget()?.path || ""}
        icon="trash-2"
        width={420}
        cancelLabel={() => props.copy().cancel}
        confirmLabel={() => props.copy().sftpDelete}
        confirmTone="danger"
        onCancel={() => setDeleteTarget(null)}
        onConfirm={() => {
          void handleConfirmDelete()
        }}
      />
    </PlumeFileDropZone>
  )
}

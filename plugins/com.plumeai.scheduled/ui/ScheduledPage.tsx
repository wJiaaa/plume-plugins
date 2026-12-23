import {
  Column,
  Row,
  Text,
  Show,
  For,
  createSignal,
  createMemo,
  createEffect,
} from "mygo/ui"
import {
  PlumeHost,
  PlumeIconButton,
  PlumeCallout,
  PlumeScrollView,
  useSignal,
  onEvent,
} from "mygo/go"
import {
  copyForLocale,
  type ScheduledSnapshot,
  type ScheduledTaskView,
} from "./i18n"
import { TaskCard } from "./TaskCard"
import { DeleteDialog } from "./DeleteDialog"

const emptySnapshot: ScheduledSnapshot = {
  locale: "zh-Hans",
  tasks: [],
}

// 定时任务原生 TSX 独立管理页：与旧版声明式页保持克制极简层级（顶栏标题+新建 → 错误横幅 → 空态或任务卡片列表 + 删除确认浮层）。
export default function ScheduledPage() {
  const [hostLocale] = useSignal<string>("locale")
  const [surfaceVisible] = useSignal<boolean>("surfaceVisible")
  const [snap, setSnap] = createSignal<ScheduledSnapshot>(emptySnapshot)
  const [taskIds, setTaskIds] = createSignal<string[]>([])
  const [loaded, setLoaded] = createSignal(false)
  const [creating, setCreating] = createSignal(false)
  const [runningId, setRunningId] = createSignal<string | null>(null)
  const [deleting, setDeleting] = createSignal(false)
  const [localErr, setLocalErr] = createSignal("")
  const [pendingDeleteId, setPendingDeleteId] = createSignal<string | null>(null)

  const copy = createMemo(() => copyForLocale(hostLocale() || snap().locale))

  // 仅当任务 ID 列表增删或重排时才更新 taskIds，避免单卡属性变更触发 <For> 重建卡片而打断 Segmented/Switch 动效与焦点。
  const syncTaskIds = (tasks: ScheduledTaskView[]) => {
    const nextIds = tasks.map((t) => t.id)
    const curIds = taskIds()
    if (curIds.length === nextIds.length) {
      let same = true
      for (let i = 0; i < curIds.length; i++) {
        if (curIds[i] !== nextIds[i]) {
          same = false
          break
        }
      }
      if (same) return
    }
    setTaskIds(nextIds)
  }

  const applySnapshot = (raw: any) => {
    if (raw && typeof raw === "object" && Array.isArray(raw.tasks)) {
      const next = raw as ScheduledSnapshot
      setSnap(next)
      syncTaskIds(next.tasks)
      setLoaded(true)
    }
  }

  onEvent("scheduled.updated", (payload: any) => {
    applySnapshot(payload)
  })

  const loadState = async () => {
    try {
      const next = await PlumeHost.rpc("scheduled.state", {})
      applySnapshot(next)
      setLocalErr("")
    } catch (e: any) {
      setLocalErr(String(e?.message ?? e))
      setLoaded(true)
    }
  }

  setTimeout(() => {
    void loadState()
  }, 0)

  // 保活页从隐藏切回可见时触发一次对账并清除离页期间产生的未读完成红点与通知。
  let prevVisible = surfaceVisible()
  createEffect(() => {
    const vis = surfaceVisible()
    const was = prevVisible
    prevVisible = vis
    if (vis && !was) {
      void loadState()
    }
  })

  const taskById = (id: string): ScheduledTaskView | undefined => {
    const list = snap().tasks || []
    for (let i = 0; i < list.length; i++) {
      if (list[i].id === id) return list[i]
    }
    return undefined
  }

  const deleteTarget = createMemo<ScheduledTaskView | null>(() => {
    const id = pendingDeleteId()
    if (!id) return null
    return taskById(id) || null
  })

  const activeError = () => {
    const err = localErr().trim()
    if (err) return err
    return (snap().pageError || "").trim()
  }

  const handleCreate = async () => {
    if (creating()) return
    setCreating(true)
    setLocalErr("")
    try {
      const res = await PlumeHost.rpc("scheduled.create", {})
      if (res && res.snapshot) {
        applySnapshot(res.snapshot)
      }
    } catch (e: any) {
      setLocalErr(String(e?.message ?? e))
    } finally {
      setCreating(false)
    }
  }

  const handleUpdate = async (id: string, patch: Record<string, any>): Promise<string | null> => {
    setLocalErr("")
    try {
      const next = await PlumeHost.rpc("scheduled.update", { id, ...patch })
      applySnapshot(next)
      return null
    } catch (e: any) {
      return String(e?.message ?? e)
    }
  }

  const handleRunNow = async (id: string) => {
    if (runningId() === id) return
    setRunningId(id)
    setLocalErr("")
    try {
      const res = await PlumeHost.rpc("scheduled.runNow", { id })
      if (res && res.snapshot) {
        applySnapshot(res.snapshot)
      }
    } catch (e: any) {
      setLocalErr(String(e?.message ?? e))
    } finally {
      if (runningId() === id) setRunningId(null)
    }
  }

  const handleOpenSession = async (id: string) => {
    setLocalErr("")
    try {
      const res = await PlumeHost.rpcWithGesture("scheduled.openSession", { id })
      if (res && res.snapshot) {
        applySnapshot(res.snapshot)
      }
    } catch (e: any) {
      setLocalErr(String(e?.message ?? e))
    }
  }

  const handleConfirmDelete = async () => {
    const id = pendingDeleteId()
    if (!id || deleting()) return
    setDeleting(true)
    setLocalErr("")
    try {
      const next = await PlumeHost.rpc("scheduled.delete", { id })
      applySnapshot(next)
      setPendingDeleteId(null)
    } catch (e: any) {
      setLocalErr(String(e?.message ?? e))
    } finally {
      setDeleting(false)
    }
  }

  const handleDismissError = async () => {
    setLocalErr("")
    if ((snap().pageError || "").trim() === "") return
    try {
      const next = await PlumeHost.rpc("scheduled.dismissError", {})
      applySnapshot(next)
    } catch {
      // 忽略关闭错误横幅时的偶发失败
    }
  }

  return (
    <Column style={{ width: "fill", height: "fill", background: "background" }}>
      <PlumeScrollView key="sched-page-scroll" topInset={6} bottomInset={12}>
        <Column style={{ width: "fill", align: "center" }}>
          <Column style={{ width: "fill", maxWidth: 880, padding: [24, 32, 32, 32], gap: 12 }}>
            {/* 页头：左标题简介，右新建按钮 */}
            <Row style={{ width: "fill", align: "center", gap: 12 }}>
              <Column style={{ grow: 1, minWidth: 0, gap: 4 }}>
                <Text style={{ fontSize: 20, fontWeight: "semibold" }}>
                  {() => copy().title}
                </Text>
                <Text style={{ fontSize: 12.5, color: "textMuted" }}>
                  {() => copy().intro}
                </Text>
              </Column>
              <PlumeIconButton
                key="sched-page-new"
                icon="plus"
                label={() => copy().newBtn}
                tooltip={() => copy().newBtn}
                tone="outline"
                size={26}
                iconSize={13}
                disabled={() => creating()}
                onClick={() => {
                  void handleCreate()
                }}
              />
            </Row>

            <Show when={activeError() !== ""}>
              <PlumeCallout tone="danger" icon="alert-circle" text={() => activeError()}>
                <Row style={{ width: "fill", justify: "end" }}>
                  <PlumeIconButton
                    key="sched-dismiss-err"
                    icon="x"
                    label={() => copy().dismissErrorLabel}
                    tone="ghost"
                    size={22}
                    iconSize={12}
                    onClick={() => {
                      void handleDismissError()
                    }}
                  />
                </Row>
              </PlumeCallout>
            </Show>

            <Show when={!loaded()}>
              <Column style={{ width: "fill", padding: [40, 0, 40, 0], align: "center" }}>
                <Text style={{ fontSize: 12.5, color: "textMuted" }}>{() => copy().loading}</Text>
              </Column>
            </Show>

            <Show when={loaded() && taskIds().length === 0}>
              <Column style={{ width: "fill", padding: [36, 0, 36, 0], align: "center", gap: 6 }}>
                <Text style={{ fontSize: 13, color: "textMuted" }}>{() => copy().empty}</Text>
                <Text style={{ fontSize: 12, color: "textMuted" }}>{() => copy().emptyHint}</Text>
              </Column>
            </Show>

            <Show when={loaded() && taskIds().length > 0}>
              <Column style={{ width: "fill", gap: 12 }}>
                <For each={taskIds()}>
                  {(taskId: string) => (
                    <TaskCard
                      taskId={taskId}
                      task={() => taskById(taskId)}
                      copy={() => copy()}
                      focused={() => snap().focusTaskId === taskId}
                      running={() => runningId() === taskId}
                      onUpdate={handleUpdate}
                      onRunNow={handleRunNow}
                      onOpenSession={handleOpenSession}
                      onRequestDelete={(id: string) => setPendingDeleteId(id)}
                    />
                  )}
                </For>
              </Column>
            </Show>
          </Column>
        </Column>
      </PlumeScrollView>

      <DeleteDialog
        target={() => deleteTarget()}
        copy={() => copy()}
        busy={() => deleting()}
        onCancel={() => setPendingDeleteId(null)}
        onConfirm={() => {
          void handleConfirmDelete()
        }}
      />
    </Column>
  )
}

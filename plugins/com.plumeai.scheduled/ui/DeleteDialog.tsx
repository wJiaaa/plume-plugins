import { Text } from "mygo/ui"
import { PlumeDialog } from "mygo/go"
import type { ScheduledCopy, ScheduledTaskView } from "./i18n"

export function DeleteDialog(props: {
  target: () => ScheduledTaskView | null
  copy: () => ScheduledCopy
  busy: () => boolean
  onCancel: () => void
  onConfirm: () => void
}) {
  // 保留最近一次有效标题，防止关闭退场动画期间 target 置空导致标题闪烁为「」。
  let lastDisplayName = ""
  const displayName = () => {
    const t = props.target()
    if (t) {
      const name = (t.name || "").trim()
      lastDisplayName = name || t.id
    }
    return lastDisplayName
  }

  return (
    <PlumeDialog
      key="sched-delete-confirm"
      open={() => props.target() !== null}
      title={() => props.copy().deleteConfirm(displayName())}
      width={420}
      closeLabel={() => props.copy().closeBtn}
      cancelLabel={() => props.copy().cancelBtn}
      confirmLabel={() => props.copy().deleteBtn}
      confirmTone="danger"
      cancelDisabled={() => props.busy()}
      confirmDisabled={() => props.busy()}
      onClose={() => props.onCancel()}
      onConfirm={() => props.onConfirm()}
    >
      <Text style={{ fontSize: 12.5, color: "textMuted", lineHeight: 1.5 }}>
        {() => props.copy().deleteDetail}
      </Text>
    </PlumeDialog>
  )
}

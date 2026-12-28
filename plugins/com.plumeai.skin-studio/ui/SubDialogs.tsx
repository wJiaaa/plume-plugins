import { Text, Show } from "mygo/ui"
import { PlumeDialog, PlumeCallout, PlumeTextField } from "mygo/go"
import type { StudioCopy } from "./i18n"

export type SubDialogKind = "none" | "save" | "import" | "delete"

export interface DeleteTarget {
  id: string
  name: string
  kind: "skin" | "scene"
}

export function SubDialogs(props: {
  kind: () => SubDialogKind
  copy: () => StudioCopy
  busy: () => boolean
  errMsg: () => string
  saveName: () => string
  setSaveName: (v: string) => void
  importText: () => string
  setImportText: (v: string) => void
  deleteTarget: () => DeleteTarget | null
  onClose: () => void
  onConfirmSave: () => void
  onConfirmImport: () => void
  onConfirmDelete: () => void
}) {
  // 保留最近一次有效删除目标，防止退场动画期间 target 置空导致标题和名称闪烁。
  let lastTarget: DeleteTarget = { id: "", name: "", kind: "skin" }
  const target = () => {
    lastTarget = props.deleteTarget() || lastTarget
    return lastTarget
  }

  return (
    <>
      <PlumeDialog
        key="studio-dlg-save"
        open={() => props.kind() === "save"}
        title={() => props.copy().saveTitle}
        width={420}
        closeLabel={() => props.copy().close}
        cancelLabel={() => props.copy().cancel}
        confirmLabel={() => props.copy().saveConfirm}
        confirmTone="primary"
        cancelDisabled={() => props.busy()}
        confirmDisabled={() => props.busy() || props.saveName().trim().length === 0}
        onClose={() => props.onClose()}
        onConfirm={() => props.onConfirmSave()}
      >
        <Text style={{ fontSize: 12.5, color: "textMuted", lineHeight: 1.5 }}>
          {() => props.copy().saveDesc}
        </Text>
        <PlumeTextField
          key="studio-save-name"
          value={() => props.saveName()}
          onChange={(v: string) => props.setSaveName(v)}
          placeholder={() => props.copy().saveNamePlaceholder}
          label={() => props.copy().saveNameLabel}
          maxLength={80}
          focusAccent
          autoFocus
          invalid={() => props.errMsg() !== ""}
          disabled={() => props.busy()}
          onSubmit={() => props.onConfirmSave()}
        />
        <Show when={props.errMsg() !== ""}>
          <PlumeCallout tone="danger" text={() => props.errMsg()} />
        </Show>
      </PlumeDialog>

      <PlumeDialog
        key="studio-dlg-import"
        open={() => props.kind() === "import"}
        title={() => props.copy().importTitle}
        width={440}
        closeLabel={() => props.copy().close}
        cancelLabel={() => props.copy().cancel}
        confirmLabel={() => props.copy().importConfirm}
        confirmTone="primary"
        cancelDisabled={() => props.busy()}
        confirmDisabled={() => props.busy() || props.importText().trim().length === 0}
        onClose={() => props.onClose()}
        onConfirm={() => props.onConfirmImport()}
      >
        <Text style={{ fontSize: 12.5, color: "textMuted", lineHeight: 1.5 }}>
          {() => props.copy().importDesc}
        </Text>
        <PlumeTextField
          key="studio-import-json"
          value={() => props.importText()}
          onChange={(v: string) => props.setImportText(v)}
          multiline
          minLines={6}
          maxLines={10}
          height={148}
          placeholder={() => props.copy().importPlaceholder}
          label={() => props.copy().importTitle}
          focusAccent
          autoFocus
          invalid={() => props.errMsg() !== ""}
          disabled={() => props.busy()}
        />
        <Show when={props.errMsg() !== ""}>
          <PlumeCallout tone="danger" text={() => props.errMsg()} />
        </Show>
      </PlumeDialog>

      <PlumeDialog
        key="studio-dlg-delete"
        open={() => props.kind() === "delete"}
        title={() => (target().kind === "scene" ? props.copy().deleteScene : props.copy().deleteTitle)}
        width={420}
        closeLabel={() => props.copy().close}
        cancelLabel={() => props.copy().cancel}
        confirmLabel={() => props.copy().deleteConfirm}
        confirmTone="danger"
        cancelDisabled={() => props.busy()}
        confirmDisabled={() => props.busy()}
        onClose={() => props.onClose()}
        onConfirm={() => props.onConfirmDelete()}
      >
        <Text style={{ fontSize: 12.5, color: "textMuted", lineHeight: 1.5 }}>
          {() => props.copy().deleteDesc(target().name || target().id)}
        </Text>
        <Show when={props.errMsg() !== ""}>
          <PlumeCallout tone="danger" text={() => props.errMsg()} />
        </Show>
      </PlumeDialog>
    </>
  )
}

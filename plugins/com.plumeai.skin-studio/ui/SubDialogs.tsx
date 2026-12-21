import { Box, Column, Row, Text, Spacer, Show } from "mygo/ui"
import { PlumeCard, PlumeButton, PlumeCallout, PlumeTextField } from "mygo/go"
import type { StudioCopy, StudioSkinCardData } from "./i18n"

export type SubDialogKind = "none" | "save" | "import" | "delete"

export function SubDialogs(props: {
  kind: () => SubDialogKind
  copy: () => StudioCopy
  busy: () => boolean
  errMsg: () => string
  saveName: () => string
  setSaveName: (v: string) => void
  importText: () => string
  setImportText: (v: string) => void
  deleteTarget: () => StudioSkinCardData | null
  onClose: () => void
  onConfirmSave: () => void
  onConfirmImport: () => void
  onConfirmDelete: () => void
}) {
  return (
    <Show when={props.kind() !== "none"}>
      <Box
        style={{
          position: "absolute",
          top: 0,
          right: 0,
          bottom: 0,
          left: 0,
          zIndex: 30,
          align: "center",
          justify: "center",
          padding: 24,
          background: "rgba(0, 0, 0, 0.42)",
        }}
      >
        <PlumeCard
          variant="elevated"
          padX={18}
          padY={16}
          gap={12}
          style={{ width: 420, maxWidth: "fill" }}
        >
          <Show when={props.kind() === "save"}>
            <Column style={{ width: "fill", gap: 10 }}>
              <Text style={{ fontSize: 15, fontWeight: "semibold" }}>
                {() => props.copy().saveTitle}
              </Text>
              <Text style={{ fontSize: 12, color: "textMuted" }}>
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
              <Row style={{ width: "fill", align: "center", gap: 8 }}>
                <Spacer />
                <PlumeButton
                  text={() => props.copy().cancel}
                  tone="ghost"
                  size="md"
                  disabled={() => props.busy()}
                  onClick={() => props.onClose()}
                />
                <PlumeButton
                  text={() => props.copy().saveConfirm}
                  tone="primary"
                  size="md"
                  pill
                  disabled={() => props.busy() || props.saveName().trim().length === 0}
                  onClick={() => props.onConfirmSave()}
                />
              </Row>
            </Column>
          </Show>

          <Show when={props.kind() === "import"}>
            <Column style={{ width: "fill", gap: 10 }}>
              <Text style={{ fontSize: 15, fontWeight: "semibold" }}>
                {() => props.copy().importTitle}
              </Text>
              <Text style={{ fontSize: 12, color: "textMuted" }}>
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
              <Row style={{ width: "fill", align: "center", gap: 8 }}>
                <Spacer />
                <PlumeButton
                  text={() => props.copy().cancel}
                  tone="ghost"
                  size="md"
                  disabled={() => props.busy()}
                  onClick={() => props.onClose()}
                />
                <PlumeButton
                  text={() => props.copy().importConfirm}
                  tone="primary"
                  size="md"
                  pill
                  disabled={() => props.busy() || props.importText().trim().length === 0}
                  onClick={() => props.onConfirmImport()}
                />
              </Row>
            </Column>
          </Show>

          <Show when={props.kind() === "delete"}>
            <Column style={{ width: "fill", gap: 12 }}>
              <Text style={{ fontSize: 15, fontWeight: "semibold" }}>
                {() => props.copy().deleteTitle}
              </Text>
              <Text style={{ fontSize: 12.5, color: "textMuted" }}>
                {() => props.copy().deleteDesc(props.deleteTarget()?.name || "")}
              </Text>
              <Show when={props.errMsg() !== ""}>
                <PlumeCallout tone="danger" text={() => props.errMsg()} />
              </Show>
              <Row style={{ width: "fill", align: "center", gap: 8 }}>
                <Spacer />
                <PlumeButton
                  text={() => props.copy().cancel}
                  tone="ghost"
                  size="md"
                  disabled={() => props.busy()}
                  onClick={() => props.onClose()}
                />
                <PlumeButton
                  text={() => props.copy().deleteConfirm}
                  tone="danger"
                  size="md"
                  pill
                  disabled={() => props.busy()}
                  onClick={() => props.onConfirmDelete()}
                />
              </Row>
            </Column>
          </Show>
        </PlumeCard>
      </Box>
    </Show>
  )
}

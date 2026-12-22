import { Column, Row, Box, Text, Spacer, Show, For, createSignal, createMemo } from "mygo/ui"
import {
  PlumeHost,
  PlumeButton,
  PlumeIconButton,
  PlumeDialog,
  PlumeTextField,
  PlumeBadge,
  PlumeScrollView,
  useSignal,
} from "mygo/go"
import type {
  BatchResult,
  BatchSnapshot,
  ImportPreview,
  ImportPreviewRow,
  LocalConfigHost,
  SSHCopy,
  SSHHostView,
  SSHSession,
} from "./i18n"
import { clipRunes, defaultTheme, formatEndpoint, type ThemeTokens } from "./theme"

export function ImportConfigDialog(props: {
  open: () => boolean
  items: () => LocalConfigHost[]
  copy: () => SSHCopy
  onClose: () => void
  onImport: (aliases: string[]) => void
}) {
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const th = () => themeSig() || defaultTheme
  const initSel: Record<string, boolean> = {}
  for (const h of props.items()) {
    if (!h.duplicate) initSel[h.alias] = true
  }
  const [selected, setSelected] = createSignal<Record<string, boolean>>(initSel)
  const chosenAliases = createMemo(() =>
    props.items().filter((h) => Boolean(selected()[h.alias])).map((h) => h.alias)
  )

  return (
    <PlumeDialog
      key="ssh-import-config"
      open={() => props.open()}
      title={() => props.copy().importConfig}
      width={540}
      cancelLabel={() => props.copy().cancel}
      confirmLabel={() => `${props.copy().importConfirm} (${chosenAliases().length})`}
      confirmDisabled={() => chosenAliases().length === 0}
      onClose={props.onClose}
      onConfirm={() => props.onImport(chosenAliases())}
    >
      <Box
        style={{
          width: "fill",
          height: 250,
          borderWidth: 1,
          overflow: "clip",
          radius: () => th().radiusBtn,
          borderColor: () => th().lineSoft,
        }}
      >
        <PlumeScrollView key="ssh-import-cfg-list" topInset={4} bottomInset={4} style={{ width: "fill", height: "fill" }}>
          <Column style={{ width: "fill", padding: 6, gap: 4 }}>
            <For each={() => props.items()} keyFn={(h: LocalConfigHost) => h.alias}>
              {(h: LocalConfigHost) => {
                const isOn = () => Boolean(selected()[h.alias])
                return (
                  <Row
                    style={{
                      width: "fill",
                      padding: [6, 8, 6, 8],
                      gap: 8,
                      align: "center",
                      radius: 6,
                      background: () => th().card,
                      opacity: h.duplicate ? 0.6 : 1,
                    }}
                  >
                    <PlumeIconButton
                      icon={() => (isOn() ? "check-square" : "square")}
                      size={20}
                      iconSize={14}
                      onClick={() => setSelected({ ...selected(), [h.alias]: !isOn() })}
                    />
                    <Text style={{ fontSize: 12.5, fontWeight: "medium", color: () => th().ink }}>{h.alias}</Text>
                    <Text
                      style={{
                        fontSize: 11.5,
                        color: () => th().inkMuted,
                        grow: 1,
                        minWidth: 0,
                        singleLine: true,
                        ellipsis: true,
                      }}
                    >
                      {`${h.user}@${formatEndpoint(h.hostName, h.port)}`}
                    </Text>
                    <Show when={Boolean(h.duplicate)}>
                      <PlumeBadge text="dup" tone="warning" dot={false} />
                    </Show>
                  </Row>
                )
              }}
            </For>
          </Column>
        </PlumeScrollView>
      </Box>
    </PlumeDialog>
  )
}

export function ImportExcelDialog(props: {
  preview: () => ImportPreview | null
  copy: () => SSHCopy
  onRepick: () => void
  onClose: () => void
  onCommit: (preview: ImportPreview, selectedRowNums: number[]) => void
}) {
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const th = () => themeSig() || defaultTheme

  const initMap: Record<number, boolean> = {}
  for (const r of props.preview()?.rows || []) {
    initMap[r.rowNum] = Boolean(r.selected && r.selectable && !r.hasFormula)
  }
  const [checkedMap, setCheckedMap] = createSignal<Record<number, boolean>>(initMap)

  const selectedNums = createMemo(() => {
    const map = checkedMap()
    return (props.preview()?.rows || [])
      .filter((r) => r.selectable && !r.hasFormula && Boolean(map[r.rowNum]))
      .map((r) => r.rowNum)
  })

  return (
    <PlumeDialog
      key="ssh-import-excel"
      open={() => props.preview() !== null}
      title={() => props.copy().importExcel}
      width={620}
      cancelLabel={() => props.copy().cancel}
      confirmLabel={() => `${props.copy().importConfirm} (${selectedNums().length})`}
      confirmDisabled={() => selectedNums().length === 0}
      onClose={props.onClose}
      onConfirm={() => {
        const p = props.preview()
        if (p) props.onCommit(p, selectedNums())
      }}
    >
      <Column style={{ width: "fill", gap: 8 }}>
        <Row style={{ width: "fill", align: "center", gap: 8 }}>
          <Text
            style={{
              fontSize: 11.5,
              color: () => th().inkMuted,
              grow: 1,
              minWidth: 0,
              singleLine: true,
              ellipsis: true,
            }}
          >
            {() => props.preview()?.path || ""}
          </Text>
          <PlumeButton
            text={() => props.copy().importPickFile}
            icon="file-spreadsheet"
            tone="outline"
            size="sm"
            onClick={props.onRepick}
          />
        </Row>

        <Show when={() => (props.preview()?.formulaCount || 0) > 0}>
          <Text style={{ fontSize: 11.5, color: () => th().warning }}>{() => props.copy().importFormulaWarn}</Text>
        </Show>

        <Box
          style={{
            width: "fill",
            height: 240,
            borderWidth: 1,
            overflow: "clip",
            radius: () => th().radiusBtn,
            borderColor: () => th().lineSoft,
          }}
        >
          <PlumeScrollView key="ssh-xlsx-list" topInset={4} bottomInset={4} style={{ width: "fill", height: "fill" }}>
            <Column style={{ width: "fill", padding: 6, gap: 4 }}>
              <For each={() => props.preview()?.rows || []} keyFn={(r: ImportPreviewRow) => String(r.rowNum)}>
                {(r: ImportPreviewRow) => {
                  const canToggle = r.selectable && !r.hasFormula
                  const isOn = () => canToggle && Boolean(checkedMap()[r.rowNum])
                  return (
                    <Row
                      style={{
                        width: "fill",
                        padding: [6, 8, 6, 8],
                        gap: 8,
                        align: "center",
                        radius: 6,
                        background: () => th().card,
                        opacity: canToggle ? 1 : 0.55,
                      }}
                    >
                      <PlumeIconButton
                        icon={() => (isOn() ? "check-square" : "square")}
                        size={20}
                        iconSize={14}
                        disabled={!canToggle}
                        onClick={() => setCheckedMap({ ...checkedMap(), [r.rowNum]: !isOn() })}
                      />
                      <Text
                        style={{
                          fontSize: 12,
                          grow: 1,
                          minWidth: 0,
                          singleLine: true,
                          ellipsis: true,
                          color: () => th().ink,
                        }}
                      >
                        {`#${r.rowNum} ${r.name} (${r.user}@${formatEndpoint(r.address, r.port)})`}
                      </Text>
                      <Show when={Boolean(r.reason)}>
                        <PlumeBadge text={String(r.reason || "")} tone={r.duplicate ? "warning" : "danger"} dot={false} />
                      </Show>
                    </Row>
                  )
                }}
              </For>
            </Column>
          </PlumeScrollView>
        </Box>
      </Column>
    </PlumeDialog>
  )
}

// BatchDialog 1:1 对齐 batch_dialog.go：可选目标主机芯片 + 阶段 1/2 预览锁定快照 + 危险确认执行。
export function BatchDialog(props: {
  open: () => boolean
  hosts: () => SSHHostView[]
  sessions: () => SSHSession[]
  copy: () => SSHCopy
  onClose: () => void
}) {
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const th = () => themeSig() || defaultTheme

  const initSel: Record<string, boolean> = {}
  for (const s of props.sessions()) {
    if (s.connected && s.hostId) initSel[s.hostId] = true
  }
  const [selectedIds, setSelectedIds] = createSignal<Record<string, boolean>>(initSel)
  const [command, setCommand] = createSignal("")
  const [snapshot, setSnapshot] = createSignal<BatchSnapshot | null>(null)
  const [results, setResults] = createSignal<BatchResult[]>([])
  const [errMsg, setErrMsg] = createSignal("")
  const [busy, setBusy] = createSignal(false)

  const handlePrepare = async () => {
    setErrMsg("")
    const map = selectedIds()
    const ids = props.hosts().filter((h) => Boolean(map[h.id])).map((h) => h.id)
    if (ids.length === 0) {
      setErrMsg(props.copy().batchSelectHostErr)
      return
    }
    try {
      const snap = await PlumeHost.rpc("ssh.batch.prepare", { hostIds: ids, command: command() })
      setSnapshot(snap as BatchSnapshot)
      setResults([])
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    }
  }

  const handleExecute = async () => {
    const snap = snapshot()
    if (!snap || busy()) return
    setBusy(true)
    setErrMsg("")
    try {
      const res = await PlumeHost.rpc("ssh.batch.execute", snap)
      setResults(Array.isArray(res?.results) ? res.results : [])
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <PlumeDialog
      key="ssh-batch-dialog"
      open={() => props.open()}
      title={() => props.copy().batchTitle}
      width={620}
      hideFooter
      cancelDisabled={() => busy()}
      onClose={props.onClose}
    >
      <Column style={{ width: "fill", gap: 10 }}>
        <Text style={{ fontSize: 11.5, lineHeight: 1.4, color: () => th().inkMuted }}>
          {() => props.copy().batchHint}
        </Text>

        {/* Stage 1: 目标主机选择芯片 + 命令输入 */}
        <Show when={() => snapshot() === null}>
          <Column style={{ width: "fill", gap: 10 }}>
            <Row style={{ width: "fill", wrap: true, gap: 6 }}>
              <For each={() => props.hosts()} keyFn={(h: SSHHostView) => h.id}>
                {(h: SSHHostView) => {
                  const isOn = () => Boolean(selectedIds()[h.id])
                  return (
                    <Row
                      key={`ssh-bh-${h.id}`}
                      style={{
                        height: 26,
                        padding: [0, 10, 0, 10],
                        align: "center",
                        borderWidth: 1,
                        radius: 13,
                        cursor: "pointer",
                        background: () => (isOn() ? th().accentDim : th().card),
                        borderColor: () => (isOn() ? th().accent : th().lineSoft),
                      }}
                      onClick={() => setSelectedIds({ ...selectedIds(), [h.id]: !isOn() })}
                    >
                      <Text
                        style={{
                          fontSize: 11.5,
                          fontWeight: () => (isOn() ? "medium" : "regular"),
                          color: () => (isOn() ? th().accent : th().ink),
                        }}
                      >
                        {`${h.name} (${h.user}@${h.address})`}
                      </Text>
                    </Row>
                  )
                }}
              </For>
            </Row>

            <PlumeTextField
              key="ssh-batch-cmd"
              label={() => props.copy().batchCommandLabel}
              placeholder="uptime && df -h /"
              value={() => command()}
              onChange={(v: string) => setCommand(v)}
            />
          </Column>
        </Show>

        {/* Stage 2: 锁定目标快照与执行结果 */}
        <Show when={() => snapshot() !== null}>
          <Box
            style={{
              width: "fill",
              height: 220,
              borderWidth: 1,
              overflow: "clip",
              radius: () => th().radiusBtn,
              borderColor: () => th().lineSoft,
            }}
          >
            <PlumeScrollView key="ssh-batch-scroll" topInset={4} bottomInset={4} style={{ width: "fill", height: "fill" }}>
              <Column style={{ width: "fill", padding: 8, gap: 6 }}>
                <Text style={{ fontSize: 12, fontWeight: "semibold", fontFamily: "monospace", color: () => th().accent }}>
                  {() => `$ ${snapshot()?.command || ""}`}
                </Text>
                <For each={() => snapshot()?.targets || []} keyFn={(t: any) => t.hostId}>
                  {(tgt: any) => {
                    const res = () => results().find((r) => r.hostId === tgt.hostId)
                    return (
                      <Column
                        style={{
                          width: "fill",
                          padding: 6,
                          gap: 2,
                          radius: 6,
                          background: () => th().card,
                        }}
                      >
                        <Text style={{ fontSize: 11, color: () => th().ink }}>
                          {`${tgt.name} · ${tgt.user}@${tgt.addr} · ${tgt.fingerprint || ""}`}
                        </Text>
                        <Show when={() => Boolean(res())}>
                          <Text
                            style={{
                              fontSize: 11,
                              fontFamily: "monospace",
                              color: () => (res()?.status === "ok" ? th().ok : th().danger),
                            }}
                          >
                            {() => {
                              const r = res()
                              if (!r) return ""
                              return `[${r.status}] ${r.err || ""} ${clipRunes(r.output || "", 160)}`
                            }}
                          </Text>
                        </Show>
                      </Column>
                    )
                  }}
                </For>
              </Column>
            </PlumeScrollView>
          </Box>
        </Show>

        <Show when={() => errMsg() !== ""}>
          <Text style={{ fontSize: 11.5, color: () => th().danger }}>{() => errMsg()}</Text>
        </Show>

        <Row style={{ width: "fill", justify: "end", gap: 8, align: "center" }}>
          <Show when={() => snapshot() !== null}>
            <PlumeButton
              text={() => props.copy().back}
              tone="ghost"
              size="md"
              disabled={() => busy()}
              onClick={() => {
                setSnapshot(null)
                setResults([])
              }}
            />
          </Show>
          <Spacer />
          <PlumeButton
            text={() => props.copy().cancel}
            tone="secondary"
            size="md"
            disabled={() => busy()}
            onClick={props.onClose}
          />
          <Show when={() => snapshot() === null}>
            <PlumeButton
              text={() => props.copy().batchPreview}
              tone="primary"
              size="md"
              onClick={() => {
                void handlePrepare()
              }}
            />
          </Show>
          <Show when={() => snapshot() !== null}>
            <PlumeButton
              text={() => props.copy().batchExecute}
              tone="danger"
              size="md"
              disabled={() => busy()}
              onClick={() => {
                void handleExecute()
              }}
            />
          </Show>
        </Row>
      </Column>
    </PlumeDialog>
  )
}

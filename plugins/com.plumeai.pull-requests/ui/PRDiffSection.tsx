import { Box, Column, For, Row, Show, Spacer, Text, createMemo, createSignal } from "mygo/ui"
import {
  PlumeButton,
  PlumeCallout,
  PlumeDiff,
  PlumeHost,
  PlumeIcon,
  PlumeIconButton,
  PlumeScrollView,
  PlumeSegmented,
} from "mygo/go"
import type { PRCopy } from "./i18n"
import { fileStatusLook, inkTint, withAlpha, type ThemeTokens } from "./theme"
import type { PRDetailResponse, PRFile, PRPatchResponse } from "./types"

interface PatchEntry {
  loading: boolean
  loaded: boolean
  error: string
  resp?: PRPatchResponse
}

export function PRDiffSection(props: {
  prId: () => string
  detail: () => PRDetailResponse
  surfaceWidth: () => number
  copy: () => PRCopy
  th: () => ThemeTokens
}) {
  const [split, setSplit] = createSignal(false)
  const [wrap, setWrap] = createSignal(false)
  const [openFiles, setOpenFiles] = createSignal<Record<string, boolean>>({})
  const [patches, setPatches] = createSignal<Record<string, PatchEntry>>({})

  const files = createMemo(() => props.detail().files || [])
  const canSplit = createMemo(() => props.surfaceWidth() >= 780)
  const totals = createMemo(() => {
    let added = 0
    let removed = 0
    for (const f of files()) {
      added += f.added || 0
      removed += f.removed || 0
    }
    return { added, removed }
  })

  const fileKey = (fp: string) => `${props.prId()}::${fp}`

  const isFileOpen = (f: PRFile): boolean => {
    const map = openFiles()
    const k = fileKey(f.path)
    if (k in map) return map[k]
    return files().length <= 3 && Boolean(f.inlinePatch) && !f.binary
  }

  const anyExpanded = createMemo(() => files().some((f) => isFileOpen(f)))

  const loadPatchIfNeeded = (f: PRFile) => {
    if (f.binary || f.inlinePatch) return
    const k = fileKey(f.path)
    const cur = patches()[k]
    if (cur && (cur.loading || cur.loaded)) return

    setPatches((prev) => ({ ...prev, [k]: { loading: true, loaded: false, error: "" } }))
    void (async () => {
      try {
        const resp = (await PlumeHost.rpc("pr.patch", {
          itemId: props.prId(),
          filePath: f.path,
          patchRef: f.patchRef || "",
          version: f.version || "",
        })) as PRPatchResponse
        setPatches((prev) => ({ ...prev, [k]: { loading: false, loaded: true, error: "", resp } }))
      } catch (e: any) {
        setPatches((prev) => ({
          ...prev,
          [k]: { loading: false, loaded: false, error: String(e?.message ?? e) },
        }))
      }
    })()
  }

  const toggleFile = (f: PRFile) => {
    const next = !isFileOpen(f)
    const k = fileKey(f.path)
    setOpenFiles((prev) => ({ ...prev, [k]: next }))
    if (next) loadPatchIfNeeded(f)
  }

  const toggleAll = () => {
    const nextOpen = !anyExpanded()
    const nextMap: Record<string, boolean> = { ...openFiles() }
    for (const f of files()) {
      nextMap[fileKey(f.path)] = nextOpen
      if (nextOpen) loadPatchIfNeeded(f)
    }
    setOpenFiles(nextMap)
  }

  const copyPath = (fp: string) => {
    void PlumeHost.copyText(fp)
    PlumeHost.notify(props.copy().diffCopied, "info")
  }

  return (
    <Column style={{ width: "fill", grow: 1, minHeight: 0, gap: 8 }}>
      <Show when={() => files().length === 0}>
        <Box style={{ width: "fill", grow: 1, align: "center", justify: "center", padding: [28, 16, 28, 16] }}>
          <Text style={{ fontSize: 13, color: () => props.th().inkFaint }}>{() => props.copy().diffEmpty}</Text>
        </Box>
      </Show>

      <Show when={() => files().length > 0}>
        <Row
          style={{
            width: "fill",
            padding: [0, 16, 2, 16],
            gap: 8,
            align: "center",
            noShrink: true,
          }}
        >
          <Text style={{ fontSize: 12, color: () => props.th().inkMuted, noShrink: true }}>
            {() => props.copy().filesSummary(props.detail().totalFiles || files().length)}
          </Text>
          <Show when={() => totals().added > 0}>
            <Text style={{ fontSize: 12, fontWeight: "medium", color: () => props.th().ok }}>
              {() => `+${totals().added}`}
            </Text>
          </Show>
          <Show when={() => totals().removed > 0}>
            <Text style={{ fontSize: 12, fontWeight: "medium", color: () => props.th().danger }}>
              {() => `-${totals().removed}`}
            </Text>
          </Show>
          <Spacer />
          <Show when={canSplit}>
            <PlumeSegmented
              key="pr-diff-split"
              labels={() => `${props.copy().diffUnified},${props.copy().diffSplit}`}
              selected={() => (split() ? 1 : 0)}
              compact
              onChange={(idx: number) => setSplit(idx === 1)}
            />
          </Show>
          <PlumeIconButton
            key="pr-diff-wrap"
            icon="wrap-text"
            size={24}
            iconSize={13}
            tooltip={() => props.copy().diffWrap}
            active={wrap}
            onClick={() => setWrap(!wrap())}
          />
          <PlumeButton
            key="pr-diff-toggle-all"
            text={() => (anyExpanded() ? props.copy().diffCollapseAll : props.copy().diffExpandAll)}
            tone="ghost"
            size="xs"
            onClick={toggleAll}
          />
        </Row>

        <Show when={() => Boolean(props.detail().truncatedFiles)}>
          <Box style={{ width: "fill", padding: [0, 16, 0, 16], noShrink: true }}>
            <PlumeCallout
              tone="warning"
              text={() => props.copy().diffTruncatedFiles(files().length, props.detail().totalFiles || files().length)}
            />
          </Box>
        </Show>

        <PlumeScrollView key="pr-diff-scroll" style={{ width: "fill", grow: 1, minHeight: 0 }}>
          <Column style={{ width: "fill", gap: 8, padding: [2, 16, 20, 16] }}>
            <For each={files} keyFn={(f: PRFile) => f.path}>
              {(f: PRFile) => {
                const k = () => fileKey(f.path)
                const open = () => isFileOpen(f)
                const st = () => fileStatusLook(f.status || "", props.th())
                const entry = () => patches()[k()]
                const effPatch = () => entry()?.resp?.patch || f.inlinePatch || ""
                const effOld = () => entry()?.resp?.oldText || ""
                const effNew = () => entry()?.resp?.newText || ""
                const isBin = () => Boolean(f.binary || entry()?.resp?.binary)
                const isTrunc = () => Boolean(f.tooLarge || entry()?.resp?.truncated)
                const useSplit = () =>
                  canSplit() && split() && st().badge !== "A" && st().badge !== "D"

                return (
                  <Column
                    key={`pr-file-${f.path}`}
                    style={{
                      width: "fill",
                      borderWidth: 1,
                      borderColor: () => props.th().lineSoft,
                      radius: () => props.th().radiusCard,
                      overflow: "clip",
                      background: () => props.th().shell,
                    }}
                  >
                    <Row
                      style={{
                        width: "fill",
                        padding: [7, 10, 7, 10],
                        gap: 8,
                        align: "center",
                        cursor: "pointer",
                        background: () => props.th().card,
                        hover: () => ({ background: inkTint(props.th(), 0.06, 0.1) }),
                      }}
                      onClick={() => toggleFile(f)}
                    >
                      <PlumeIcon
                        name={() => (open() ? "chevron-down" : "chevron-right")}
                        size={13}
                        tone="muted"
                      />
                      <Box
                        style={{
                          padding: [1, 5, 1, 5],
                          radius: 4,
                          noShrink: true,
                          background: () => withAlpha(st().color, props.th().dark ? 0.22 : 0.12),
                        }}
                      >
                        <Text style={{ fontSize: 10.5, fontWeight: "semibold", color: () => st().color }}>
                          {() => st().badge}
                        </Text>
                      </Box>
                      <Text
                        style={{
                          grow: 1,
                          minWidth: 0,
                          fontSize: 12,
                          fontWeight: "medium",
                          singleLine: true,
                          color: () => props.th().ink,
                        }}
                      >
                        {f.oldPath ? `${f.oldPath} → ${f.path}` : f.path}
                      </Text>
                      <Show when={() => (f.added || 0) > 0}>
                        <Text style={{ fontSize: 11.5, color: () => props.th().ok, noShrink: true }}>
                          {`+${f.added}`}
                        </Text>
                      </Show>
                      <Show when={() => (f.removed || 0) > 0}>
                        <Text style={{ fontSize: 11.5, color: () => props.th().danger, noShrink: true }}>
                          {`-${f.removed}`}
                        </Text>
                      </Show>
                      <PlumeIconButton
                        key={`pr-copy-${f.path}`}
                        icon="copy"
                        size={22}
                        iconSize={12}
                        tooltip={() => props.copy().diffCopyPath}
                        onClick={() => copyPath(f.path)}
                      />
                    </Row>

                    <Show when={open}>
                      <Column
                        style={{
                          width: "fill",
                          borderWidth: [1, 0, 0, 0],
                          borderColor: () => props.th().lineSoft,
                        }}
                      >
                        <Show when={isTrunc}>
                          <Box
                            style={{
                              width: "fill",
                              padding: [6, 12, 6, 12],
                              borderWidth: [0, 0, 1, 0],
                              borderColor: () => props.th().lineSoft,
                            }}
                          >
                            <Text style={{ fontSize: 11.5, color: () => props.th().warning }}>
                              {() => props.copy().diffTruncatedLines}
                            </Text>
                          </Box>
                        </Show>

                        <Show when={() => Boolean(entry()?.error)}>
                          <Row style={{ width: "fill", padding: [10, 12, 10, 12], gap: 8, align: "center" }}>
                            <Text style={{ grow: 1, minWidth: 0, fontSize: 12, color: () => props.th().danger }}>
                              {() => entry()?.error || ""}
                            </Text>
                            <PlumeButton
                              key={`pr-retry-${f.path}`}
                              text={() => props.copy().retry}
                              tone="outline"
                              size="xs"
                              onClick={() => {
                                setPatches((prev) => {
                                  const next = { ...prev }
                                  delete next[k()]
                                  return next
                                })
                                loadPatchIfNeeded(f)
                              }}
                            />
                          </Row>
                        </Show>

                        <Show when={() => !entry()?.error && isBin()}>
                          <Box style={{ width: "fill", padding: [12, 12, 12, 12], align: "center" }}>
                            <Text style={{ fontSize: 12, color: () => props.th().inkFaint }}>
                              {() => props.copy().diffBinary}
                            </Text>
                          </Box>
                        </Show>

                        <Show when={() => !entry()?.error && !isBin() && Boolean(entry()?.loading)}>
                          <Box style={{ width: "fill", padding: [12, 12, 12, 12], align: "center" }}>
                            <Text style={{ fontSize: 12, color: () => props.th().inkFaint }}>
                              {() => props.copy().diffLoading}
                            </Text>
                          </Box>
                        </Show>

                        <Show
                          when={() =>
                            !entry()?.error &&
                            !isBin() &&
                            !entry()?.loading &&
                            Boolean(effPatch() || effOld() || effNew())
                          }
                        >
                          <PlumeDiff
                            key={`pr-diff-view-${f.path}`}
                            path={f.path}
                            patch={effPatch}
                            oldText={effOld}
                            newText={effNew}
                            split={useSplit}
                            wrap={wrap}
                            maxHeight={380}
                          />
                        </Show>

                        <Show
                          when={() =>
                            !entry()?.error &&
                            !isBin() &&
                            !entry()?.loading &&
                            !effPatch() &&
                            !effOld() &&
                            !effNew()
                          }
                        >
                          <Box style={{ width: "fill", padding: [12, 12, 12, 12], align: "center" }}>
                            <Text style={{ fontSize: 12, color: () => props.th().inkFaint }}>
                              {() => props.copy().diffEmpty}
                            </Text>
                          </Box>
                        </Show>
                      </Column>
                    </Show>
                  </Column>
                )
              }}
            </For>
          </Column>
        </PlumeScrollView>
      </Show>
    </Column>
  )
}

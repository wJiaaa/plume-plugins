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
import { fileStatusLook, inkTint, type ThemeTokens } from "./theme"
import type { PRDetailResponse, PRFile, PRPatchResponse } from "./types"

interface PatchEntry {
  loading: boolean
  loaded: boolean
  error: string
  resp?: PRPatchResponse
}

function splitDisplayPath(fp: string): { dir: string; name: string } {
  const clean = (fp || "").trim().replace(/^\/+/, "")
  const idx = clean.lastIndexOf("/")
  if (idx <= 0) return { dir: "", name: clean }
  return { dir: clean.slice(0, idx), name: clean.slice(idx + 1) }
}

export function PRDiffSection(props: {
  prId: () => string
  detail: () => PRDetailResponse
  surfaceWidth: () => number
  invalidateSeq: () => number
  copy: () => PRCopy
  th: () => ThemeTokens
}) {
  const [split, setSplit] = createSignal(false)
  // 原版默认开启自动换行（diffWrap = true）
  const [wrap, setWrap] = createSignal(true)
  const [openFiles, setOpenFiles] = createSignal<Record<string, boolean>>({})
  const [patches, setPatches] = createSignal<Record<string, PatchEntry>>({})

  const files = createMemo(() => props.detail().files || [])
  const canSplit = createMemo(() => props.surfaceWidth() >= 760)
  const totals = createMemo(() => {
    let added = 0
    let removed = 0
    for (const f of files()) {
      added += f.added || 0
      removed += f.removed || 0
    }
    return { added, removed }
  })

  const fileKey = (fp: string) => `${props.prId()}::${props.invalidateSeq()}::${fp}`

  const isFileOpen = (f: PRFile): boolean => {
    const map = openFiles()
    const k = fileKey(f.path)
    if (k in map) return map[k]
    return false
  }

  const anyExpanded = createMemo(() => files().some((f) => isFileOpen(f)))

  const loadPatchIfNeeded = (f: PRFile) => {
    if (f.binary || f.inlinePatch) return
    const k = fileKey(f.path)
    const cur = patches()[k]
    if (cur && (cur.loading || cur.loaded)) return

    const reqPrId = props.prId()
    setPatches((prev) => ({ ...prev, [k]: { loading: true, loaded: false, error: "" } }))
    void (async () => {
      try {
        const resp = (await PlumeHost.rpc("pr.patch", {
          itemId: reqPrId,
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

  const fileCount = createMemo(() => props.detail().totalFiles || files().length)

  return (
    <Column
      key="pr-diff-sec"
      style={{
        width: "fill",
        grow: 1,
        minWidth: 0,
        minHeight: 0,
        background: () => props.th().shell,
      }}
    >
      <Show when={() => files().length === 0}>
        <Box
          style={{
            width: "fill",
            grow: 1,
            padding: [24, 24, 24, 24],
            align: "center",
            justify: "center",
          }}
        >
          <Text style={{ fontSize: 13, color: () => props.th().inkFaint }}>{() => props.copy().diffEmpty}</Text>
        </Box>
      </Show>

      <Show when={() => files().length > 0}>
        <Row
          key="pr-diff-tb"
          style={{
            width: "fill",
            noShrink: true,
            padding: [0, 16, 6, 16],
            gap: 8,
            align: "center",
          }}
        >
          <Text style={{ fontSize: 12, color: () => props.th().inkFaint, singleLine: true, noShrink: true }}>
            {() => props.copy().metaFiles(fileCount())}
          </Text>
          <Show when={() => totals().added > 0 || totals().removed > 0}>
            <Row style={{ gap: 5, align: "center", noShrink: true }}>
              <Show when={() => totals().added > 0}>
                <Text style={{ fontSize: 11.5, color: () => props.th().ok, singleLine: true }}>
                  {() => `+${totals().added}`}
                </Text>
              </Show>
              <Show when={() => totals().removed > 0}>
                <Text style={{ fontSize: 11.5, color: () => props.th().danger, singleLine: true }}>
                  {() => `-${totals().removed}`}
                </Text>
              </Show>
            </Row>
          </Show>
          <Spacer />
          <Show when={canSplit}>
            <PlumeSegmented
              key="pr-diff-layout"
              labels={() => `${props.copy().diffUnified},${props.copy().diffSplit}`}
              icons="rows-3,columns"
              iconOnly
              compact
              selected={() => (split() ? 1 : 0)}
              onChange={(idx: number) => setSplit(idx === 1)}
            />
          </Show>
          <PlumeIconButton
            key="pr-diff-wrap"
            icon="wrap-text"
            size={22}
            iconSize={12.5}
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
          <Box style={{ width: "fill", noShrink: true, padding: [0, 16, 8, 16] }}>
            <PlumeCallout
              tone="warning"
              icon="triangle-alert"
              text={() =>
                props.copy().diffTruncatedFiles(files().length, props.detail().totalFiles || files().length)
              }
            />
          </Box>
        </Show>

        <PlumeScrollView
          key="pr-code-scroll"
          topInset={2}
          bottomInset={10}
          style={{ width: "fill", grow: 1, minHeight: 0 }}
        >
          <Column key="pr-code-body" style={{ width: "fill", padding: [0, 8, 16, 8] }}>
            <For each={files} keyFn={(f: PRFile) => `${props.prId()}:${f.path}`}>
              {(f: PRFile) => {
                const [hovered, setHovered] = createSignal(false)
                const [copied, setCopied] = createSignal(false)
                const k = () => fileKey(f.path)
                const open = () => isFileOpen(f)
                const st = () => fileStatusLook(f.status || "", props.th())
                const { dir, name } = splitDisplayPath(f.path)
                const entry = () => patches()[k()]
                const effPatch = () => entry()?.resp?.patch || f.inlinePatch || ""
                const effOld = () => entry()?.resp?.oldText || ""
                const effNew = () => entry()?.resp?.newText || ""
                const isBin = () => Boolean(f.binary || entry()?.resp?.binary)
                const isTrunc = () => Boolean(f.tooLarge || entry()?.resp?.truncated)
                const useSplit = () => canSplit() && split() && st().code !== "A" && st().code !== "D"

                const handleCopy = () => {
                  void PlumeHost.copyText(f.path)
                  setCopied(true)
                  setTimeout(() => setCopied(false), 1400)
                }

                return (
                  <Column
                    key={`pr-df-${f.path}`}
                    style={{
                      width: "fill",
                      borderWidth: [0, 0, 1, 0],
                      borderColor: () => (open() ? props.th().line : props.th().lineSoft),
                    }}
                  >
                    <Box
                      key={`pr-df-pin-${f.path}`}
                      style={{
                        width: "fill",
                        noShrink: true,
                        position: () => (open() ? "sticky" : "relative"),
                        top: 0,
                        zIndex: 10,
                        background: () => (open() ? props.th().codeBg : props.th().shell),
                        borderWidth: () => (open() ? [0, 0, 1, 0] : 0),
                        borderColor: () => props.th().lineSoft,
                      }}
                      onHover={(h: boolean) => setHovered(h)}
                    >
                      <Show when={open}>
                        <Box
                          style={{
                            position: "absolute",
                            left: 0,
                            top: 0,
                            bottom: 0,
                            width: 2,
                            background: () => props.th().accent,
                          }}
                        />
                      </Show>
                      <Row
                        key={`pr-df-hd-${f.path}`}
                        style={{
                          width: "fill",
                          height: 32,
                          padding: [0, 12, 0, 12],
                          gap: 6,
                          align: "center",
                          cursor: "pointer",
                          hover: () => ({ background: inkTint(props.th(), 0.045, 0.075) }),
                        }}
                        onClick={() => toggleFile(f)}
                      >
                        <PlumeIcon
                          key={`pr-df-chev-${f.path}`}
                          name="chevron-right"
                          size={12}
                          tone="faint"
                          rotate={() => (open() ? 90 : 0)}
                        />
                        <PlumeIcon name={`file:${f.path}`} size={14} />
                        <Text
                          style={{
                            fontSize: 12.5,
                            fontWeight: "medium",
                            singleLine: true,
                            noShrink: true,
                            strikethrough: st().code === "D",
                            color: () => (st().code === "D" ? props.th().inkMuted : props.th().ink),
                          }}
                        >
                          {name}
                        </Text>
                        <Show when={() => dir !== ""}>
                          <Text
                            style={{
                              grow: 1,
                              minWidth: 0,
                              fontSize: 11.5,
                              singleLine: true,
                              color: () => props.th().inkFaint,
                            }}
                          >
                            {dir}
                          </Text>
                        </Show>
                        <Show when={() => dir === ""}>
                          <Spacer />
                        </Show>
                        <Show when={() => hovered() || copied()}>
                          <PlumeIconButton
                            key={`pr-df-cp-${f.path}`}
                            icon={() => (copied() ? "check" : "copy")}
                            size={20}
                            iconSize={12}
                            tone={() => (copied() ? "active" : "muted")}
                            tooltip={() => (copied() ? props.copy().diffCopiedPath : props.copy().diffCopyPath)}
                            onClick={handleCopy}
                          />
                        </Show>
                        <Show when={() => (f.added || 0) > 0}>
                          <Text style={{ fontSize: 11, color: () => props.th().ok, noShrink: true }}>
                            {`+${f.added}`}
                          </Text>
                        </Show>
                        <Show when={() => (f.removed || 0) > 0}>
                          <Text style={{ fontSize: 11, color: () => props.th().danger, noShrink: true }}>
                            {`-${f.removed}`}
                          </Text>
                        </Show>
                        <Text
                          style={{
                            fontSize: 11,
                            fontWeight: "semibold",
                            noShrink: true,
                            color: () => st().color,
                          }}
                        >
                          {() => st().badge}
                        </Text>
                      </Row>
                    </Box>

                    <Show when={open}>
                      <Column
                        key={`pr-df-body-${f.path}`}
                        style={{
                          width: "fill",
                          background: () => props.th().codeBg,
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
                              key={`pr-df-retry-${f.path}`}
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
                            key={`pr-dv-${f.path}`}
                            path={f.path}
                            patch={effPatch}
                            oldText={effOld}
                            newText={effNew}
                            split={useSplit}
                            wrap={wrap}
                            maxHeight={360}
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
                              {() => props.copy().diffNoLineDiff}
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

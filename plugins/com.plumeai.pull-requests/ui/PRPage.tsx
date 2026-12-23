import { Box, Column, For, Row, Show, Spacer, Text, createMemo, createSignal } from "mygo/ui"
import {
  PlumeBadge,
  PlumeButton,
  PlumeCallout,
  PlumeCard,
  PlumeChatPane,
  PlumeEmptyState,
  PlumeHost,
  PlumeIcon,
  PlumeIconButton,
  PlumeMarkdown,
  PlumeResizer,
  PlumeScrollView,
  PlumeSegmented,
  PlumeTextField,
  onEvent,
  useSignal,
} from "mygo/go"
import { copyForLocale } from "./i18n"
import { PRDiffSection } from "./PRDiffSection"
import {
  checkDotColor,
  defaultTheme,
  formatRelTime,
  withAlpha,
  type ThemeTokens,
} from "./theme"
import {
  PR_VIEW_CACHE_KEY,
  type PRActionResponse,
  type PRCheckItem,
  type PRCommentItem,
  type PRDetailMeta,
  type PRDetailMetaCommit,
  type PRDetailMetaReviewer,
  type PRDetailResponse,
  type PRItem,
  type PRListResponse,
  type PRViewCache,
} from "./types"

const ASSISTANT_SCOPE_KEY = "pr-review"

function loadPRCache(): PRViewCache | null {
  try {
    const raw = (PlumeHost as any).loadViewCache?.(PR_VIEW_CACHE_KEY)
    return raw && typeof raw === "object" ? (raw as PRViewCache) : null
  } catch {
    return null
  }
}

function splitOwnerRepo(full: string): { owner: string; repo: string } {
  const clean = (full || "").trim().replace(/^\/+|\/+$/g, "")
  const idx = clean.lastIndexOf("/")
  if (idx <= 0 || idx >= clean.length - 1) return { owner: "", repo: clean }
  return { owner: clean.slice(0, idx), repo: clean.slice(idx + 1) }
}

export default function PRPage() {
  const [hostLocale] = useSignal<string>("locale")
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const [surfaceWidth] = useSignal<number>("surfaceWidth")
  const th = () => themeSig() || defaultTheme
  const copy = createMemo(() => copyForLocale(hostLocale()))

  const cached = loadPRCache()
  const [selectedId, setSelectedId] = createSignal<string>(cached?.selectedItemId || "")
  const [hasAccounts, setHasAccounts] = createSignal<boolean>((cached?.items?.length || 0) > 0)
  const [detail, setDetail] = createSignal<PRDetailResponse | null>(null)
  const [meta, setMeta] = createSignal<PRDetailMeta | null>(null)
  const [loading, setLoading] = createSignal<boolean>(false)
  const [errMsg, setErrMsg] = createSignal<string>("")
  const [activeTab, setActiveTab] = createSignal<number>(0) // 0=overview, 1=files, 2=checks
  const [reviewBody, setReviewBody] = createSignal<string>("")
  const [submitting, setSubmitting] = createSignal<boolean>(false)
  const [chatOpen, setChatOpen] = createSignal<boolean>(false)
  const [chatWidth, setChatWidth] = createSignal<number>(340)

  let detailGen = 0

  const loadDetail = async (id: string, forceRefresh: boolean) => {
    const target = id.trim()
    if (!target) {
      setDetail(null)
      setMeta(null)
      return
    }
    const gen = ++detailGen
    setLoading(true)
    setErrMsg("")
    try {
      const det = (await PlumeHost.rpc("pr.detail", {
        itemId: target,
        refresh: forceRefresh,
      })) as PRDetailResponse
      if (gen !== detailGen) return
      setDetail(det)
      setHasAccounts(true)

      const acctId = det?.item?.meta?.accountId || ""
      const { owner, repo } = splitOwnerRepo(det?.item?.repo || "")
      if (acctId && owner && repo && (det?.item?.number || 0) > 0) {
        try {
          const m = (await PlumeHost.rpc("pr.detail_meta", {
            accountId: acctId,
            owner,
            repo,
            number: det.item.number,
          })) as PRDetailMeta
          if (gen === detailGen) setMeta(m)
        } catch {
          // 元数据为增强展示，失败不影响主详情阅读
        }
      }
    } catch (e: any) {
      if (gen === detailGen) {
        setErrMsg(String(e?.message ?? e))
      }
    } finally {
      if (gen === detailGen) setLoading(false)
    }
  }

  const bootstrap = async () => {
    try {
      const list = (await PlumeHost.rpc("pr.list", { limit: 200, refresh: false })) as PRListResponse
      const items: PRItem[] = Array.isArray(list?.items) ? list.items : []
      setHasAccounts(items.length > 0 || !(list?.emptyHint || "").includes("账号") && !(list?.emptyHint || "").toLowerCase().includes("no code hosting"))
      const pick = list?.selectedItemId || selectedId() || items[0]?.id || ""
      if (pick) {
        setSelectedId(pick)
        await loadDetail(pick, false)
      }
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    }
  }

  setTimeout(() => {
    void bootstrap()
  }, 0)

  onEvent("pr.selected", (payload: any) => {
    const id = String(payload?.itemId || "").trim()
    if (!id) return
    setSelectedId(id)
    setActiveTab(0)
    setReviewBody("")
    void loadDetail(id, false)
  })

  onEvent("pr.updated", (payload: any) => {
    const cur = selectedId()
    const changed = String(payload?.itemId || "").trim()
    if (cur && (!changed || changed === cur)) {
      void loadDetail(cur, false)
    } else if (!cur) {
      void bootstrap()
    }
  })

  onEvent("pr.accounts.changed", () => {
    void bootstrap()
  })

  const handleToggleRead = async () => {
    const det = detail()
    if (!det?.item?.id) return
    try {
      const resp = (await PlumeHost.rpc("pr.action", {
        itemId: det.item.id,
        actionId: "toggle_read",
      })) as PRActionResponse
      if (typeof resp?.unread === "boolean") {
        setDetail({ ...det, item: { ...det.item, unread: resp.unread } })
      }
    } catch (e: any) {
      PlumeHost.notify(String(e?.message ?? e), "error")
    }
  }

  const handleOpenBrowser = () => {
    const u = detail()?.item?.url
    if (!u) return
    void PlumeHost.openExternal(u)
  }

  const handleReviewWithAgent = async () => {
    const det = detail()
    if (!det?.item?.id) return
    setChatOpen(true)
    try {
      const resp = (await PlumeHost.rpc("pr.action", {
        itemId: det.item.id,
        actionId: "review_with_agent",
      })) as PRActionResponse
      const prompt = (resp?.promptText || resp?.draftText || "").trim()
      if (!prompt) return
      // 给右侧 PlumeChatPane 一帧完成挂载，再投递结构化审查提示词。
      setTimeout(() => {
        void (async () => {
          try {
            const ok = await PlumeHost.sendToChatPane(ASSISTANT_SCOPE_KEY, prompt)
            if (ok) {
              PlumeHost.notify(copy().sentToAssistant, "info")
            }
          } catch {
            // 若未落在直接点击手势内，保持助手抽屉打开供用户手动发送
          }
        })()
      }, 60)
    } catch (e: any) {
      PlumeHost.notify(String(e?.message ?? e), "error")
    }
  }

  const handleSubmitReview = async (actionId: "comment" | "approve" | "request_changes") => {
    const det = detail()
    if (!det?.item?.id || submitting()) return
    const body = reviewBody().trim()
    if (actionId === "comment" && !body) {
      PlumeHost.notify(copy().reviewCommentRequired, "warning")
      return
    }
    if (actionId === "request_changes" && !body) {
      PlumeHost.notify(copy().reviewReasonRequired, "warning")
      return
    }
    setSubmitting(true)
    try {
      await PlumeHost.rpc("pr.action", {
        itemId: det.item.id,
        actionId,
        body,
      })
      setReviewBody("")
      PlumeHost.notify(copy().reviewSubmitted, "success")
      await loadDetail(det.item.id, true)
    } catch (e: any) {
      PlumeHost.notify(String(e?.message ?? e), "error")
    } finally {
      setSubmitting(false)
    }
  }

  const mainContentWidth = createMemo(() => {
    const w = surfaceWidth() || 1000
    return chatOpen() ? Math.max(420, w - chatWidth() - 12) : w
  })

  const tabLabels = createMemo(() => {
    const c = copy()
    const det = detail()
    const fCnt = det ? det.totalFiles || det.files?.length || 0 : 0
    const chCnt = det ? (det.checks?.length || 0) + (meta()?.commits?.length || 0) : 0
    return `${c.tabOverview},${c.tabFiles} (${fCnt}),${c.tabChecks} (${chCnt})`
  })

  return (
    <Row style={{ width: "fill", height: "fill", background: () => th().shell }}>
      <Column style={{ grow: 1, minWidth: 0, height: "fill" }}>
        <Show when={() => !selectedId() && !loading()}>
          <Box style={{ width: "fill", grow: 1, align: "center", justify: "center", padding: [24, 24, 24, 24] }}>
            <PlumeEmptyState
              key="pr-empty"
              icon="git-pull-request"
              title={() => (hasAccounts() ? copy().emptySelectTitle : copy().emptyAccountsTitle)}
              subtitle={() => (hasAccounts() ? copy().emptySelectSub : copy().emptyAccountsSub)}
              actionLabel={() => (hasAccounts() ? "" : copy().openSettingsBtn)}
              actionTone="primary"
              onAction={() => void PlumeHost.rpcWithGesture("pr.open_settings", {})}
            />
          </Box>
        </Show>

        <Show when={() => selectedId() !== ""}>
          <Show when={() => errMsg() !== ""}>
            <Box style={{ width: "fill", padding: [12, 16, 0, 16], noShrink: true }}>
              <PlumeCallout tone="danger" text={errMsg} />
            </Box>
          </Show>

          <Show when={() => detail() === null && loading()}>
            <Box style={{ width: "fill", grow: 1, align: "center", justify: "center" }}>
              <Text style={{ fontSize: 13, color: () => th().inkMuted }}>{() => copy().loading}</Text>
            </Box>
          </Show>

          <Show when={() => detail() !== null}>
            {() => {
              const det = () => detail()!
              const item = () => det().item
              return (
                <Column style={{ width: "fill", height: "fill" }}>
                  <Column
                    style={{
                      width: "fill",
                      padding: [12, 16, 10, 16],
                      gap: 8,
                      borderWidth: [0, 0, 1, 0],
                      borderColor: () => th().lineSoft,
                      noShrink: true,
                    }}
                  >
                    <Row style={{ width: "fill", align: "center", gap: 8 }}>
                      <Text
                        style={{
                          grow: 1,
                          minWidth: 0,
                          fontSize: 16,
                          fontWeight: "semibold",
                          color: () => th().ink,
                        }}
                      >
                        {() => `${item().title} #${item().number || 0}`}
                      </Text>
                      <Show when={() => Boolean(item().draft)}>
                        <PlumeBadge text={() => copy().draftBadge} tone="neutral" />
                      </Show>
                      <Show when={() => Boolean(meta()?.mergeable)}>
                        <PlumeBadge
                          text={() =>
                            meta()?.mergeable === "conflicting"
                              ? copy().mergeableConflict
                              : copy().mergeableClean
                          }
                          tone={() => (meta()?.mergeable === "conflicting" ? "danger" : "success")}
                        />
                      </Show>
                    </Row>

                    <Row style={{ width: "fill", align: "center", gap: 8, wrap: true }}>
                      <Text style={{ fontSize: 12, color: () => th().inkMuted }}>
                        {() => `${item().repo || ""} · @${item().author || ""}`}
                      </Text>
                      <Show when={() => Boolean(item().branchHead || item().branchBase)}>
                        <Box
                          style={{
                            padding: [2, 7, 2, 7],
                            radius: 5,
                            background: () => th().card,
                          }}
                        >
                          <Text style={{ fontSize: 11.5, color: () => th().inkMuted }}>
                            {() => `${item().branchHead || "?"} → ${item().branchBase || "?"}`}
                          </Text>
                        </Box>
                      </Show>
                      <Show when={() => Boolean(item().updatedAtUnix)}>
                        <Text style={{ fontSize: 11.5, color: () => th().inkFaint }}>
                          {() => formatRelTime(item().updatedAtUnix || 0, copy().isEn)}
                        </Text>
                      </Show>
                      <Spacer />
                      <PlumeButton
                        key="pr-act-agent"
                        text={() => copy().reviewWithAgent}
                        icon="sparkles"
                        tone="primary"
                        size="xs"
                        onClick={() => void handleReviewWithAgent()}
                      />
                      <PlumeButton
                        key="pr-act-chat"
                        text={() => copy().assistantToggle}
                        icon="message-square"
                        tone={() => (chatOpen() ? "secondary" : "ghost")}
                        size="xs"
                        onClick={() => setChatOpen(!chatOpen())}
                      />
                      <PlumeIconButton
                        key="pr-act-read"
                        icon={() => (item().unread ? "eye" : "eye-off")}
                        size={26}
                        iconSize={13}
                        tooltip={() => (item().unread ? copy().markRead : copy().markUnread)}
                        onClick={() => void handleToggleRead()}
                      />
                      <Show when={() => Boolean(item().url)}>
                        <PlumeIconButton
                          key="pr-act-browser"
                          icon="external-link"
                          size={26}
                          iconSize={13}
                          tooltip={() => copy().openInBrowser}
                          onClick={handleOpenBrowser}
                        />
                      </Show>
                      <PlumeIconButton
                        key="pr-act-refresh"
                        icon="refresh-cw"
                        size={26}
                        iconSize={13}
                        tooltip={() => copy().refresh}
                        disabled={loading}
                        onClick={() => void loadDetail(item().id, true)}
                      />
                    </Row>

                    <Row style={{ width: "fill", align: "center", gap: 8 }}>
                      <PlumeSegmented
                        key="pr-detail-tabs"
                        labels={tabLabels}
                        selected={activeTab}
                        compact
                        onChange={(idx: number) => setActiveTab(idx)}
                      />
                    </Row>
                  </Column>

                  <Show when={() => activeTab() === 0}>
                    <PlumeScrollView key="pr-ov-scroll" style={{ width: "fill", grow: 1, minHeight: 0 }}>
                      <Column style={{ width: "fill", padding: [14, 16, 24, 16], gap: 14 }}>
                        <PlumeCallout tone="info" text={() => copy().untrustedNotice} />

                        <Show when={() => (meta()?.labels?.length || 0) > 0 || (meta()?.reviewers?.length || 0) > 0}>
                          <Row style={{ width: "fill", gap: 12, wrap: true, align: "center" }}>
                            <Show when={() => (meta()?.labels?.length || 0) > 0}>
                              <Row style={{ gap: 6, align: "center", wrap: true }}>
                                <Text style={{ fontSize: 11.5, color: () => th().inkFaint }}>
                                  {() => copy().labelsTitle}
                                </Text>
                                <For each={() => meta()?.labels || []} keyFn={(lb: string) => lb}>
                                  {(lb: string) => <PlumeBadge text={lb} tone="neutral" />}
                                </For>
                              </Row>
                            </Show>
                            <Show when={() => (meta()?.reviewers?.length || 0) > 0}>
                              <Row style={{ gap: 6, align: "center", wrap: true }}>
                                <Text style={{ fontSize: 11.5, color: () => th().inkFaint }}>
                                  {() => copy().reviewersTitle}
                                </Text>
                                <For each={() => meta()?.reviewers || []} keyFn={(rv: PRDetailMetaReviewer) => rv.login}>
                                  {(rv: PRDetailMetaReviewer) => (
                                    <PlumeBadge
                                      text={`@${rv.login}`}
                                      tone={
                                        rv.state === "APPROVED"
                                          ? "success"
                                          : rv.state === "CHANGES_REQUESTED"
                                            ? "warning"
                                            : "neutral"
                                      }
                                    />
                                  )}
                                </For>
                              </Row>
                            </Show>
                          </Row>
                        </Show>

                        <PlumeCard padX={14} padY={12} style={{ width: "fill" }}>
                          <Show when={() => Boolean((det().body || "").trim())}>
                            <PlumeMarkdown source={() => det().body || ""} />
                          </Show>
                          <Show when={() => !(det().body || "").trim()}>
                            <Text style={{ fontSize: 12.5, color: () => th().inkFaint }}>
                              {() => copy().noDescription}
                            </Text>
                          </Show>
                        </PlumeCard>

                        <Column style={{ width: "fill", gap: 8 }}>
                          <Text style={{ fontSize: 13, fontWeight: "semibold", color: () => th().ink }}>
                            {() => `${copy().commentsTitle} (${det().comments?.length || 0})`}
                          </Text>

                          <Show when={() => (det().comments?.length || 0) === 0}>
                            <Text style={{ fontSize: 12.5, color: () => th().inkFaint }}>
                              {() => copy().noComments}
                            </Text>
                          </Show>

                          <For each={() => det().comments || []} keyFn={(c: PRCommentItem) => c.id}>
                            {(c: PRCommentItem) => (
                              <PlumeCard padX={12} padY={10} gap={6} style={{ width: "fill" }}>
                                <Row style={{ width: "fill", align: "center", gap: 8 }}>
                                  <Text style={{ fontSize: 12, fontWeight: "semibold", color: () => th().ink }}>
                                    {`@${c.author || "unknown"}`}
                                  </Text>
                                  <Show when={() => Boolean(c.path)}>
                                    <Text style={{ fontSize: 11, color: () => th().accent }}>
                                      {c.line ? `${c.path}:${c.line}` : c.path || ""}
                                    </Text>
                                  </Show>
                                  <Spacer />
                                  <Show when={() => Boolean(c.createdAtUnix)}>
                                    <Text style={{ fontSize: 11, color: () => th().inkFaint }}>
                                      {() => formatRelTime(c.createdAtUnix || 0, copy().isEn)}
                                    </Text>
                                  </Show>
                                </Row>
                                <PlumeMarkdown source={c.body} />
                              </PlumeCard>
                            )}
                          </For>
                        </Column>

                        <PlumeCard padX={14} padY={12} gap={10} style={{ width: "fill" }}>
                          <Text style={{ fontSize: 13, fontWeight: "semibold", color: () => th().ink }}>
                            {() => copy().reviewSectionTitle}
                          </Text>
                          <PlumeTextField
                            key="pr-rev-body"
                            value={reviewBody}
                            multiline
                            minLines={3}
                            maxLines={8}
                            placeholder={() => copy().reviewPlaceholder}
                            onChange={(v: string) => setReviewBody(v)}
                          />
                          <Row style={{ width: "fill", gap: 8, align: "center" }}>
                            <Spacer />
                            <PlumeButton
                              key="pr-btn-comment"
                              text={() => copy().btnComment}
                              tone="outline"
                              size="sm"
                              disabled={submitting}
                              onClick={() => void handleSubmitReview("comment")}
                            />
                            <PlumeButton
                              key="pr-btn-reqchg"
                              text={() => copy().btnRequestChanges}
                              tone="danger"
                              size="sm"
                              disabled={submitting}
                              onClick={() => void handleSubmitReview("request_changes")}
                            />
                            <PlumeButton
                              key="pr-btn-approve"
                              text={() => copy().btnApprove}
                              tone="primary"
                              size="sm"
                              disabled={submitting}
                              onClick={() => void handleSubmitReview("approve")}
                            />
                          </Row>
                        </PlumeCard>
                      </Column>
                    </PlumeScrollView>
                  </Show>

                  <Show when={() => activeTab() === 1}>
                    <PRDiffSection
                      prId={() => item().id}
                      detail={det}
                      surfaceWidth={mainContentWidth}
                      copy={copy}
                      th={th}
                    />
                  </Show>

                  <Show when={() => activeTab() === 2}>
                    <PlumeScrollView key="pr-chk-scroll" style={{ width: "fill", grow: 1, minHeight: 0 }}>
                      <Column style={{ width: "fill", padding: [14, 16, 24, 16], gap: 16 }}>
                        <Column style={{ width: "fill", gap: 8 }}>
                          <Text style={{ fontSize: 13, fontWeight: "semibold", color: () => th().ink }}>
                            {() => `${copy().checksTitle} (${det().checks?.length || 0})`}
                          </Text>
                          <Show when={() => (det().checks?.length || 0) === 0}>
                            <Text style={{ fontSize: 12.5, color: () => th().inkFaint }}>
                              {() => copy().noChecks}
                            </Text>
                          </Show>
                          <For each={() => det().checks || []} keyFn={(ch: PRCheckItem) => `${ch.name}-${ch.status}`}>
                            {(ch: PRCheckItem) => (
                              <Row
                                style={{
                                  width: "fill",
                                  padding: [8, 12, 8, 12],
                                  gap: 8,
                                  align: "center",
                                  radius: () => th().radiusBtn,
                                  background: () => th().card,
                                }}
                              >
                                <Box
                                  style={{
                                    width: 7,
                                    height: 7,
                                    radius: 99,
                                    noShrink: true,
                                    background: () => checkDotColor(ch.conclusion || ch.status, th()),
                                  }}
                                />
                                <Text style={{ grow: 1, minWidth: 0, fontSize: 12.5, color: () => th().ink }}>
                                  {ch.name}
                                </Text>
                                <Text style={{ fontSize: 11.5, color: () => th().inkMuted }}>
                                  {ch.conclusion || ch.status}
                                </Text>
                                <Show when={() => Boolean(ch.url)}>
                                  <PlumeIconButton
                                    key={`pr-chk-url-${ch.name}`}
                                    icon="external-link"
                                    size={22}
                                    iconSize={12}
                                    onClick={() => ch.url && void PlumeHost.openExternal(ch.url)}
                                  />
                                </Show>
                              </Row>
                            )}
                          </For>
                        </Column>

                        <Column style={{ width: "fill", gap: 8 }}>
                          <Text style={{ fontSize: 13, fontWeight: "semibold", color: () => th().ink }}>
                            {() => `${copy().commitsTitle} (${meta()?.commits?.length || 0})`}
                          </Text>
                          <Show when={() => (meta()?.commits?.length || 0) === 0}>
                            <Text style={{ fontSize: 12.5, color: () => th().inkFaint }}>
                              {() => copy().noCommits}
                            </Text>
                          </Show>
                          <For each={() => meta()?.commits || []} keyFn={(cm: PRDetailMetaCommit) => cm.sha}>
                            {(cm: PRDetailMetaCommit) => (
                              <Row
                                style={{
                                  width: "fill",
                                  padding: [8, 12, 8, 12],
                                  gap: 10,
                                  align: "center",
                                  radius: () => th().radiusBtn,
                                  background: () => th().card,
                                }}
                              >
                                <Box
                                  style={{
                                    padding: [2, 6, 2, 6],
                                    radius: 4,
                                    noShrink: true,
                                    background: () => withAlpha(th().accent, th().dark ? 0.2 : 0.1),
                                  }}
                                >
                                  <Text style={{ fontSize: 11, color: () => th().accent }}>
                                    {(cm.sha || "").slice(0, 7)}
                                  </Text>
                                </Box>
                                <Text
                                  style={{
                                    grow: 1,
                                    minWidth: 0,
                                    fontSize: 12.5,
                                    singleLine: true,
                                    color: () => th().ink,
                                  }}
                                >
                                  {cm.message}
                                </Text>
                                <Text style={{ fontSize: 11.5, color: () => th().inkMuted, noShrink: true }}>
                                  {cm.author}
                                </Text>
                              </Row>
                            )}
                          </For>
                        </Column>
                      </Column>
                    </PlumeScrollView>
                  </Show>
                </Column>
              )
            }}
          </Show>
        </Show>
      </Column>

      <Show when={chatOpen}>
        <PlumeResizer
          key="pr-chat-resizer"
          axis="x"
          edge="left"
          value={chatWidth}
          min={280}
          max={560}
          defaultSize={340}
          invert
          onChange={(v: number) => setChatWidth(v)}
        />
        <Column
          style={{
            width: chatWidth,
            height: "fill",
            borderWidth: [0, 0, 0, 1],
            borderColor: () => th().lineSoft,
            noShrink: true,
          }}
        >
          <PlumeChatPane
            key="pr-assistant-pane"
            scopeKey={ASSISTANT_SCOPE_KEY}
            title={() => copy().assistantTitle}
            placeholder={() => copy().assistantPlaceholder}
            readOnly={false}
          />
        </Column>
      </Show>
    </Row>
  )
}

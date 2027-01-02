import { Box, Column, For, Row, Show, Spacer, Text, createMemo, createSignal } from "mygo/ui"
import {
  PlumeActionRow,
  PlumeAttachments,
  PlumeButton,
  PlumeComposer,
  PlumeComposerSlot,
  PlumeComposerToolButton,
  PlumeCopyButton,
  PlumeGrowingReply,
  PlumeIcon,
  PlumeIconButton,
  PlumeMarkdown,
  PlumeTurnTools,
  PlumeVirtualList,
} from "mygo/go"
import { BotAvatar } from "./Avatars"
import { copyOf, failText, fmt, formatClock, userCopyPayload } from "./i18n"
import { BotsStore, GroupConvState } from "./store"
import { avatarAssetRef, projectTitle, useFontSize, useLocale, useTheme, withAlpha } from "./theme"
import {
  AUTHOR_SYSTEM,
  AUTHOR_USER,
  GroupMessage,
  JOB_FAILED,
  JOB_QUEUED,
  JOB_RUNNING,
  JOB_STOPPED,
  NOTICE_PROJECT_ADDED,
  NOTICE_PROJECT_SUGGEST,
  ROUTE_FAILED,
  ROUTE_INTERRUPTED,
  ROUTE_JUDGING,
  ROUTE_PICKED,
  ROUTE_SELF,
  ROUTE_STOPPED,
  ROUTE_TIMED_OUT,
  ROUTE_UNSURE,
  ReplyJob,
  visibleMsg,
} from "./types"

function ReplyStatusNote(props: {
  store: BotsStore
  conv: GroupConvState
  msg: GroupMessage
  keyPrefix: string
}) {
  const th = useTheme()
  const locale = useLocale()
  const c = () => copyOf(locale())
  const [retrying, setRetrying] = createSignal(false)
  const [retryErr, setRetryErr] = createSignal("")

  const isFailed = () => props.msg.status === JOB_FAILED
  const isSuperseded = () => props.conv.superseded(props.msg)
  const canRetryNow = () => props.store.canRetry(props.conv, props.msg)

  return (
    <Box style={{ width: "100%", paddingTop: 4 }}>
      <Show when={() => !isFailed()}>
        <Text style={() => ({ fontSize: 12, color: th().inkFaint })}>
          {() => c().replyStopped}
        </Text>
      </Show>

      <Show when={() => isFailed() && isSuperseded()}>
        <Text style={() => ({ fontSize: 12, color: th().inkFaint })}>
          {() => failText(props.msg, c())}
        </Text>
      </Show>

      <Show when={() => isFailed() && !isSuperseded()}>
        <Column
          style={() => ({
            width: "100%",
            maxWidth: 560,
            paddingTop: 10,
            paddingBottom: 10,
            paddingLeft: 14,
            paddingRight: 14,
            gap: 6,
            borderRadius: th().rCard,
            backgroundColor: withAlpha(th().danger, 0.06),
            borderWidth: 1,
            borderColor: withAlpha(th().danger, 0.28),
          })}
        >
          <Row style={{ width: "100%", gap: 10, alignItems: "center" }}>
            <PlumeIcon name="circle-alert" size={15} tone="danger" />
            <Text style={() => ({ flexGrow: 1, minWidth: 0, fontSize: 13, color: th().ink })}>
              {() => failText(props.msg, c())}
            </Text>
            <Show when={canRetryNow}>
              <PlumeIconButton
                key={`${props.keyPrefix}-retry`}
                icon="rotate-ccw"
                label={() => c().commonRetry}
                tooltip={() => c().commonRetry}
                size={22}
                iconSize={12}
                disabled={() => retrying()}
                onClick={() => {
                  if (retrying()) return
                  setRetrying(true)
                  setRetryErr("")
                  void props.conv
                    .retry(props.msg.seq)
                    .catch((err: any) =>
                      setRetryErr(fmt(c().retryFailed, { error: String(err?.message || err) })),
                    )
                    .finally(() => setRetrying(false))
                }}
              />
            </Show>
          </Row>
          <Show when={() => retryErr() !== ""}>
            <Text style={() => ({ fontSize: 12, color: th().danger })}>{() => retryErr()}</Text>
          </Show>
        </Column>
      </Show>
    </Box>
  )
}

export function GroupTimeline(props: {
  store: BotsStore
  groupId: () => string
  conv: () => GroupConvState
}) {
  const th = useTheme()
  const locale = useLocale()
  const fontSize = useFontSize()
  const c = () => copyOf(locale())

  const visibleMessages = createMemo(() => props.conv().msgs().filter(visibleMsg))

  const liveJobs = createMemo(() => {
    const cv = props.conv()
    const committedSeqs = new Set(cv.msgs().map((m) => m.seq))
    const out: ReplyJob[] = []
    for (const r of cv.rounds()) {
      for (const j of r.jobs || []) {
        if (j.replySeq && committedSeqs.has(j.replySeq)) continue
        if (j.state === JOB_RUNNING || (j.state === JOB_QUEUED && !j.merge)) {
          out.push(j)
        }
      }
    }
    return out
  })

  const latestRouteText = createMemo(() => {
    const cv = props.conv()
    const rs = cv.rounds()
    if (rs.length === 0) return ""
    const rt = rs[rs.length - 1].route
    if (!rt || rt.state !== ROUTE_JUDGING) return ""
    const ownerName = props.store.botName(rt.owner) || c().formerMember
    return fmt(c().routeJudging, { name: ownerName })
  })

  const queuedNamesText = createMemo(() => {
    const cv = props.conv()
    const ids = cv.mergeQueuedBotIDs()
    if (ids.length === 0) return ""
    const names = ids
      .map((id) => props.store.botName(id))
      .filter((n) => n !== "")
      .join(c().nameSeparator)
    return names ? fmt(c().queued, { names }) : ""
  })

  const buildEditMentionsJson = () => {
    const g = props.store.groupById(props.groupId())
    if (!g) return "[]"
    const items: any[] = [
      {
        key: "everyone",
        name: c().everyoneMention,
        description: c().everyoneDesc,
        icon: "users",
      },
    ]
    for (const b of props.store.groupBots(g)) {
      items.push({
        key: b.id,
        name: b.name,
        description: b.description || "",
        avatarRef: avatarAssetRef(b.avatar),
      })
    }
    return JSON.stringify(items)
  }

  const projectDisplayName = (dir: string, fallback: string): string => {
    const g = props.store.groupById(props.groupId())
    const known = props.store.projects()
    if (g) {
      const hit = (g.projects || []).find((p) => p.dir === dir)
      if (hit) return projectTitle(hit, known)
    }
    return projectTitle({ dir, name: fallback }, known)
  }

  const isEmpty = () =>
    props.conv().loaded() && visibleMessages().length === 0 && liveJobs().length === 0

  return (
    <Box style={{ flexGrow: 1, minHeight: 0, width: "100%" }}>
      <Show when={isEmpty}>
        <Column
          style={{
            width: "100%",
            height: "100%",
            alignItems: "center",
            justifyContent: "center",
            padding: 32,
          }}
        >
          <Row style={{ gap: 6, align: "center", justify: "center", wrap: true, maxWidth: 480 }}>
            <For
              each={() => {
                const g = props.store.groupById(props.groupId())
                return g ? props.store.groupBots(g).map((b) => b.id) : []
              }}
              keyFn={(id) => id}
            >
              {(id) => (
                <Column
                  onClick={() => props.conv().mention(id)}
                  style={() => ({
                    width: 92,
                    padding: [12, 8, 10, 8],
                    gap: 8,
                    align: "center",
                    radius: th().rCard,
                    cursor: "pointer",
                    hover: { background: withAlpha(th().ink, th().dark ? 0.06 : 0.035) },
                  })}
                >
                  <BotAvatar
                    avatar={() => props.store.botById(id)?.avatar || "fox"}
                    size={44}
                    keyPrefix={`bots-gempty-${id}`}
                  />
                  <Text
                    style={() => ({
                      fontSize: 12.5,
                      color: th().ink,
                      singleLine: true,
                      maxWidth: 76,
                      textAlign: "center",
                    })}
                  >
                    {() => props.store.botName(id)}
                  </Text>
                </Column>
              )}
            </For>
          </Row>
          <Text style={() => ({ fontSize: 13, color: th().inkMuted, marginTop: 14 })}>
            {() => c().groupEmpty}
          </Text>
        </Column>
      </Show>

      <Show when={() => !isEmpty()}>
        <PlumeVirtualList
          key={`bots-gtl-${props.groupId()}`}
          followEnd={true}
          showBackToBottom={true}
          edgeFade="deep"
          showBarOnHover={true}
          paddingTop={18}
          paddingBottom={24}
          itemCount={() => visibleMessages().length + liveJobs().length + 2}
          estimatedRowHeight={88}
          style={{ width: "100%", height: "100%" }}
        >
          <Row style={{ width: "100%", justifyContent: "center" }}>
            <Column
              style={{
                flexGrow: 1,
                minWidth: 0,
                maxWidth: 760,
                paddingLeft: 20,
                paddingRight: 20,
                gap: 16,
              }}
            >
              <For each={() => visibleMessages()} keyFn={(m) => String(m.seq)}>
                {(m) => {
                  const key = `bots-msg-${props.groupId()}-${m.seq}`

                  if (m.author === AUTHOR_SYSTEM) {
                    const pName = () =>
                      projectDisplayName(m.noticeArg || m.project || "", m.text || m.noticeArg || "")
                    return (
                      <Column style={{ width: "fill", align: "center", gap: 8, padding: [4, 0] }}>
                        <Show when={() => m.notice === NOTICE_PROJECT_ADDED}>
                          <Text style={() => ({ fontSize: 12, color: th().inkMuted, textAlign: "center" })}>
                            {() => fmt(c().noticeProjectAdded, { name: pName() })}
                          </Text>
                        </Show>
                        <Show when={() => m.notice === NOTICE_PROJECT_SUGGEST}>
                          <Column style={{ width: "fill", align: "center", gap: 8 }}>
                            <Text style={() => ({ fontSize: 12, color: th().inkMuted, textAlign: "center" })}>
                              {() => fmt(c().noticeProjectSuggest, { name: pName() })}
                            </Text>
                            <Show when={() => props.conv().asking(m.seq)}>
                              <Row style={{ gap: 8, align: "center" }}>
                                <PlumeButton
                                  key={`${key}-proj-yes`}
                                  text={() => c().noticeProjectAccept}
                                  tone="primary"
                                  size="sm"
                                  onClick={() => props.conv().confirmProject(m.seq, true)}
                                />
                                <PlumeButton
                                  key={`${key}-proj-no`}
                                  text={() => c().noticeProjectDecline}
                                  tone="outline"
                                  size="sm"
                                  onClick={() => props.conv().confirmProject(m.seq, false)}
                                />
                              </Row>
                            </Show>
                          </Column>
                        </Show>
                      </Column>
                    )
                  }

                  if (m.author === AUTHOR_USER) {
                    const isEditing = () => props.conv().editSeq() === m.seq
                    const [userHover, setUserHover] = createSignal(false)
                    return (
                      <Column style={{ width: "fill", align: "end", padding: [0, 0, 0, 64] }}>
                        <Show when={isEditing}>
                          <Column style={{ width: "fill", gap: 6, align: "end" }}>
                            <Show when={() => props.conv().editAtts().length > 0}>
                              <PlumeAttachments
                                key={`${key}-edit-att`}
                                paths={() => JSON.stringify(props.conv().editAtts())}
                              />
                            </Show>
                            <PlumeComposer
                              key={`${key}-edit-cmp`}
                              value={() => props.conv().editDraft()}
                              label={() => c().chatEditMessageLabel}
                              autoFocus={true}
                              fontSize={() => fontSize()}
                              maxLines={12}
                              staticSurface={true}
                              leadingSlot={true}
                              trailingSlot={true}
                              mentions={() => buildEditMentionsJson()}
                              mentionsLabel={() => c().groupFieldMembers}
                              canSend={() =>
                                !props.conv().editBusy() &&
                                (props.conv().editDraft().trim() !== "" ||
                                  props.conv().editAtts().length > 0)
                              }
                              sendLabel={() => c().commonSend}
                              sendTooltip={() => c().chatSendShortcut}
                              onChange={(v: string) => props.conv().setEditDraft(v)}
                              onSend={() => props.conv().submitEdit()}
                              onCancel={() => props.conv().cancelEdit()}
                            >
                              <PlumeComposerSlot name="leading">
                                <Show when={() => props.conv().editErr() !== ""}>
                                  <Text style={() => ({ fontSize: 12, color: th().danger })}>
                                    {() => props.conv().editErr()}
                                  </Text>
                                </Show>
                              </PlumeComposerSlot>
                              <PlumeComposerSlot name="trailing">
                                <PlumeComposerToolButton
                                  key={`${key}-edit-cancel`}
                                  icon="x"
                                  label={() => c().commonCancel}
                                  tooltip={() => c().chatCancelShortcut}
                                  disabled={() => props.conv().editBusy()}
                                  onClick={() => props.conv().cancelEdit()}
                                />
                              </PlumeComposerSlot>
                            </PlumeComposer>
                          </Column>
                        </Show>

                        <Show when={() => !isEditing()}>
                          <Column
                            onHover={(h: boolean) => setUserHover(h)}
                            style={{ minWidth: 0, align: "end", gap: 6 }}
                          >
                            <Show when={() => (m.attachments || []).length > 0}>
                              <PlumeAttachments
                                key={`${key}-att`}
                                paths={JSON.stringify(m.attachments || [])}
                              />
                            </Show>
                            <Show when={() => String(m.text || "").trim() !== ""}>
                              <Box
                                style={() => ({
                                  padding: [9, 14],
                                  radius: th().rBubble,
                                  background: th().bubble,
                                })}
                              >
                                <PlumeMarkdown key={`${key}-md`} source={m.text} bubble={true} />
                              </Box>
                            </Show>
                            <PlumeActionRow
                              key={`${key}-acts`}
                              variant="user"
                              hovered={() => userHover()}
                            >
                              <Show when={() => m.at > 0}>
                                <Text style={() => ({ fontSize: 12, color: th().inkFaint })}>
                                  {formatClock(m.at)}
                                </Text>
                              </Show>
                              <PlumeCopyButton
                                key={`${key}-copy`}
                                label={() => c().commonCopy}
                                tooltip={() => c().commonCopy}
                                text={userCopyPayload(m)}
                                actionRow={true}
                              />
                              <Show when={() => props.conv().canEdit(m.seq)}>
                                <PlumeIconButton
                                  key={`${key}-edit`}
                                  icon="pencil"
                                  label={() => c().editAgain}
                                  tooltip={() => c().editAgain}
                                  tone="ghost"
                                  size={24}
                                  iconSize={13}
                                  onClick={() => props.conv().beginEdit(m)}
                                />
                              </Show>
                            </PlumeActionRow>
                          </Column>
                        </Show>
                      </Column>
                    )
                  }

                  // Bot reply message
                  const authorBot = () => props.store.botById(m.author)
                  const [replyHover, setReplyHover] = createSignal(false)
                  const sid = () => props.conv().replySession(m.seq)
                  const matchedJob = () => {
                    for (const r of props.conv().rounds()) {
                      for (const j of r.jobs || []) {
                        if (j.replySeq === m.seq) return j
                      }
                    }
                    return undefined
                  }
                  const relayName = () =>
                    m.by && m.by !== AUTHOR_USER ? props.store.botName(m.by) || c().formerMember : ""
                  return (
                    <Row
                      onHover={(h: boolean) => setReplyHover(h)}
                      style={{ width: "fill", gap: 10, align: "start" }}
                    >
                      <BotAvatar
                        avatar={() => authorBot()?.avatar || "fox"}
                        size={28}
                        keyPrefix={`${key}-av`}
                      />
                      <Column style={{ grow: 1, minWidth: 0, gap: 4 }}>
                        <Row style={{ gap: 8, align: "center", minHeight: 22 }}>
                          <Text
                            style={() => ({
                              fontSize: 13.5,
                              fontWeight: 600,
                              color: th().ink,
                              singleLine: true,
                            })}
                          >
                            {() => authorBot()?.name || c().formerMember}
                          </Text>
                          <Show when={() => Boolean(m.project)}>
                            <Text style={() => ({ fontSize: 12, color: th().inkMuted, singleLine: true })}>
                              {() => `· ${projectDisplayName(m.project || "", m.project || "")}`}
                            </Text>
                          </Show>
                          <Show when={() => relayName() !== ""}>
                            <Text style={() => ({ fontSize: 12, color: th().inkFaint, singleLine: true })}>
                              {() => fmt(c().relayFrom, { name: relayName() })}
                            </Text>
                          </Show>
                          <Show when={() => m.at > 0}>
                            <Text style={() => ({ fontSize: 12, color: th().inkFaint, singleLine: true })}>
                              {formatClock(m.at)}
                            </Text>
                          </Show>
                        </Row>

                        <Show
                          when={() => {
                            const j = matchedJob()
                            return Boolean(sid() && j && (j.startedAt || 0) > 0)
                          }}
                        >
                          <PlumeTurnTools
                            key={`${key}-tools`}
                            sessionId={() => sid()}
                            fromMs={() => matchedJob()?.startedAt || 0}
                            toMs={() => m.at || 0}
                          />
                        </Show>

                        <Show when={() => String(m.text || "").trim() !== ""}>
                          <PlumeMarkdown
                            key={`${key}-md`}
                            sessionId={() => sid()}
                            source={m.text}
                          />
                        </Show>

                        <Show when={() => Boolean(m.status)}>
                          <ReplyStatusNote
                            store={props.store}
                            conv={props.conv()}
                            msg={m}
                            keyPrefix={key}
                          />
                        </Show>

                        <Show when={() => String(m.text || "").trim() !== ""}>
                          <PlumeActionRow
                            key={`${key}-acts`}
                            variant="reply"
                            hovered={() => replyHover()}
                          >
                            <PlumeCopyButton
                              key={`${key}-copy`}
                              label={() => c().commonCopy}
                              tooltip={() => c().commonCopy}
                              text={m.text}
                              actionRow={true}
                            />
                            <Show when={() => Boolean(authorBot())}>
                              <PlumeIconButton
                                key={`${key}-reply`}
                                icon="reply"
                                label={() => fmt(c().replyTo, { name: authorBot()?.name || "" })}
                                tooltip={() => fmt(c().replyTo, { name: authorBot()?.name || "" })}
                                tone="ghost"
                                size={24}
                                iconSize={13}
                                onClick={() => props.conv().mention(m.author)}
                              />
                            </Show>
                          </PlumeActionRow>
                        </Show>
                      </Column>
                    </Row>
                  )
                }}
              </For>

              <For each={() => liveJobs()} keyFn={(j) => `job-${j.id}`}>
                {(job) => {
                  const key = `bots-job-${props.groupId()}-${job.id}`
                  const b = () => props.store.botById(job.botId)
                  const sid = () => job.sessionId || ""
                  const live = () => props.store.liveOf(sid())
                  const isWaiting = () => job.state === JOB_QUEUED && !job.merge
                  return (
                    <Row style={{ width: "100%", gap: 10, alignItems: "flex-start" }}>
                      <BotAvatar
                        avatar={() => b()?.avatar || "fox"}
                        size={28}
                        keyPrefix={`${key}-av`}
                      />
                      <Column style={{ flexGrow: 1, minWidth: 0, gap: 4 }}>
                        <Row style={{ width: "fill", gap: 8, alignItems: "center", minHeight: 24 }}>
                          <Text
                            style={() => ({
                              fontSize: 13.5,
                              fontWeight: 600,
                              color: th().ink,
                            })}
                          >
                            {() => b()?.name || c().formerMember}
                          </Text>
                          <Show when={isWaiting}>
                            <Text style={() => ({ fontSize: 12, color: th().inkFaint })}>
                              {() => c().waitingToReply}
                            </Text>
                          </Show>
                          <Show when={() => !isWaiting() && Boolean(live().awaitingApproval)}>
                            <PlumeButton
                              key={`${key}-approve`}
                              text={() => c().statusAwaiting}
                              tone="soft"
                              size="xs"
                              onClick={() => props.conv().focusRequest(sid())}
                            />
                          </Show>
                          <Show when={() => !isWaiting() && !live().awaitingApproval}>
                            <Text style={() => ({ fontSize: 12, color: th().inkMuted })}>
                              {() => live().activity || c().jobRunning}
                            </Text>
                          </Show>
                          <Spacer />
                          <PlumeIconButton
                            key={`${key}-stop`}
                            icon="stop"
                            label={() => fmt(c().stopOne, { name: b()?.name || c().formerMember })}
                            tooltip={() => fmt(c().stopOne, { name: b()?.name || c().formerMember })}
                            tone="ghost"
                            size={24}
                            iconSize={11}
                            onClick={() => props.conv().stop(job.botId)}
                          />
                        </Row>

                        <Show when={() => !isWaiting() && Boolean(sid() && (job.startedAt || 0) > 0)}>
                          <PlumeTurnTools
                            key={`${key}-tools`}
                            sessionId={() => sid()}
                            fromMs={() => job.startedAt || 0}
                          />
                        </Show>

                        <Show when={() => !isWaiting() && Boolean(live().streamingText)}>
                          <PlumeGrowingReply key={`${key}-grow`} live={true} follow={true}>
                            <PlumeMarkdown
                              key={`${key}-md`}
                              sessionId={() => sid()}
                              source={() => live().streamingText || ""}
                              streaming={true}
                            />
                          </PlumeGrowingReply>
                        </Show>
                      </Column>
                    </Row>
                  )
                }}
              </For>

              <Show when={() => latestRouteText() !== ""}>
                <Row style={{ width: "100%", paddingLeft: 38 }}>
                  <Text style={() => ({ fontSize: 12, color: th().inkFaint })}>
                    {() => latestRouteText()}
                  </Text>
                </Row>
              </Show>

              <Show when={() => queuedNamesText() !== ""}>
                <Row style={{ width: "100%", paddingLeft: 38 }}>
                  <Text style={() => ({ fontSize: 12, color: th().inkFaint })}>
                    {() => queuedNamesText()}
                  </Text>
                </Row>
              </Show>
            </Column>
          </Row>
        </PlumeVirtualList>
      </Show>
    </Box>
  )
}

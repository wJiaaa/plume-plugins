import { Column, Row, Show, Text, createMemo } from "mygo/ui"
import {
  PlumeAttachmentStrip,
  PlumeComposer,
  PlumeComposerSlot,
  PlumeComposerToolButton,
  PlumeHost,
  PlumeModelSelect,
  PlumeRequests,
} from "mygo/go"
import { copyOf, fmt } from "./i18n"
import { BotsStore, GroupConvState } from "./store"
import { avatarAssetRef, useFontSize, useLocale, useTheme } from "./theme"
import { PathPickResult } from "./types"

export function GroupComposer(props: {
  store: BotsStore
  groupId: () => string
  conv: () => GroupConvState
}) {
  const th = useTheme()
  const locale = useLocale()
  const fontSize = useFontSize()
  const c = () => copyOf(locale())

  const group = () => props.store.groupById(props.groupId())

  const mentionsJson = createMemo(() => {
    const g = group()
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
  })

  // Collect every session belonging to this group's members for <PlumeRequests>
  const requestScope = createMemo(() => {
    const g = group()
    const sids: string[] = []
    const sourceMap: Record<string, string> = {}
    if (g) {
      for (const m of g.members || []) {
        const label = props.store.botName(m.botId) || m.botId
        if (m.sessionId) {
          sids.push(m.sessionId)
          sourceMap[m.sessionId] = label
        }
        for (const ms of m.sessions || []) {
          if (ms.sessionId && !sourceMap[ms.sessionId]) {
            sids.push(ms.sessionId)
            sourceMap[ms.sessionId] = label
          }
        }
      }
      for (const r of props.conv().rounds()) {
        for (const j of r.jobs || []) {
          if (j.sessionId && !sourceMap[j.sessionId]) {
            sids.push(j.sessionId)
            sourceMap[j.sessionId] = props.store.botName(j.botId) || j.botId
          }
        }
      }
    }
    return {
      idsJson: JSON.stringify(sids),
      mapJson: JSON.stringify(sourceMap),
    }
  })

  // 输入框里 @ 到了谁；“所有人”返回全部成员。
  const mentioned = createMemo<{ everyone: boolean; ids: string[] }>(() => {
    const g = group()
    const text = props.conv().draft()
    if (!g || !text.includes("@")) return { everyone: false, ids: [] }
    const bots = props.store.groupBots(g)
    if (text.includes("@" + c().everyoneMention) || text.toLowerCase().includes("@everyone")) {
      return { everyone: true, ids: bots.map((b) => b.id) }
    }
    return {
      everyone: false,
      ids: bots.filter((b) => b.name && text.includes("@" + b.name)).map((b) => b.id),
    }
  })

  // 只有一个拍档会回复时，可以就地换它的模型。
  const soloBot = () => {
    const m = mentioned()
    return !m.everyone && m.ids.length === 1 ? props.store.botById(m.ids[0]) : undefined
  }

  const replyHint = createMemo(() => {
    const g = group()
    if (!g) return ""
    if (!props.conv().draft().trim()) return ""
    const m = mentioned()
    if (m.everyone) return c().hintEveryone
    if (m.ids.length > 0) {
      const names = m.ids.map((id) => props.store.botName(id)).join(c().nameSeparator)
      return fmt(c().hintWillReply, { names })
    }
    const ownerName = props.store.botName(g.owner)
    return ownerName ? fmt(c().hintOwner, { name: ownerName }) : ""
  })

  const pickFiles = () => {
    void (PlumeHost as any)
      .pickFiles({ multiple: true })
      .then((res: PathPickResult) => {
        if (res?.status !== "ok" || !Array.isArray(res.paths) || res.paths.length === 0) return
        const cur = props.conv().atts()
        const merged = [...cur]
        for (const p of res.paths) {
          if (p && !merged.includes(p)) merged.push(p)
        }
        props.conv().setAtts(merged)
      })
      .catch(() => {})
  }

  return (
    <Row
      style={{
        width: "100%",
        justifyContent: "center",
        paddingLeft: 16,
        paddingRight: 16,
        paddingBottom: 14,
      }}
    >
      <Column style={{ flexGrow: 1, minWidth: 0, maxWidth: 760, gap: 6 }}>
        <PlumeRequests
          key={`bots-greq-${props.groupId()}`}
          sessionIds={() => requestScope().idsJson}
          sourceMap={() => requestScope().mapJson}
          prefer={() => props.conv().want().sessionId}
          focusSeq={() => props.conv().want().seq}
          others={true}
        />

        <PlumeComposer
          key={`bots-gcmp-${props.groupId()}`}
          value={() => props.conv().draft()}
          label={() => fmt(c().groupPlaceholder, { name: group()?.name || "" })}
          placeholder={() => fmt(c().groupPlaceholder, { name: group()?.name || "" })}
          fontSize={() => fontSize()}
          maxLines={10}
          headerSlot={true}
          headerShown={() => props.conv().atts().length > 0}
          leadingSlot={true}
          trailingSlot={true}
          insertText={() => props.conv().insert().text}
          insertSeq={() => props.conv().insert().seq}
          focusSeq={() => props.conv().insert().seq}
          mentions={() => mentionsJson()}
          mentionsLabel={() => c().groupFieldMembers}
          canSend={() =>
            !props.conv().sending() &&
            (props.conv().draft().trim() !== "" || props.conv().atts().length > 0)
          }
          running={() => props.conv().isRunning()}
          sendLabel={() => c().commonSend}
          sendTooltip={() => c().chatSendShortcut}
          stopLabel={() => c().stopAll}
          onChange={(v: string) => props.conv().setDraft(v)}
          onSend={() => props.conv().send()}
          onStop={() => props.conv().stop("")}
        >
          <PlumeComposerSlot name="header">
            <PlumeAttachmentStrip
              key={`bots-gatt-${props.groupId()}`}
              paths={() => JSON.stringify(props.conv().atts())}
              onRemove={(pathToRemove: string) => {
                props.conv().setAtts(props.conv().atts().filter((p) => p !== pathToRemove))
              }}
            />
          </PlumeComposerSlot>
          <PlumeComposerSlot name="leading">
            <PlumeComposerToolButton
              key={`bots-gpick-${props.groupId()}`}
              icon="plus"
              label={() => c().chatAttachFiles}
              tooltip={() => c().chatAttachFiles}
              disabled={() => props.conv().sending()}
              onClick={pickFiles}
            />
          </PlumeComposerSlot>
          <PlumeComposerSlot name="trailing">
            <Row style={{ align: "center", gap: 6, minWidth: 0 }}>
              <Show when={() => replyHint() !== ""}>
                <Text style={() => ({ fontSize: 12, color: th().inkFaint, singleLine: true, maxWidth: 260 })}>
                  {replyHint}
                </Text>
              </Show>
              <Show when={() => Boolean(soloBot())}>
                <PlumeModelSelect
                  key={`bots-gmodel-${props.groupId()}`}
                  compact={true}
                  preferTop={true}
                  align="end"
                  noEngines={true}
                  value={() => soloBot()?.model || ""}
                  onSelect={(next: string) => {
                    const b = soloBot()
                    if (b && next && next !== b.model) void props.store.patchBot({ id: b.id, model: next })
                  }}
                />
              </Show>
            </Row>
          </PlumeComposerSlot>
        </PlumeComposer>

        <Show when={() => props.conv().sendErr() !== ""}>
          <Text style={() => ({ fontSize: 12, color: th().danger, paddingLeft: 6 })}>
            {() => fmt(c().sendFailed, { error: props.conv().sendErr() })}
          </Text>
        </Show>
      </Column>
    </Row>
  )
}

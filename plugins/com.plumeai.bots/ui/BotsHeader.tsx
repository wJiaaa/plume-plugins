import { Box, Row, Show, Spacer, Text } from "mygo/ui"
import { PlumeIconButton } from "mygo/go"
import { AvatarPile, BotAvatar } from "./Avatars"
import { copyOf, fmt } from "./i18n"
import { BotsStore, createBotsStore } from "./store"
import { useFontSize, useLocale, useTheme } from "./theme"
import { TAB_CHAT, TAB_CONFIG, isGroupID } from "./types"

export function BotsHeaderBar(props: { store: BotsStore; hosted?: boolean }) {
  const th = useTheme()
  const locale = useLocale()
  const fontSize = useFontSize()
  const c = () => copyOf(locale())

  const selId = () => props.store.selected()
  const selBot = () => (!isGroupID(selId()) ? props.store.botById(selId()) : undefined)
  const selGroup = () => (isGroupID(selId()) ? props.store.groupById(selId()) : undefined)

  const openConfig = () => {
    props.store.setTab(props.store.tab() === TAB_CONFIG ? TAB_CHAT : TAB_CONFIG)
  }

  return (
    <Show when={() => Boolean(selBot() || selGroup())}>
      <Row
        style={() =>
          props.hosted
            ? {
                grow: 1,
                minWidth: 0,
                height: "fill",
                gap: 6,
                align: "center",
                overflow: "clip",
              }
            : {
                width: "fill",
                height: 40,
                padding: [0, 16],
                gap: 6,
                align: "center",
                noShrink: true,
              }
        }
      >
        <Show when={() => Boolean(selBot())}>
          <Box
            onClick={openConfig}
            style={{ width: 24, height: 24, align: "center", justify: "center", noShrink: true, cursor: "pointer" }}
          >
            <BotAvatar
              avatar={() => selBot()?.avatar || "fox"}
              size={24}
              keyPrefix="bots-hdr-av"
            />
          </Box>
          <Text
            style={() => ({
              fontSize: fontSize(),
              fontWeight: 400,
              color: th().ink,
              shrink: 1,
              minWidth: 0,
              singleLine: true,
            })}
          >
            {() => selBot()?.name || ""}
          </Text>
          <Spacer style={{ minWidth: 4 }} />
          <PlumeIconButton
            key="bots-hdr-cfg-bot"
            icon="settings"
            size={28}
            iconSize={15}
            badge={() => selBot()?.pendingSkills || 0}
            label={() => {
              const pending = selBot()?.pendingSkills || 0
              return pending > 0
                ? fmt(c().tabConfigPending, { count: pending })
                : c().tabConfig
            }}
            tooltip={() => {
              const pending = selBot()?.pendingSkills || 0
              return pending > 0
                ? fmt(c().tabConfigPending, { count: pending })
                : c().tabConfig
            }}
            onClick={openConfig}
          />
        </Show>

        <Show when={() => Boolean(selGroup())}>
          <Box
            onClick={openConfig}
            style={{ align: "center", justify: "center", noShrink: true, cursor: "pointer" }}
          >
            <AvatarPile
              avatars={() => {
                const g = selGroup()
                return g ? props.store.groupBots(g).map((b) => b.avatar) : []
              }}
              size={20}
              ringColor={() => th().bg}
            />
          </Box>
          <Text
            style={() => ({
              fontSize: fontSize(),
              fontWeight: 400,
              color: th().ink,
              shrink: 1,
              minWidth: 0,
              singleLine: true,
            })}
          >
            {() => selGroup()?.name || ""}
          </Text>
          <Text style={() => ({ fontSize: 12, color: th().inkMuted, noShrink: true })}>
            {() =>
              fmt(c().groupMembers, {
                count: (selGroup()?.members || []).length,
              })
            }
          </Text>
          <Spacer style={{ minWidth: 4 }} />
          <PlumeIconButton
            key="bots-hdr-cfg-grp"
            icon="settings"
            size={28}
            iconSize={15}
            label={() => c().tabConfig}
            tooltip={() => c().tabConfig}
            onClick={openConfig}
          />
        </Show>
      </Row>
    </Show>
  )
}

export default function BotsHeaderEntry() {
  const store = createBotsStore()
  if (!store.loaded()) store.requestLoad()
  if (!store.groupsLoaded()) store.requestGroups()
  return <BotsHeaderBar store={store} hosted={true} />
}

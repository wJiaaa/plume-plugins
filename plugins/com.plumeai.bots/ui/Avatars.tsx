import { Box, Column, For, Row, Show, Text, createSignal } from "mygo/ui"
import { PlumeImageRef, PlumePopover, PlumePopoverSlot } from "mygo/go"
import { animalLabel, copyOf } from "./i18n"
import { AVATAR_KEYS, avatarAssetRef, useLocale, useTheme, withAlpha } from "./theme"

export function BotAvatar(props: {
  avatar: () => string
  size: number
  ringColor?: () => string
  ringWidth?: number
  keyPrefix?: string
}) {
  const th = useTheme()
  const rad = props.size / 2
  const rw = props.ringWidth || 0
  return (
    <Box
      style={() => ({
        width: props.size,
        height: props.size,
        borderRadius: rad,
        overflow: "hidden",
        flexShrink: 0,
        backgroundColor: th().bgSoft,
        borderWidth: rw,
        borderColor: rw > 0 ? (props.ringColor ? props.ringColor() : th().bg) : "transparent",
        alignItems: "center",
        justifyContent: "center",
      })}
    >
      <PlumeImageRef
        key={props.keyPrefix ? `${props.keyPrefix}-img` : undefined}
        imageRef={() => avatarAssetRef(props.avatar())}
        width={props.size - rw * 2}
        height={props.size - rw * 2}
        fit="cover"
        fallbackIcon="user"
        fallbackIconSize={Math.max(12, Math.round(props.size * 0.55))}
      />
    </Box>
  )
}

export function AvatarPile(props: {
  avatars: () => string[]
  size: number
  ringColor?: () => string
  ringWidth?: number
  maxShown?: number
}) {
  const th = useTheme()
  const limit = props.maxShown || 3
  const overlap = Math.max(4, Math.round(props.size * 0.28))

  const shown = () => (props.avatars() || []).slice(0, limit)
  const extra = () => Math.max(0, (props.avatars() || []).length - limit)

  return (
    <Row style={{ alignItems: "center", flexShrink: 0 }}>
      <For each={() => shown().map((av, idx) => ({ av, idx }))} keyFn={(x) => `${x.idx}-${x.av}`}>
        {(item) => (
          <Box style={{ marginLeft: item.idx === 0 ? 0 : -overlap }}>
            <BotAvatar
              avatar={() => item.av}
              size={props.size}
              ringWidth={props.ringWidth || 1.5}
              ringColor={() => (props.ringColor ? props.ringColor() : th().bg)}
            />
          </Box>
        )}
      </For>
      <Show when={() => extra() > 0}>
        <Box
          style={() => ({
            marginLeft: -overlap,
            minWidth: props.size,
            height: props.size,
            paddingLeft: 4,
            paddingRight: 4,
            borderRadius: props.size / 2,
            backgroundColor: th().bgSoft,
            borderWidth: 1.5,
            borderColor: props.ringColor ? props.ringColor() : th().bg,
            alignItems: "center",
            justifyContent: "center",
          })}
        >
          <Text style={() => ({ fontSize: 10, fontWeight: 500, color: th().inkMuted })}>
            {() => `+${extra()}`}
          </Text>
        </Box>
      </Show>
    </Row>
  )
}

export function AvatarPickerButton(props: {
  keyPrefix: string
  value: () => string
  usedAvatars: () => string[]
  size?: number
  disabled?: () => boolean
  onSelect: (avatarKey: string) => void
}) {
  const th = useTheme()
  const locale = useLocale()
  const c = () => copyOf(locale())
  const [open, setOpen] = createSignal(false)
  const size = props.size || 52

  const rows: string[][] = []
  for (let i = 0; i < AVATAR_KEYS.length; i += 4) {
    rows.push(AVATAR_KEYS.slice(i, i + 4))
  }

  return (
    <PlumePopover
      key={`${props.keyPrefix}-pop`}
      open={() => open()}
      label={() => c().chooseAvatar}
      placement="bottom"
      align="start"
      width={216}
      customBody={true}
      onClose={() => setOpen(false)}
    >
      <PlumePopoverSlot name="trigger">
        <Box
          onClick={() => {
            if (props.disabled && props.disabled()) return
            setOpen(!open())
          }}
          style={() => ({
            width: size,
            height: size,
            borderRadius: size / 2,
            borderWidth: open() ? 2 : 0,
            borderColor: open() ? th().accent : "transparent",
            alignItems: "center",
            justifyContent: "center",
            cursor: props.disabled && props.disabled() ? "default" : "pointer",
            flexShrink: 0,
          })}
        >
          <BotAvatar avatar={props.value} size={size} keyPrefix={props.keyPrefix} />
        </Box>
      </PlumePopoverSlot>
      <PlumePopoverSlot name="body">
        <Column style={{ padding: 10, gap: 6 }}>
          <Text style={() => ({ fontSize: 12, fontWeight: 500, color: th().inkMuted })}>
            {() => c().chooseAvatar}
          </Text>
          <For each={() => rows.map((r, i) => ({ i, r }))} keyFn={(x) => String(x.i)}>
            {(row) => (
              <Row style={{ gap: 6, justifyContent: "space-between" }}>
                <For each={() => row.r} keyFn={(k) => k}>
                  {(avKey) => {
                    const isSelected = () => props.value() === avKey
                    const isUsed = () =>
                      !isSelected() && (props.usedAvatars() || []).includes(avKey)
                    return (
                      <Box
                        onClick={() => {
                          props.onSelect(avKey)
                          setOpen(false)
                        }}
                        tooltip={() => animalLabel(locale(), avKey)}
                        style={() => ({
                          width: 44,
                          height: 44,
                          borderRadius: 10,
                          alignItems: "center",
                          justifyContent: "center",
                          borderWidth: isSelected() ? 2 : 1,
                          borderColor: isSelected() ? th().accent : "transparent",
                          backgroundColor: isSelected()
                            ? withAlpha(th().accent, 0.1)
                            : "transparent",
                          opacity: isUsed() ? 0.4 : 1,
                          cursor: "pointer",
                        })}
                      >
                        <BotAvatar
                          avatar={() => avKey}
                          size={34}
                          keyPrefix={`${props.keyPrefix}-opt-${avKey}`}
                        />
                      </Box>
                    )
                  }}
                </For>
              </Row>
            )}
          </For>
        </Column>
      </PlumePopoverSlot>
    </PlumePopover>
  )
}

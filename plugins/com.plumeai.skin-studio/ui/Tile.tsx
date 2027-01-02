import { Box, Canvas, Column, Text, createSignal } from "mygo/ui"
import { PlumeContextMenu } from "mygo/go"

type Rect = { x: number; y: number; width: number; height: number }

export interface TileMenuItem {
  id: string
  title: string
  icon: string
  danger?: boolean
}

// 布景和配色共用的一格：只有画面和名字，没有外框。选中时画面外多一圈细环，复制和删除放在右键菜单里。
export function Tile(props: {
  name: () => string
  active: () => boolean
  height: number
  cursor: () => string
  busy: () => boolean
  menu?: () => TileMenuItem[]
  onMenu?: (id: string) => void
  onChoose: () => void
  draw: (p: any, r: Rect) => void
}) {
  const [hovered, setHovered] = createSignal(false)
  const items = () => (props.menu ? props.menu() : [])
  return (
    <PlumeContextMenu
      label={() => props.name()}
      items={() => JSON.stringify(items())}
      disabled={() => props.busy() || items().length === 0}
      onSelect={(id: string) => props.onMenu?.(id)}
      style={{ grow: 1, basis: 0, minWidth: 0 }}
    >
      <Column
        label={() => props.name()}
        onHover={(on: boolean) => setHovered(on)}
        onClick={() => {
          if (!props.busy()) props.onChoose()
        }}
        style={{ width: "fill", gap: 6, cursor: props.cursor() }}
      >
        <Box
          style={{
            width: "fill",
            height: props.height + 8,
            padding: 2,
            radius: 14,
            borderWidth: 2,
            borderColor: () => (props.active() ? "accent" : "transparent"),
          }}
        >
          <Box style={{ width: "fill", height: "fill", radius: 10, overflow: "clip", background: () => (hovered() ? "surfaceHover" : "surface") }}>
            <Canvas style={{ width: "fill", height: "fill", cursor: props.cursor() }} onDraw={(p, r) => props.draw(p, r)} />
          </Box>
        </Box>
        <Text
          style={{
            width: "fill",
            padding: [0, 4],
            fontSize: 12.5,
            singleLine: true,
            fontWeight: () => (props.active() ? "medium" : "regular"),
            color: () => (props.active() || hovered() ? "text" : "textMuted"),
            cursor: props.cursor(),
          }}
        >
          {() => props.name()}
        </Text>
      </Column>
    </PlumeContextMenu>
  )
}

// 不满一行时的占位，保证各行列宽对齐。
export function TilePad() {
  return <Box style={{ grow: 1, basis: 0, minWidth: 0 }} />
}

export function chunk<T>(all: T[], size: number): T[][] {
  const out: T[][] = []
  for (let i = 0; i < all.length; i += size) out.push(all.slice(i, i + size))
  return out
}

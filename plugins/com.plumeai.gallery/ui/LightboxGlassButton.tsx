import { Box, Canvas, createEffect, createPath, createSignal } from "mygo/ui"
import { LB_GLASS_HOVER, LB_WHITE } from "./theme"

export type GlassIconKind =
  | "pencil"
  | "copy"
  | "check"
  | "download"
  | "close"
  | "zoom-in"
  | "zoom-out"
  | "maximize"
  | "chevron-left"
  | "chevron-right"

function drawGlassIcon(
  p: any,
  r: { x: number; y: number; width: number; height: number },
  kind: GlassIconKind,
  color: string,
) {
  const x = r.x
  const y = r.y
  const w = r.width
  const h = r.height
  const cx = x + w / 2
  const cy = y + h / 2
  const stroke = 1.6

  switch (kind) {
    case "close":
      p.line(x + 3.2, y + 3.2, x + w - 3.2, y + h - 3.2, stroke, color)
      p.line(x + w - 3.2, y + 3.2, x + 3.2, y + h - 3.2, stroke, color)
      return
    case "check": {
      const path = createPath().cap("round").join("round")
      path.moveTo(x + 2.5, cy + 0.5).lineTo(cx - 1, y + h - 3.5).lineTo(x + w - 2.5, y + 3.5)
      p.strokePath(path, 1.8, color)
      return
    }
    case "copy":
      p.border(x + 5, y + 5, w - 7, h - 7, color, 1.4, 2)
      p.line(x + 3, y + 3, x + w - 5, y + 3, 1.4, color)
      p.line(x + 3, y + 3, x + 3, y + h - 5, 1.4, color)
      return
    case "download": {
      const path = createPath().cap("round").join("round")
      path.moveTo(cx, y + 2.5).lineTo(cx, y + h - 5)
      path.moveTo(cx - 3.2, y + h - 7.8).lineTo(cx, y + h - 4.6).lineTo(cx + 3.2, y + h - 7.8)
      path.moveTo(x + 2.5, y + h - 2.5).lineTo(x + w - 2.5, y + h - 2.5)
      p.strokePath(path, stroke, color)
      return
    }
    case "pencil": {
      const path = createPath().cap("round").join("round")
      path
        .moveTo(x + 3, y + h - 3)
        .lineTo(x + 4, y + h - 6.5)
        .lineTo(x + w - 4.5, y + 2.5)
        .lineTo(x + w - 2.5, y + 4.5)
        .lineTo(x + 6.5, y + h - 4)
        .close()
      p.strokePath(path, 1.4, color)
      return
    }
    case "zoom-out":
      p.strokeCircle(cx - 1, cy - 1, 4.5, 1.4, color)
      p.line(cx - 3, cy - 1, cx + 1, cy - 1, 1.4, color)
      p.line(cx + 2.4, cy + 2.4, x + w - 2.2, y + h - 2.2, 1.6, color)
      return
    case "zoom-in":
      p.strokeCircle(cx - 1, cy - 1, 4.5, 1.4, color)
      p.line(cx - 3, cy - 1, cx + 1, cy - 1, 1.4, color)
      p.line(cx - 1, cy - 3, cx - 1, cy + 1, 1.4, color)
      p.line(cx + 2.4, cy + 2.4, x + w - 2.2, y + h - 2.2, 1.6, color)
      return
    case "maximize": {
      const path = createPath().cap("round").join("round")
      path.moveTo(x + w - 6, y + 2.5).lineTo(x + w - 2.5, y + 2.5).lineTo(x + w - 2.5, y + 6)
      path.moveTo(x + w - 2.5, y + 2.5).lineTo(cx + 1.5, cy - 1.5)
      path.moveTo(x + 6, y + h - 2.5).lineTo(x + 2.5, y + h - 2.5).lineTo(x + 2.5, y + h - 6)
      path.moveTo(x + 2.5, y + h - 2.5).lineTo(cx - 1.5, cy + 1.5)
      p.strokePath(path, 1.5, color)
      return
    }
    case "chevron-left": {
      const path = createPath().cap("round").join("round")
      path.moveTo(cx + 2.2, y + 3).lineTo(cx - 2.2, cy).lineTo(cx + 2.2, y + h - 3)
      p.strokePath(path, 1.7, color)
      return
    }
    case "chevron-right": {
      const path = createPath().cap("round").join("round")
      path.moveTo(cx - 2.2, y + 3).lineTo(cx + 2.2, cy).lineTo(cx - 2.2, y + h - 3)
      p.strokePath(path, 1.7, color)
      return
    }
  }
}

export function GlassIconButton(props: {
  id: string
  icon: () => GlassIconKind
  color?: () => string
  label: () => string
  tooltip: () => string
  onClick: () => void
}) {
  const [hovered, setHovered] = createSignal(false)
  let canvasEl: any = null

  createEffect(() => {
    props.icon()
    props.color?.()
    canvasEl?.repaint?.()
  })

  return (
    <Box
      key={props.id}
      label={props.label()}
      tooltip={props.tooltip()}
      onHover={(inH: boolean) => setHovered(inH)}
      onClick={props.onClick}
      style={{
        width: 30,
        height: 30,
        radius: 15,
        align: "center",
        justify: "center",
        cursor: "pointer",
        background: () => (hovered() ? LB_GLASS_HOVER : "transparent"),
      }}
    >
      <Canvas
        ref={(el: any) => {
          canvasEl = el
        }}
        passThrough
        style={{ width: 15, height: 15 }}
        onDraw={(p: any, r: { x: number; y: number; width: number; height: number }) => {
          drawGlassIcon(p, r, props.icon(), props.color ? props.color() : LB_WHITE)
        }}
      />
    </Box>
  )
}

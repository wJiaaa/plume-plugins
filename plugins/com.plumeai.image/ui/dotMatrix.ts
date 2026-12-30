import { createPath, type Painter, type Path, type Rect } from "mygo/ui"
import { withAlpha, type ThemeTokens } from "./theme"

const DOT_STEP = 9.0
const BASE_DOT_RADIUS = 0.85
const SWEEP_DOT_RADIUS = 1.15
const BASE_BUCKETS = 8
const SWEEP_BUCKETS = 8
const ANIM_REPAINT_INTERVAL_MS = 33

export interface DotMatrixBuffers {
  basePaths: Path[]
  sweepPaths: Path[]
  baseHas: Uint8Array
  sweepHas: Uint8Array
  cachedInk: string
  bgColor: string
  baseColors: string[]
  sweepColors: string[]
}

export function createDotMatrixBuffers(): DotMatrixBuffers {
  const basePaths: Path[] = []
  const sweepPaths: Path[] = []
  for (let i = 0; i < BASE_BUCKETS; i++) {
    basePaths.push(createPath())
  }
  for (let i = 0; i < SWEEP_BUCKETS; i++) {
    sweepPaths.push(createPath())
  }
  return {
    basePaths,
    sweepPaths,
    baseHas: new Uint8Array(BASE_BUCKETS),
    sweepHas: new Uint8Array(SWEEP_BUCKETS),
    cachedInk: "",
    bgColor: "transparent",
    baseColors: new Array(BASE_BUCKETS),
    sweepColors: new Array(SWEEP_BUCKETS),
  }
}

function syncBucketColors(buf: DotMatrixBuffers, ink: string): void {
  if (buf.cachedInk === ink) return
  buf.cachedInk = ink
  buf.bgColor = withAlpha(ink, 0.05)
  for (let b = 0; b < BASE_BUCKETS; b++) {
    const midMask = (b + 0.5) / BASE_BUCKETS
    buf.baseColors[b] = withAlpha(ink, 0.42 * midMask)
  }
  for (let b = 0; b < SWEEP_BUCKETS; b++) {
    const midMask = (b + 0.5) / SWEEP_BUCKETS
    buf.sweepColors[b] = withAlpha(ink, 0.70 * midMask)
  }
}

function easeInOutSine(t: number): number {
  return 0.5 - 0.5 * Math.cos(Math.PI * t)
}

function lerpNum(a: number, b: number, t: number): number {
  return a + (b - a) * t
}

/**
 * Draws the dual-layer 9x9px flowing dot-matrix canvas using alpha-bucketed Path batching.
 * Each frame resets and reuses 16 native Path handles (<= 16 fillPath calls total) to stay well
 * within the 8.33ms 120fps main-thread budget. When `reduced` is true, renders the static reference
 * frame and never schedules `repaintAfter`.
 */
export function drawDotMatrixFrame(
  p: Painter,
  rect: Rect,
  th: ThemeTokens,
  buf: DotMatrixBuffers,
  reduced: boolean,
  animate: boolean,
): void {
  const w = rect.width
  const h = rect.height
  if (w <= 0 || h <= 0) return

  syncBucketColors(buf, th.ink)
  const radius = th.radiusCard || 10
  p.fill(rect.x, rect.y, w, h, buf.bgColor, radius)

  let b1x = 1.0
  let b1y = 0.0
  let b2x = 0.0
  let b2y = 0.75
  let sweepPos = -1.0

  if (!reduced) {
    // Painter.now() returns seconds; fall back to Date.now() if unavailable in headless mocks.
    const rawNowSec = typeof p.now === "function" ? p.now() : 0
    const nowMs = rawNowSec > 0 ? rawNowSec * 1000 : Date.now()
    let driftCycle = (nowMs % 6400.0) / 3200.0
    if (driftCycle < 0) driftCycle += 2.0
    if (driftCycle > 1.0) driftCycle = 2.0 - driftCycle

    if (driftCycle <= 0.5) {
      const k = easeInOutSine(driftCycle * 2.0)
      b1x = lerpNum(1.0, 0.35, k)
      b1y = lerpNum(0.0, 1.0, k)
      b2x = lerpNum(0.0, 0.75, k)
      b2y = lerpNum(0.75, 0.15, k)
    } else {
      const k = easeInOutSine((driftCycle - 0.5) * 2.0)
      b1x = lerpNum(0.35, 0.0, k)
      b1y = lerpNum(1.0, 0.15, k)
      b2x = lerpNum(0.75, 1.0, k)
      b2y = lerpNum(0.15, 1.0, k)
    }
    let sweepMod = (nowMs % 2400.0) / 2400.0
    if (sweepMod < 0) sweepMod += 1.0
    sweepPos = lerpNum(-0.32, 1.32, easeInOutSine(sweepMod))
  }

  for (let b = 0; b < BASE_BUCKETS; b++) {
    buf.basePaths[b].reset()
    buf.baseHas[b] = 0
  }
  if (!reduced) {
    for (let b = 0; b < SWEEP_BUCKETS; b++) {
      buf.sweepPaths[b].reset()
      buf.sweepHas[b] = 0
    }
  }

  const invW = 1.0 / w
  const invH = 1.0 / h
  const startX = rect.x + (w % DOT_STEP) * 0.5 + DOT_STEP * 0.5
  const startY = rect.y + (h % DOT_STEP) * 0.5 + DOT_STEP * 0.5
  const endX = rect.x + w
  const endY = rect.y + h

  for (let y = startY; y < endY; y += DOT_STEP) {
    const v = (y - rect.y) * invH
    const dy1 = (v - b1y) / 0.45
    const dy2 = (v - b2y) / 0.375
    const dy1Sq = dy1 * dy1
    const dy2Sq = dy2 * dy2

    for (let x = startX; x < endX; x += DOT_STEP) {
      const u = (x - rect.x) * invW
      const dx1 = (u - b1x) / 0.45
      const dx2 = (u - b2x) / 0.375
      const m1 = Math.max(0.0, 1.0 - Math.sqrt(dx1 * dx1 + dy1Sq))
      const m2 = Math.max(0.0, 1.0 - Math.sqrt(dx2 * dx2 + dy2Sq))
      const baseMask = m1 + m2 * (1.0 - m1)
      if (baseMask > 0.03) {
        let bi = Math.floor(baseMask * BASE_BUCKETS)
        if (bi < 0) bi = 0
        else if (bi >= BASE_BUCKETS) bi = BASE_BUCKETS - 1
        buf.basePaths[bi].circle(x, y, BASE_DOT_RADIUS)
        buf.baseHas[bi] = 1
      }

      if (!reduced) {
        const dist = Math.abs((u + v) * 0.5 - sweepPos)
        if (dist < 0.24) {
          const sweepMask = 0.5 * (1.0 + Math.cos((Math.PI * dist) / 0.24))
          if (sweepMask > 0.04) {
            let si = Math.floor(sweepMask * SWEEP_BUCKETS)
            if (si < 0) si = 0
            else if (si >= SWEEP_BUCKETS) si = SWEEP_BUCKETS - 1
            buf.sweepPaths[si].circle(x, y, SWEEP_DOT_RADIUS)
            buf.sweepHas[si] = 1
          }
        }
      }
    }
  }

  p.clip(rect.x, rect.y, w, h, radius, () => {
    for (let b = 0; b < BASE_BUCKETS; b++) {
      if (buf.baseHas[b]) {
        p.fillPath(buf.basePaths[b], buf.baseColors[b])
      }
    }
    if (!reduced) {
      for (let b = 0; b < SWEEP_BUCKETS; b++) {
        if (buf.sweepHas[b]) {
          p.fillPath(buf.sweepPaths[b], buf.sweepColors[b])
        }
      }
    }
  })

  if (!reduced && animate && typeof p.repaintAfter === "function") {
    p.repaintAfter(ANIM_REPAINT_INTERVAL_MS)
  }
}

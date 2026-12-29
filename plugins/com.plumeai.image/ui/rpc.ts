import { PlumeHost } from "mygo/go"
import { fallbackFilename, firstNonEmpty } from "./model"
import type { CardShot, ImageActionResponse, MediaAnnotateResult } from "./types"

const RPC_ACTION = "image.action"

export function notifyHost(message: string, tone: "info" | "success" | "warning" | "error" = "info"): void {
  const clean = (message || "").trim()
  if (!clean) return
  ;(PlumeHost as any).notify?.(clean, tone)
}

export async function invokeImageCopy(shot: CardShot, fallbackSessionId: string): Promise<ImageActionResponse> {
  return (await PlumeHost.rpc(RPC_ACTION, {
    action: "copy",
    mediaRef: shot.mediaRef,
    sessionId: firstNonEmpty(shot.sessionId, fallbackSessionId),
  })) as ImageActionResponse
}

export async function invokeImageAttach(
  mediaRef: string,
  sessionId: string,
): Promise<ImageActionResponse> {
  return (await (PlumeHost as any).rpcWithGesture(RPC_ACTION, {
    action: "attach",
    mediaRef,
    sessionId,
    append: true,
    openSession: false,
  })) as ImageActionResponse
}

export async function invokeImageSaveAs(
  shot: CardShot,
  fallbackSessionId: string,
): Promise<ImageActionResponse> {
  return (await (PlumeHost as any).rpcWithGesture(RPC_ACTION, {
    action: "save_as",
    mediaRef: shot.mediaRef,
    sessionId: firstNonEmpty(shot.sessionId, fallbackSessionId),
    filename: fallbackFilename(shot.mediaRef),
  })) as ImageActionResponse
}

export async function invokeImageReveal(
  shot: CardShot,
  fallbackSessionId: string,
): Promise<ImageActionResponse> {
  return (await (PlumeHost as any).rpcWithGesture(RPC_ACTION, {
    action: "reveal",
    mediaRef: shot.mediaRef,
    sessionId: firstNonEmpty(shot.sessionId, fallbackSessionId),
  })) as ImageActionResponse
}

export async function invokeImageOpenTab(
  shot: CardShot,
  fallbackSessionId: string,
): Promise<ImageActionResponse> {
  return (await (PlumeHost as any).rpcWithGesture(RPC_ACTION, {
    action: "open_tab",
    mediaRef: shot.mediaRef,
    sessionId: firstNonEmpty(shot.sessionId, fallbackSessionId),
  })) as ImageActionResponse
}

export async function invokeImageAnnotate(mediaRef: string): Promise<MediaAnnotateResult> {
  const fn = (PlumeHost as any).annotateMedia
  if (typeof fn !== "function") {
    return { status: "error", error: "media annotation unavailable" }
  }
  return (await fn.call(PlumeHost, mediaRef)) as MediaAnnotateResult
}

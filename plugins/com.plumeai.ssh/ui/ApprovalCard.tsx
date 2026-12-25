import { Column, Row, Text, Show, createSignal, createMemo } from "mygo/ui"
import {
  PlumeHost,
  PlumeIcon,
  PlumeIconButton,
  PlumeButton,
  PlumeTextField,
  PlumeCallout,
  useSignal,
} from "mygo/go"
import { copyForLocale } from "./i18n"
import { clipRunes, defaultTheme, type ThemeTokens } from "./theme"

interface ApprovalMeta {
  kind?: string
  connectionId?: string
  hostName?: string
  user?: string
  addr?: string
  fingerprint?: string
  proposedCommand?: string
  timeoutSec?: number
}

// request_card 精准匹配 com.plumeai.ssh/ssh_run，1:1 对齐原版警告描边审批卡（指纹复制 + 可编辑命令 + 拒绝/批准执行）。
export default function ApprovalCard() {
  const [hostLocale] = useSignal<string>("locale")
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const th = () => themeSig() || defaultTheme
  const copy = createMemo(() => copyForLocale(hostLocale()))

  const ctx = (PlumeHost.context() || {}) as Record<string, any>
  const requestId = String(ctx.requestId || "")
  const payload = (ctx.payload || {}) as Record<string, any>
  const meta = (payload.meta || {}) as ApprovalMeta
  const questions = Array.isArray(payload.questions) ? payload.questions : []
  const initialCmd = String(meta.proposedCommand || questions[0]?.question || "")
  const fingerprint = String(meta.fingerprint || "")

  const [command, setCommand] = createSignal(initialCmd)
  const [busy, setBusy] = createSignal(false)
  const [errMsg, setErrMsg] = createSignal("")

  const targetLine = () => {
    const host = String(meta.hostName || meta.connectionId || "")
    const endpoint = `${meta.user || ""}@${meta.addr || ""}`
    if (fingerprint) {
      return `${host} (${endpoint}) · ${clipRunes(fingerprint, 28)}`
    }
    return `${host} (${endpoint})`
  }

  const handleCopyFingerprint = async () => {
    if (!fingerprint) return
    try {
      await PlumeHost.copyText(fingerprint)
      PlumeHost.notify(copy().copied, "success")
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    }
  }

  const handleApprove = async () => {
    if (busy() || !requestId) return
    const finalCmd = command().trim()
    if (!finalCmd) {
      setErrMsg("Command cannot be empty")
      return
    }
    setBusy(true)
    setErrMsg("")
    try {
      await PlumeHost.resolveRequest(requestId, "answer", {
        outcome: "answered",
        answers: [{ questionId: "q1", customText: finalCmd }],
      })
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
      setBusy(false)
    }
  }

  const handleReject = async () => {
    if (busy() || !requestId) return
    setBusy(true)
    setErrMsg("")
    try {
      await PlumeHost.resolveRequest(requestId, "decline", {
        outcome: "dismissed",
      })
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
      setBusy(false)
    }
  }

  return (
    <Column
      key={`ssh-apr-card-${requestId}`}
      style={{
        width: "fill",
        padding: 10,
        gap: 6,
        borderWidth: 1,
        radius: () => th().radiusCard,
        background: () => th().card,
        borderColor: () => th().warning,
      }}
    >
      <Row style={{ width: "fill", align: "center", gap: 6 }}>
        <PlumeIcon name="shield-alert" size={15} tone="warning" />
        <Text
          style={{
            fontSize: 12.5,
            fontWeight: "semibold",
            color: () => th().ink,
            grow: 1,
            minWidth: 0,
            singleLine: true,
            ellipsis: true,
          }}
        >
          {() => copy().approvalTitle}
        </Text>
      </Row>

      <Row style={{ width: "fill", align: "center", gap: 6 }}>
        <Text
          style={{
            fontSize: 11,
            color: () => th().inkMuted,
            grow: 1,
            minWidth: 0,
            singleLine: true,
            ellipsis: true,
          }}
        >
          {() => targetLine()}
        </Text>
        <Show when={fingerprint !== ""}>
          <PlumeIconButton
            key={`ssh-apr-copy-fp-${requestId}`}
            icon="copy"
            label={() => copy().copy}
            tooltip={() => copy().copy}
            size={18}
            iconSize={11}
            onClick={() => {
              void handleCopyFingerprint()
            }}
          />
        </Show>
      </Row>

      <Text
        style={{
          fontSize: 11,
          lineHeight: 1.4,
          color: () => th().inkFaint,
        }}
      >
        {() => copy().approvalNotice}
      </Text>

      <PlumeTextField
        key={`ssh-apr-cmd-${requestId}`}
        label={() => copy().approvalCommandLabel}
        placeholder={initialCmd}
        value={() => command()}
        height={28}
        fontSize={12}
        focusAccent
        disabled={() => busy()}
        onChange={(v: string) => setCommand(v)}
        onSubmit={() => {
          void handleApprove()
        }}
      />

      <Show when={() => errMsg() !== ""}>
        <PlumeCallout tone="danger" text={() => errMsg()} />
      </Show>

      <Row style={{ width: "fill", justify: "end", gap: 6, align: "center" }}>
        <PlumeButton
          key={`ssh-apr-deny-${requestId}`}
          text={() => copy().approvalReject}
          tone="danger-outline"
          size="sm"
          disabled={() => busy()}
          onClick={() => {
            void handleReject()
          }}
        />
        <PlumeButton
          key={`ssh-apr-ok-${requestId}`}
          text={() => copy().approvalApprove}
          icon="check"
          tone="primary"
          size="sm"
          disabled={() => busy()}
          onClick={() => {
            void handleApprove()
          }}
        />
      </Row>
    </Column>
  )
}

import { Column, Row, Text, Spacer, Show, createSignal } from "mygo/ui"
import {
  PlumeCard,
  PlumeBadge,
  PlumeIconButton,
  PlumeSwitch,
  PlumeSegmented,
  PlumeTextField,
  PlumeSelect,
  PlumeNumberField,
} from "mygo/go"
import {
  HOUR_OPTIONS,
  MINUTE_OPTIONS,
  type ScheduledCopy,
  type ScheduledTaskView,
} from "./i18n"

function splitDailyHHMM(raw?: string): { hh: string; mm: string } {
  const s = (raw || "").trim()
  if (s.length === 5 && s[2] === ":") {
    return { hh: s.slice(0, 2), mm: s.slice(3, 5) }
  }
  return { hh: "09", mm: "00" }
}

export function TaskCard(props: {
  taskId: string
  task: () => ScheduledTaskView | undefined
  copy: () => ScheduledCopy
  focused: () => boolean
  running: () => boolean
  onUpdate: (id: string, patch: Record<string, any>) => Promise<string | null>
  onRunNow: (id: string) => Promise<void>
  onOpenSession: (id: string) => Promise<void>
  onRequestDelete: (id: string) => void
}) {
  const [nameDraft, setNameDraft] = createSignal<string | null>(null)
  const [promptDraft, setPromptDraft] = createSignal<string | null>(null)
  const [cardErr, setCardErr] = createSignal("")

  const displayName = () => {
    const d = nameDraft()
    return d !== null ? d : (props.task()?.name || "")
  }
  const displayPrompt = () => {
    const d = promptDraft()
    return d !== null ? d : (props.task()?.prompt || "")
  }
  const taskDisplayName = () => {
    const t = props.task()
    const raw = (t?.name || "").trim()
    return raw || props.taskId
  }
  const runState = () => props.task()?.runState || "idle"
  const taskKind = () => (props.task()?.kind === "interval" ? "interval" : "daily")
  const dailyParts = () => splitDailyHHMM(props.task()?.dailyTime)

  const commitName = async (raw?: string): Promise<boolean> => {
    const val = raw !== undefined ? raw : nameDraft()
    if (val === null) return true
    const trimmed = val.trim()
    if (trimmed === "") {
      setCardErr(props.copy().errNameRequired)
      return false
    }
    const cur = props.task()?.name || ""
    if (trimmed === cur) {
      setNameDraft(null)
      setCardErr("")
      return true
    }
    const err = await props.onUpdate(props.taskId, { name: trimmed })
    if (err) {
      setCardErr(err)
      return false
    }
    setNameDraft(null)
    setCardErr("")
    return true
  }

  const commitPrompt = async (raw?: string): Promise<boolean> => {
    const val = raw !== undefined ? raw : promptDraft()
    if (val === null) return true
    const trimmed = val.trim()
    if (trimmed === "") {
      setCardErr(props.copy().errPromptRequired)
      return false
    }
    const cur = props.task()?.prompt || ""
    if (trimmed === cur) {
      setPromptDraft(null)
      setCardErr("")
      return true
    }
    const err = await props.onUpdate(props.taskId, { prompt: trimmed })
    if (err) {
      setCardErr(err)
      return false
    }
    setPromptDraft(null)
    setCardErr("")
    return true
  }

  const handleRunNow = async () => {
    const nameOk = await commitName()
    if (!nameOk) return
    const promptOk = await commitPrompt()
    if (!promptOk) return
    await props.onRunNow(props.taskId)
  }

  return (
    <PlumeCard
      key={`sched-card-${props.taskId}`}
      variant="settings"
      flush
      dividers
      focused={() => props.focused()}
      style={{ width: "fill" }}
    >
      {/* 上分区：12×16 内边距 + 行内任务名 + 运行态徽章 + 22px 图标按钮 / 开关 */}
      <Row style={{ width: "fill", padding: [12, 16, 12, 16], align: "center", gap: 10 }}>
        <PlumeTextField
          key={`sched-name-${props.taskId}`}
          inline
          prefixIcon="clock"
          label={() => props.copy().nameAriaLabel}
          placeholder={() => props.copy().newTaskName}
          value={() => displayName()}
          onChange={(v: string) => {
            setNameDraft(v)
            if (cardErr()) setCardErr("")
          }}
          onSubmit={(v: string) => {
            void commitName(v)
          }}
          onBlur={(v: string) => {
            void commitName(v)
          }}
        />

        <Show when={runState() === "running"}>
          <PlumeBadge text={() => props.copy().running} tone="info" dot />
        </Show>
        <Show when={runState() === "waiting"}>
          <PlumeBadge text={() => props.copy().waiting} tone="warning" dot />
        </Show>

        <PlumeIconButton
          key={`sched-run-${props.taskId}`}
          icon="play-outline"
          label={() => props.copy().runNow}
          tooltip={() => props.copy().runNow}
          tone="ghost"
          size={22}
          iconSize={13}
          disabled={() => runState() !== "idle" || props.running()}
          onClick={() => {
            void handleRunNow()
          }}
        />

        <PlumeSwitch
          key={`sched-en-${props.taskId}`}
          label={() => props.copy().enabledAriaLabel}
          checked={() => Boolean(props.task()?.enabled)}
          onChange={(v: boolean) => {
            void props.onUpdate(props.taskId, { enabled: v })
          }}
        />

        <PlumeIconButton
          key={`sched-del-${props.taskId}`}
          icon="trash-2"
          label={() => props.copy().deleteOne(taskDisplayName())}
          tooltip={() => props.copy().deleteBtn}
          tone="danger"
          size={22}
          iconSize={13}
          onClick={() => props.onRequestDelete(props.taskId)}
        />
      </Row>

      {/* 下分区：通栏分割线下方 12×16 内边距，依次为提示词框、30px 调度行、执行记录行 */}
      <Column style={{ width: "fill", padding: [12, 16, 12, 16], gap: 10 }}>
        <PlumeTextField
          key={`sched-prompt-${props.taskId}`}
          multiline
          minLines={3}
          maxLines={6}
          padX={12}
          padY={8}
          label={() => props.copy().promptLabel}
          placeholder={() => props.copy().samplePrompt}
          value={() => displayPrompt()}
          invalid={() => cardErr() !== ""}
          onChange={(v: string) => {
            setPromptDraft(v)
            if (cardErr()) setCardErr("")
          }}
          onBlur={(v: string) => {
            void commitPrompt(v)
          }}
        />

        <Row style={{ width: "fill", align: "center", gap: 12, wrap: true }}>
          <Row style={{ align: "center", gap: 12, wrap: true }}>
            <PlumeSegmented
              key={`sched-kind-${props.taskId}`}
              labels={() => `${props.copy().daily},${props.copy().every}`}
              selected={() => (taskKind() === "interval" ? 1 : 0)}
              fillWidth={false}
              onChange={(idx: number) => {
                const nextKind = idx === 1 ? "interval" : "daily"
                if (nextKind !== taskKind()) {
                  void props.onUpdate(props.taskId, { kind: nextKind })
                }
              }}
            />

            <Show when={taskKind() === "daily"}>
              <Row style={{ align: "center", gap: 4 }}>
                <PlumeSelect
                  key={`sched-hour-${props.taskId}`}
                  label={() => props.copy().hoursAria}
                  value={() => dailyParts().hh}
                  options={HOUR_OPTIONS}
                  width={68}
                  menuWidth={96}
                  monospace
                  onChange={(hh: string) => {
                    void props.onUpdate(props.taskId, { dailyTime: `${hh}:${dailyParts().mm}` })
                  }}
                />
                <Text style={{ fontSize: 12, color: "textMuted" }}>:</Text>
                <PlumeSelect
                  key={`sched-min-${props.taskId}`}
                  label={() => props.copy().minutesAria}
                  value={() => dailyParts().mm}
                  options={MINUTE_OPTIONS}
                  width={68}
                  menuWidth={96}
                  monospace
                  onChange={(mm: string) => {
                    void props.onUpdate(props.taskId, { dailyTime: `${dailyParts().hh}:${mm}` })
                  }}
                />
              </Row>
            </Show>

            <Show when={taskKind() === "interval"}>
              <PlumeNumberField
                key={`sched-interval-${props.taskId}`}
                label={() => props.copy().intervalMinutes}
                value={() => props.task()?.intervalMinutes || 60}
                min={1}
                max={1440}
                step={1}
                width={76}
                unit={() => props.copy().minutes}
                onChange={(mins: number) => {
                  const clamped = Math.max(1, Math.min(1440, Math.round(mins)))
                  void props.onUpdate(props.taskId, { intervalMinutes: clamped })
                }}
              />
            </Show>
          </Row>

          <Spacer />

          <Text style={{ fontSize: 12, color: "textMuted", fontFamily: "monospace" }}>
            {() => props.task()?.cwd || props.copy().noWorkspace}
          </Text>
        </Row>

        <Show when={cardErr() !== ""}>
          <Text style={{ fontSize: 12, color: "danger" }}>{() => cardErr()}</Text>
        </Show>

        <Row style={{ width: "fill", align: "center", gap: 12, wrap: true }}>
          <Text style={{ fontSize: 12, color: "textMuted" }}>
            {() => props.copy().lastRunText(props.task()?.lastRunText || props.copy().never)}
          </Text>

          <Show when={Boolean(props.task()?.nextRunText)}>
            <Text style={{ fontSize: 12, color: "textMuted" }}>
              {() => props.copy().nextRunText(props.task()?.nextRunText || "")}
            </Text>
          </Show>

          <Show when={Boolean(props.task()?.hasLastSession)}>
            <PlumeIconButton
              key={`sched-open-${props.taskId}`}
              icon="external-link"
              label={() => props.copy().openLast}
              tooltip={() => props.copy().openLast}
              tone="ghost"
              size={22}
              iconSize={13}
              onClick={() => {
                void props.onOpenSession(props.taskId)
              }}
            />
          </Show>

          <Show when={Boolean(props.task()?.lastError)}>
            <Text style={{ fontSize: 12, color: "danger" }}>
              {() => props.copy().failedBecause(props.task()?.lastError || "")}
            </Text>
          </Show>
        </Row>
      </Column>
    </PlumeCard>
  )
}

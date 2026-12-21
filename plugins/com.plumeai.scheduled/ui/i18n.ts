export interface ScheduledTaskView {
  id: string
  name: string
  prompt: string
  cwd?: string
  enabled: boolean
  kind: "daily" | "interval" | string
  dailyTime?: string
  intervalMinutes?: number
  lastRunAt?: number
  lastRunText: string
  nextRunAt?: number
  nextRunText?: string
  lastSessionId?: string
  hasLastSession: boolean
  runState: "idle" | "running" | "waiting" | string
  lastStatus?: string
  lastError?: string
  unseenFailure?: boolean
}

export interface ScheduledSnapshot {
  locale: string
  focusTaskId?: string
  pageError?: string
  tasks: ScheduledTaskView[]
}

export interface ScheduledCopy {
  title: string
  intro: string
  newBtn: string
  newTaskName: string
  samplePrompt: string
  empty: string
  emptyHint: string
  paused: string
  runNow: string
  deleteDetail: string
  deleteBtn: string
  cancelBtn: string
  closeBtn: string
  promptLabel: string
  daily: string
  every: string
  dailyTime: string
  hoursAria: string
  minutesAria: string
  intervalMinutes: string
  minutes: string
  noWorkspace: string
  never: string
  openLast: string
  running: string
  waiting: string
  nameAriaLabel: string
  enabledAriaLabel: string
  errNameRequired: string
  errPromptRequired: string
  dismissErrorLabel: string
  loading: string
  deleteOne: (name: string) => string
  deleteConfirm: (name: string) => string
  lastRunText: (when: string) => string
  nextRunText: (when: string) => string
  failedBecause: (reason: string) => string
}

const zhCopy: ScheduledCopy = {
  title: "定时任务",
  intro: "定时自动发起新会话执行提示词。",
  newBtn: "新建",
  newTaskName: "新任务",
  samplePrompt: "检查一下未提交的改动，指出其中的问题。",
  empty: "还没有安排任务。",
  emptyHint: "常见用途：每天早上审一遍未提交改动、每小时跑一次测试并报告失败。",
  paused: "已停用",
  runNow: "立即运行一次",
  deleteDetail: "这条定时任务不会再运行，它的提示和时间设置一起删掉。已经跑出来的会话留着。",
  deleteBtn: "删除",
  cancelBtn: "取消",
  closeBtn: "关闭",
  promptLabel: "提示",
  daily: "每天",
  every: "每隔",
  dailyTime: "每天运行时间",
  hoursAria: "每天运行时间：小时",
  minutesAria: "每天运行时间：分钟",
  intervalMinutes: "间隔分钟数",
  minutes: "分钟",
  noWorkspace: "（未设置工作区）",
  never: "从未",
  openLast: "打开上次会话",
  running: "正在执行",
  waiting: "等待你处理",
  nameAriaLabel: "任务名称",
  enabledAriaLabel: "启用定时任务",
  errNameRequired: "请填写任务名称。",
  errPromptRequired: "请填写任务提示词。",
  dismissErrorLabel: "关闭错误提示",
  loading: "加载中…",
  deleteOne: (name) => `删除定时任务「${name}」`,
  deleteConfirm: (name) => `删除「${name}」？`,
  lastRunText: (when) => `上次运行：${when}`,
  nextRunText: (when) => `下次运行：${when}`,
  failedBecause: (reason) => `失败：${reason}`,
}

const enCopy: ScheduledCopy = {
  title: "Scheduled",
  intro: "Start a conversation on a schedule and run a prompt in it.",
  newBtn: "New",
  newTaskName: "New task",
  samplePrompt: "Look over the uncommitted changes and tell me what is wrong with them.",
  empty: "Nothing scheduled yet.",
  emptyHint: "Common uses: review the uncommitted changes each morning, or run the tests hourly and report what failed.",
  paused: "Paused",
  runNow: "Run it now",
  deleteDetail: "It will not run again, and its prompt and timing go with it. The conversations it already produced stay.",
  deleteBtn: "Delete",
  cancelBtn: "Cancel",
  closeBtn: "Close",
  promptLabel: "Prompt",
  daily: "Daily",
  every: "Every",
  dailyTime: "Time of day",
  hoursAria: "Time of day: hours",
  minutesAria: "Time of day: minutes",
  intervalMinutes: "Interval in minutes",
  minutes: "minutes",
  noWorkspace: "(no workspace set)",
  never: "Never",
  openLast: "Open the last conversation",
  running: "Working",
  waiting: "Waiting on you",
  nameAriaLabel: "Task name",
  enabledAriaLabel: "Enable scheduled task",
  errNameRequired: "Task name is required.",
  errPromptRequired: "Task prompt is required.",
  dismissErrorLabel: "Dismiss error",
  loading: "Loading…",
  deleteOne: (name) => `Delete the scheduled task “${name}”`,
  deleteConfirm: (name) => `Delete “${name}”?`,
  lastRunText: (when) => `Last run: ${when}`,
  nextRunText: (when) => `Next run: ${when}`,
  failedBecause: (reason) => `Failed: ${reason}`,
}

export function copyForLocale(locale: string): ScheduledCopy {
  const norm = (locale || "").trim().toLowerCase()
  return norm.startsWith("en") ? enCopy : zhCopy
}

export const HOUR_OPTIONS = Array.from({ length: 24 }, (_, i) => String(i).padStart(2, "0")).join(",")
export const MINUTE_OPTIONS = Array.from({ length: 60 }, (_, i) => String(i).padStart(2, "0")).join(",")

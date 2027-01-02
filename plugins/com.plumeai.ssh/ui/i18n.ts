export interface SSHHostView {
  id: string
  name: string
  group?: string
  address: string
  port: number
  user: string
  authType?: string
  keyPath?: string
  hasPassphrase?: boolean
  proxyJump?: string
  hasPassword: boolean
  tags?: string[]
  notes?: string
  lastConnectedAt?: number
  fingerprint?: string
}

export interface SSHMetrics {
  cpuPercent: number
  memUsedBytes: number
  memTotalBytes: number
  diskUsedBytes: number
  diskTotalBytes: number
  netRxBps: number
  netTxBps: number
  updatedAt: number
  err?: string
}

export interface SSHSession {
  connectionId: string
  hostId: string
  hostName: string
  group?: string
  user: string
  addr: string
  fingerprint: string
  connected: boolean
  connectedAt: number
  exitCode?: number
  metrics?: SSHMetrics
}

export interface PendingConnect {
  attemptId: string
  hostId: string
  hostName: string
  user: string
  addr: string
  startedAt: number
}

export interface ConnectErrorState {
  hostId: string
  message: string
  hostKeyMismatch?: boolean
  addr?: string
  keyType?: string
  fingerprint?: string
  expectedFingerprint?: string
}

export interface SFTPEntry {
  name: string
  path: string
  size: number
  isDir: boolean
  mode: number
  modTime: string
}

export interface SSHTransfer {
  transferId: string
  connectionId: string
  direction: "upload" | "download" | string
  remotePath: string
  localPath: string
  bytesDone: number
  totalBytes: number
  state: "pending" | "running" | "completed" | "failed" | "cancelled" | string
  error?: string
  updatedAtUnix: number
}

export interface SSHSettings {
  defaultTimeoutSec: number
  autoPauseMetricsOnBlur: boolean
  terminalFontSize: number
  terminalTheme?: string
  terminalHighlight?: boolean
}

export interface SSHStateSnapshot {
  locale: string
  hosts: SSHHostView[]
  groups: string[]
  sessions: SSHSession[]
  pendingConnections?: PendingConnect[]
  transfers: SSHTransfer[]
  activeConnectionId: string
  metricsPaused: boolean
  pendingApprovals: number
  recoveredNotice?: string
  settings: SSHSettings
  pinnedHostIds: string[]
  collapsedGroups: string[]
  assistantOpen?: boolean
  assistantWidth?: number
  assistantSessionId?: string
  sftpHeight?: number
}

export interface LocalConfigHost {
  alias: string
  hostName: string
  port: number
  user: string
  identityFile?: string
  proxyJump?: string
  duplicate?: boolean
}

export interface ImportPreviewRow {
  rowNum: number
  name: string
  address: string
  port: number
  user: string
  hasPassword: boolean
  group?: string
  hasFormula?: boolean
  duplicate?: boolean
  selectable: boolean
  selected: boolean
  reason?: string
}

export interface ImportPreview {
  path: string
  rows: ImportPreviewRow[]
  validCount: number
  formulaCount: number
  errorCount: number
  duplicateCount: number
}

export interface BatchTargetSnapshot {
  hostId: string
  name: string
  user: string
  addr: string
  fingerprint: string
  command: string
}

export interface BatchSnapshot {
  id: string
  command: string
  targets: BatchTargetSnapshot[]
  createdAt: number
}

export interface BatchResult {
  hostId: string
  name: string
  addr: string
  status: string
  exitCode: number
  output: string
  err?: string
  durationMs: number
}

export interface TOFUChallenge {
  hostId: string
  addr: string
  keyType: string
  fingerprint: string
}

export interface SSHCopy {
  railTitle: string
  hostsTitle: string
  searchPlaceholder: string
  searchNotFound: string
  ungrouped: string
  pinned: string
  newHost: string
  editHost: string
  deleteHost: string
  deleteHostDetail: (name: string, endpoint: string) => string
  connect: string
  connecting: string
  connectingHint: string
  cancelConnect: string
  newConnection: string
  disconnect: string
  disconnectedLabel: string
  disconnectedCode: (code: number) => string
  reconnect: string
  retry: string
  replaceKeyReconnect: string
  copy: string
  copied: string
  favorite: string
  unfavorite: string
  testConn: string
  testingConn: string
  testSuccess: (ms: number) => string
  save: string
  cancel: string
  close: string
  confirm: string
  create: string
  back: string
  refresh: string
  importConfig: string
  importExcel: string
  importPickFile: string
  importFormulaWarn: string
  importConfirm: string
  exportTemplate: string
  batchRun: string
  batchTitle: string
  batchHint: string
  batchCommandLabel: string
  batchPreview: string
  batchExecute: string
  batchSelectHostErr: string
  sftp: string
  sftpHome: string
  sftpUp: string
  sftpShowHidden: string
  sftpUpload: string
  sftpDropHint: string
  sftpDownload: string
  sftpNewFolder: string
  sftpNewFolderPlaceholder: string
  sftpRename: string
  sftpDelete: string
  sftpEmpty: string
  sftpStatusDone: string
  sftpStatusFailed: string
  sftpStatusCancelled: string
  sftpStatusRunning: string
  sftpStatusPending: string
  assistant: string
  assistantTitle: string
  resizeAssistant: string
  resizeSFTP: string
  askAI: string
  askAICopiedFallback: string
  copyTail: string
  metricsPaused: string
  emptySessionsHint: string
  emptyHosts: string
  tofuTitle: string
  tofuDetail: string
  tofuTrust: string
  formName: string
  formGroup: string
  formTags: string
  formAddress: string
  formPort: string
  formUser: string
  formAuthAuto: string
  formAuthPassword: string
  formAuthKey: string
  formAuthAgent: string
  formPassword: string
  formPasswordRequired: string
  formPasswordKeepHint: string
  formShowPassword: string
  formHidePassword: string
  formKeyPath: string
  formPassphrase: string
  formProxyJump: string
  formNotes: string
  pickKey: string
  approvalTitle: string
  approvalNotice: string
  approvalCommandLabel: string
  approvalApprove: string
  approvalReject: string
  settingsTitle: string
  settingsDesc: string
  settingsTimeout: string
  settingsTimeoutDesc: string
  settingsAutoPause: string
  settingsAutoPauseDesc: string
  settingsFontSize: string
  settingsFontSizeDesc: string
  settingsTermTheme: string
  settingsTermThemeDesc: string
  settingsTermHighlight: string
  settingsTermHighlightDesc: string
  settingsReset: string
  settingsSaved: string
}

const zhCopy: SSHCopy = {
  railTitle: "SSH 主机",
  hostsTitle: "SSH 主机",
  searchPlaceholder: "搜索主机、地址、分组或标签…",
  searchNotFound: "没有匹配的主机",
  ungrouped: "未分组",
  pinned: "已置顶",
  newHost: "新建主机",
  editHost: "编辑主机",
  deleteHost: "删除主机",
  deleteHostDetail: (name, ep) => `确定删除主机「${name} (${ep})」及其加密凭据？关联会话将被断开。`,
  connect: "连接",
  connecting: "正在连接…",
  connectingHint: "正在与远端服务器建立安全 SSH 连接…",
  cancelConnect: "取消连接",
  newConnection: "新建连接",
  disconnect: "断开",
  disconnectedLabel: "连接已断开",
  disconnectedCode: (code) => `连接已断开 (code ${code})`,
  reconnect: "重连",
  retry: "重试",
  replaceKeyReconnect: "替换指纹并重连",
  copy: "复制",
  copied: "已复制",
  favorite: "置顶收藏",
  unfavorite: "取消置顶",
  testConn: "测试连接",
  testingConn: "正在测试连接…",
  testSuccess: (ms) => `连接成功（${ms} ms）`,
  save: "保存",
  cancel: "取消",
  close: "关闭",
  confirm: "确定",
  create: "创建",
  back: "返回修改",
  refresh: "刷新",
  importConfig: "导入 ~/.ssh/config",
  importExcel: "导入 Excel",
  importPickFile: "重新选择文件",
  importFormulaWarn: "检测到包含公式的单元格，对应行已禁用勾选以防注入。",
  importConfirm: "确认导入",
  exportTemplate: "导出 Excel 模板",
  batchRun: "批量命令",
  batchTitle: "批量执行 SSH 命令",
  batchHint: "选择目标主机并输入命令，先生成锁定主机指纹的确认快照后再批量执行。",
  batchCommandLabel: "执行命令",
  batchPreview: "生成预览快照",
  batchExecute: "确认批量执行",
  batchSelectHostErr: "请至少选择一台目标主机",
  sftp: "SFTP",
  sftpHome: "主目录",
  sftpUp: "上级",
  sftpShowHidden: "隐藏文件",
  sftpUpload: "上传",
  sftpDropHint: "松开即可上传到当前远端目录",
  sftpDownload: "下载",
  sftpNewFolder: "新建目录",
  sftpNewFolderPlaceholder: "输入新目录名称",
  sftpRename: "重命名",
  sftpDelete: "删除",
  sftpEmpty: "当前目录为空",
  sftpStatusDone: "已完成",
  sftpStatusFailed: "失败",
  sftpStatusCancelled: "已取消",
  sftpStatusRunning: "传输中",
  sftpStatusPending: "等待中",
  assistant: "运维助手",
  assistantTitle: "SSH 运维助手",
  resizeAssistant: "拖拽调整运维助手宽度（双击恢复默认）",
  resizeSFTP: "拖拽调整 SFTP 抽屉高度（双击恢复默认）",
  askAI: "问 AI",
  askAICopiedFallback: "未能写入助手输入框，已将终端上下文复制到剪贴板",
  copyTail: "复制终端末 100 行",
  metricsPaused: "指标已暂停",
  emptySessionsHint: "从左侧主机树点击主机建立安全 SSH 连接，或新建一台主机。",
  emptyHosts: "暂无已保存主机",
  tofuTitle: "首次连接主机指纹确认",
  tofuDetail: "请人工核对以下 SHA256 指纹与目标服务器一致后再信任并继续连接：",
  tofuTrust: "信任指纹并连接",
  formName: "名称",
  formGroup: "分组",
  formTags: "标签",
  formAddress: "主机地址",
  formPort: "端口",
  formUser: "用户名",
  formAuthAuto: "自动",
  formAuthPassword: "密码",
  formAuthKey: "私钥",
  formAuthAgent: "SSH Agent",
  formPassword: "密码",
  formPasswordRequired: "密码认证模式请填写密码",
  formPasswordKeepHint: "留空保持原密码",
  formShowPassword: "显示密码",
  formHidePassword: "隐藏密码",
  formKeyPath: "私钥路径",
  formPassphrase: "私钥口令（可选）",
  formProxyJump: "跳板机 ProxyJump（可选）",
  formNotes: "备注（可选）",
  pickKey: "选择私钥",
  approvalTitle: "SSH 远端命令审批",
  approvalNotice: "每次远端命令执行前均需人工审批，可在下方直接修改命令后再批准执行。",
  approvalCommandLabel: "待执行命令",
  approvalApprove: "批准执行",
  approvalReject: "拒绝",
  settingsTitle: "SSH 运维台",
  settingsDesc: "配置远端命令默认超时、失焦暂停指标采集与默认终端字号。",
  settingsTimeout: "默认命令超时",
  settingsTimeoutDesc: "运维助手与批量执行单条远端命令的默认等待上限（5–1800 秒）。",
  settingsAutoPause: "隐藏或失焦时暂停监控指标",
  settingsAutoPauseDesc: "离开 SSH 页面或窗口失焦时暂停 5 秒 CPU/内存/磁盘/网络探针轮询。",
  settingsFontSize: "默认终端字号",
  settingsFontSizeDesc: "修改保存后将热更新已打开的 SSH 终端字号，不断开活跃连接。",
  settingsTermTheme: "终端配色方案",
  settingsTermThemeDesc: "为 SSH 终端独立选择深色/经典配色（默认 Termius 深绿），或切回跟随 Plume 主题，修改后立即热更新。",
  settingsTermHighlight: "终端输出智能着色",
  settingsTermHighlightDesc: "自动高亮普通终端输出中的 IP、MAC、URL 与 ERROR/WARN 关键词，自动避开全屏 TUI 与已有颜色。",
  settingsReset: "恢复默认",
  settingsSaved: "设置已保存",
}

const enCopy: SSHCopy = {
  railTitle: "SSH Hosts",
  hostsTitle: "SSH Hosts",
  searchPlaceholder: "Search host, address, group, or tag…",
  searchNotFound: "No matching hosts",
  ungrouped: "Ungrouped",
  pinned: "Pinned",
  newHost: "New Host",
  editHost: "Edit Host",
  deleteHost: "Delete Host",
  deleteHostDetail: (name, ep) => `Delete host “${name} (${ep})” and its sealed credentials? Active sessions will disconnect.`,
  connect: "Connect",
  connecting: "Connecting…",
  connectingHint: "Establishing secure SSH connection…",
  cancelConnect: "Cancel",
  newConnection: "New Connection",
  disconnect: "Disconnect",
  disconnectedLabel: "Disconnected",
  disconnectedCode: (code) => `Disconnected (code ${code})`,
  reconnect: "Reconnect",
  retry: "Retry",
  replaceKeyReconnect: "Replace Key & Reconnect",
  copy: "Copy",
  copied: "Copied",
  favorite: "Pin Host",
  unfavorite: "Unpin Host",
  testConn: "Test Connection",
  testingConn: "Testing connection…",
  testSuccess: (ms) => `Connected (${ms} ms)`,
  save: "Save",
  cancel: "Cancel",
  close: "Close",
  confirm: "Confirm",
  create: "Create",
  back: "Back",
  refresh: "Refresh",
  importConfig: "Import ~/.ssh/config",
  importExcel: "Import Excel",
  importPickFile: "Choose File",
  importFormulaWarn: "Formula cells detected; affected rows are disabled to prevent injection.",
  importConfirm: "Confirm Import",
  exportTemplate: "Export Excel Template",
  batchRun: "Batch Run",
  batchTitle: "Batch SSH Command",
  batchHint: "Select target hosts and command, then lock host key fingerprints in a preview snapshot before execution.",
  batchCommandLabel: "Command",
  batchPreview: "Preview Snapshot",
  batchExecute: "Confirm & Execute",
  batchSelectHostErr: "Select at least one target host",
  sftp: "SFTP",
  sftpHome: "Home",
  sftpUp: "Up",
  sftpShowHidden: "Hidden",
  sftpUpload: "Upload",
  sftpDropHint: "Drop files to upload to current remote directory",
  sftpDownload: "Download",
  sftpNewFolder: "New Folder",
  sftpNewFolderPlaceholder: "New folder name",
  sftpRename: "Rename",
  sftpDelete: "Delete",
  sftpEmpty: "Directory is empty",
  sftpStatusDone: "Done",
  sftpStatusFailed: "Failed",
  sftpStatusCancelled: "Cancelled",
  sftpStatusRunning: "Running",
  sftpStatusPending: "Pending",
  assistant: "Assistant",
  assistantTitle: "SSH Assistant",
  resizeAssistant: "Drag to resize SSH assistant width (double-click to reset)",
  resizeSFTP: "Drag to resize SFTP drawer height (double-click to reset)",
  askAI: "Ask AI",
  askAICopiedFallback: "Could not send to assistant; copied terminal context to clipboard",
  copyTail: "Copy last 100 terminal lines",
  metricsPaused: "Metrics paused",
  emptySessionsHint: "Select a host from the left sidebar to open a secure SSH terminal, or add a new host.",
  emptyHosts: "No saved hosts yet",
  tofuTitle: "Verify Host Key Fingerprint",
  tofuDetail: "Confirm the SHA256 fingerprint matches the server before trusting and connecting:",
  tofuTrust: "Trust & Connect",
  formName: "Name",
  formGroup: "Group",
  formTags: "Tags",
  formAddress: "Host Address",
  formPort: "Port",
  formUser: "Username",
  formAuthAuto: "Auto",
  formAuthPassword: "Password",
  formAuthKey: "Key",
  formAuthAgent: "SSH Agent",
  formPassword: "Password",
  formPasswordRequired: "Password is required for password authentication",
  formPasswordKeepHint: "Leave blank to keep existing password",
  formShowPassword: "Show password",
  formHidePassword: "Hide password",
  formKeyPath: "Private Key Path",
  formPassphrase: "Key Passphrase (optional)",
  formProxyJump: "ProxyJump (optional)",
  formNotes: "Notes (optional)",
  pickKey: "Browse",
  approvalTitle: "SSH Command Approval",
  approvalNotice: "Every remote command requires approval. You can review or edit the command below before approving.",
  approvalCommandLabel: "Command",
  approvalApprove: "Approve & Run",
  approvalReject: "Reject",
  settingsTitle: "SSH Console",
  settingsDesc: "Configure default command timeout, blur pause for metrics, and terminal font size.",
  settingsTimeout: "Default Command Timeout",
  settingsTimeoutDesc: "Timeout limit in seconds for assistant and batch remote commands (5–1800s).",
  settingsAutoPause: "Pause Metrics When Hidden or Unfocused",
  settingsAutoPauseDesc: "Suspend 5s CPU/MEM/DISK/NET polling when leaving the SSH page or blurring the window.",
  settingsFontSize: "Default Terminal Font Size",
  settingsFontSizeDesc: "Updates open SSH terminals immediately without dropping active sessions.",
  settingsTermTheme: "Terminal Color Scheme",
  settingsTermThemeDesc: "Pick an independent color scheme for SSH terminals (default Termius Green) or follow Plume theme, applied live.",
  settingsTermHighlight: "Smart Terminal Output Coloring",
  settingsTermHighlightDesc: "Highlight IP, MAC, URL, and ERROR/WARN tokens in plain output while preserving remote colors and fullscreen TUIs.",
  settingsReset: "Reset Defaults",
  settingsSaved: "Settings saved",
}

export const TERMINAL_THEME_LABELS_ZH: Record<string, string> = {
  termius: "Termius 深绿",
  auto: "跟随 Plume",
}

export function copyForLocale(locale: string): SSHCopy {
  return (locale || "").trim().toLowerCase().startsWith("en") ? enCopy : zhCopy
}

export function formatBytes(n: number): string {
  if (!n || n <= 0) return "0 B"
  const units = ["B", "KB", "MB", "GB", "TB"]
  let v = n
  let idx = 0
  while (v >= 1024 && idx < units.length - 1) {
    v /= 1024
    idx++
  }
  return `${v.toFixed(v >= 10 || idx === 0 ? 0 : 1)} ${units[idx]}`
}

import {
  FAIL_ERROR,
  FAIL_INTERRUPTED,
  FAIL_MAX_TURNS,
  FAIL_NO_REPLY,
  FAIL_NOT_STARTED,
  FAIL_STALLED,
  FAIL_UNAVAILABLE,
  GroupMessage,
  PERM_ASK,
  PERM_AUTO,
} from "./types"

export interface BotsCopy {
  archivedGroups: string
  charCount: string
  chatPlaceholder: string
  chatUnavailable: string
  chooseAvatar: string
  createFailed: string
  creating: string
  defaultName: string
  deleteAgent: string
  deleteAgentHint: string
  deleteDetail: string
  deleteFailed: string
  deleteOwnerNote: string
  deleteTitle: string
  descriptionPlaceholder: string
  draftHint: string
  editAgain: string
  emptyTitle: string
  everyoneDesc: string
  everyoneMention: string
  failError: string
  failInterrupted: string
  failMaxTurns: string
  failNoReply: string
  failNotStarted: string
  failStalled: string
  failUnavailable: string
  fieldInstructions: string
  fieldModel: string
  fieldPeerContact: string
  fieldPermission: string
  formerMember: string
  groupAddMember: string
  groupCreateFailed: string
  groupDelete: string
  groupDeleteDetail: string
  groupDeleteHint: string
  groupDeleteTitle: string
  groupEmpty: string
  groupFieldMembers: string
  groupMembers: string
  groupMinMembers: string
  groupNameLabel: string
  groupNamePlaceholder: string
  groupNoMoreBots: string
  groupOwner: string
  groupOwnerHint: string
  groupOwnerMoved: string
  groupOwnerPickFirst: string
  groupPickMembers: string
  groupPlaceholder: string
  groupPreview: string
  groupProject: string
  groupProjectAdd: string
  groupProjectHint: string
  groupProjectPick: string
  groupProjectRemove: string
  groupRemoveAsk: string
  groupRemoveConfirm: string
  groupRemoveMember: string
  groupRemoveOwner: string
  groupRemoveOwnerAsk: string
  groupReplying: string
  hintEveryone: string
  hintOwner: string
  hintWillReply: string
  instructionsPlaceholder: string
  jobFailed: string
  jobQueued: string
  jobRunning: string
  jobStopped: string
  loadFailed: string
  memberPermission: string
  memoryAdd: string
  memoryCount: string
  memoryEdit: string
  memoryEmpty: string
  memoryFailed: string
  memoryHint: string
  memoryOff: string
  memoryOffKept: string
  memoryPlaceholder: string
  memoryTitle: string
  memoryToggle: string
  menuMute: string
  menuPin: string
  menuUnmute: string
  menuUnpin: string
  modelGone: string
  modelRequired: string
  modelTip: string
  muted: string
  nameLabel: string
  nameSeparator: string
  newAgent: string
  newGroup: string
  noMatch: string
  noTextModel: string
  noticeProjectAccept: string
  noticeProjectAdded: string
  noticeProjectDecline: string
  noticeProjectSuggest: string
  peerContactDetail: string
  permissionEffective: string
  permissionFollow: string
  permissionNoLooser: string
  queued: string
  relayFrom: string
  replyFailed: string
  replyStopped: string
  retryFailed: string
  routeFailed: string
  routeInterrupted: string
  routeJudging: string
  routePicked: string
  routeSelf: string
  routeStopped: string
  routeTimedOut: string
  routeUnsure: string
  saveFailed: string
  saveFailedDetail: string
  searchPlaceholder: string
  sectionAgents: string
  sectionGroups: string
  sendFailed: string
  sidebarEmpty: string
  skillAccept: string
  skillAdd: string
  skillContentLabel: string
  skillContentPlaceholder: string
  skillDeleteDetail: string
  skillDeleteTitle: string
  skillDescLabel: string
  skillDescPlaceholder: string
  skillDraftCard: string
  skillDraftMore: string
  skillEdit: string
  skillHideContent: string
  skillNameHint: string
  skillNameLabel: string
  skillNameTaken: string
  skillReject: string
  skillReplaces: string
  skillShowContent: string
  skillToggle: string
  skillsEmpty: string
  skillsFailed: string
  skillsHint: string
  skillsPending: string
  skillsTitle: string
  statusAwaiting: string
  statusFailed: string
  statusReplying: string
  stopAll: string
  tabChat: string
  tabConfig: string
  tabConfigPending: string
  waitingToReply: string
  you: string
  chatAttachFiles: string
  chatCancelShortcut: string
  chatEditMessageLabel: string
  chatSendShortcut: string
  commonAdd: string
  commonCancel: string
  commonCopy: string
  commonCreate: string
  commonDelete: string
  commonDone: string
  commonRetry: string
  commonSave: string
  commonSend: string
  sessionMenuArchive: string
  sessionMenuRename: string
  settingsPermissionAsk: string
  settingsPermissionAuto: string
  settingsPermissionFull: string
  sidebarRowUnarchive: string
}

const ZH_COPY: BotsCopy = {
  archivedGroups: "已归档 · {count}",
  charCount: "{count} 字",
  chatPlaceholder: "给 {name} 发消息",
  chatUnavailable: "找不到这个拍档的对话",
  chooseAvatar: "选择头像",
  createFailed: "创建失败",
  creating: "创建中…",
  defaultName: "新拍档",
  deleteAgent: "删除拍档",
  deleteAgentHint: "退出所有群并清掉记忆，私聊移到已归档",
  deleteDetail: "它会退出所有群，记忆一起清掉；和它的私聊会移到「设置 › 已归档的聊天」。",
  deleteFailed: "删除失败：{error}",
  deleteOwnerNote: "它当群主的群（{groups}）会由最早入群的成员接任群主。",
  deleteTitle: "删除「{name}」？",
  descriptionPlaceholder: "一句话描述（可选）",
  draftHint: "选好模型就能创建，名字和指令以后随时能改",
  editAgain: "重新编辑",
  emptyTitle: "建一个拍档，和它聊聊",
  everyoneDesc: "让所有成员都回复",
  everyoneMention: "所有人",
  failError: "出错了：{error}",
  failInterrupted: "Plume 中途退出，回复被打断了",
  failMaxTurns: "步骤用完了，没做完就停下了",
  failNoReply: "这次没有给出回复",
  failNotStarted: "没能开始回复",
  failStalled: "一直在重复同样的操作，已自动停下",
  failUnavailable: "它已不在群里，或者要回的消息找不到了",
  fieldInstructions: "指令",
  fieldModel: "模型",
  fieldPeerContact: "允许工作区会话联络",
  fieldPermission: "权限",
  formerMember: "已移出的成员",
  groupAddMember: "添加成员",
  groupCreateFailed: "建群失败：{error}",
  groupDelete: "删除群组",
  groupDeleteDetail: "群里的聊天记录会一起清掉，拍档本身不受影响。",
  groupDeleteHint: "群里的聊天记录一起清掉，拍档本身不受影响",
  groupDeleteTitle: "删除群组「{name}」？",
  groupEmpty: "发条消息开始吧：@ 谁就由谁回复，不 @ 就由群主安排",
  groupFieldMembers: "成员",
  groupMembers: "{count} 位成员",
  groupMinMembers: "群里至少要留 2 个成员",
  groupNameLabel: "群名称",
  groupNamePlaceholder: "不填就用成员名字",
  groupNoMoreBots: "所有拍档都已在群里",
  groupOwner: "群主",
  groupOwnerHint: "没人被 @ 时，由群主判断该谁回复",
  groupOwnerMoved: "群主已转给「{name}」",
  groupOwnerPickFirst: "先选成员",
  groupPickMembers: "选择成员，至少 2 个",
  groupPlaceholder: "发到「{name}」，用 @ 提及成员",
  groupPreview: "{name}：{text}",
  groupProject: "工作项目",
  groupProjectAdd: "添加项目",
  groupProjectHint: "拍档在对应项目里看代码、跑命令，群里提到新项目时会先问你。",
  groupProjectPick: "选择其他文件夹…",
  groupProjectRemove: "移出「{name}」",
  groupRemoveAsk: "把{name}移出{group}？",
  groupRemoveConfirm: "移出",
  groupRemoveMember: "移出「{name}」",
  groupRemoveOwner: "移出「{name}」，群主转给「{next}」",
  groupRemoveOwnerAsk: "把{name}移出{group}？{next}接任群主",
  groupReplying: "{name} 回复中…",
  hintEveryone: "所有人都会回复",
  hintOwner: "群主 {name} 会判断该谁回复",
  hintWillReply: "{names} 会回复",
  instructionsPlaceholder: "告诉它是谁、擅长什么、该怎么回答……",
  jobFailed: "出错了",
  jobQueued: "排队中",
  jobRunning: "回复中",
  jobStopped: "已停止",
  loadFailed: "拍档列表加载失败：{error}",
  memberPermission: "权限：{mode}",
  memoryAdd: "添加记忆",
  memoryCount: "{count} 条",
  memoryEdit: "修改",
  memoryEmpty: "还没有记忆",
  memoryFailed: "记忆读写失败：{error}",
  memoryHint: "它会记住和你聊过的重要事情，下次聊天还记得。这份记忆只属于它，你也可以在这里改。",
  memoryOff: "已关闭：它不会记住聊过的事。",
  memoryOffKept: "已关闭：它不会记住新的事，也不会用到已记住的 {count} 条。重新打开就能接着用。",
  memoryPlaceholder: "写一条要它长期记住的事，回车保存",
  memoryTitle: "记忆",
  memoryToggle: "记住聊过的事",
  menuMute: "静音",
  menuPin: "置顶",
  menuUnmute: "取消静音",
  menuUnpin: "取消置顶",
  modelGone: "它用的模型已经不在了，换一个吧",
  modelRequired: "选一个它用的模型",
  modelTip: "它用的模型，在「配置」里换",
  muted: "已静音",
  nameLabel: "名称",
  nameSeparator: "、",
  newAgent: "新建拍档",
  newGroup: "新建群组",
  noMatch: "没有匹配的拍档",
  noTextModel: "还没有可用的文本模型，先在「设置 › 模型」里添加一个",
  noticeProjectAccept: "加入",
  noticeProjectAdded: "已加入工作项目：{name}",
  noticeProjectDecline: "不用",
  noticeProjectSuggest: "要把「{name}」加进工作项目吗？",
  peerContactDetail: "开启后，工作区里的其他会话可以发现这位拍档并与它互相发信（遵循跨会话来信权限策略）",
  permissionEffective: "实际按「{mode}」执行",
  permissionFollow: "跟随全局",
  permissionNoLooser: "全局设置是「请求批准」，这里不能更宽松",
  queued: "{names} 排队中",
  relayFrom: "接力自 {name}",
  replyFailed: "没有回复",
  replyStopped: "已停止",
  retryFailed: "重试没成：{error}",
  routeFailed: "判断出错，由群主 {name} 回复",
  routeInterrupted: "判断被打断，由群主 {name} 回复",
  routeJudging: "群主 {name} 正在判断该谁回复…",
  routePicked: "群主 {name} 安排 {names} 回复",
  routeSelf: "群主 {name} 决定自己回复",
  routeStopped: "已停止，没有安排人回复",
  routeTimedOut: "判断超时，由群主 {name} 回复",
  routeUnsure: "没判断出该谁回复，由群主 {name} 回复",
  saveFailed: "保存失败",
  saveFailedDetail: "保存失败：{error}",
  searchPlaceholder: "搜索拍档",
  sectionAgents: "拍档",
  sectionGroups: "群组",
  sendFailed: "发送失败：{error}",
  sidebarEmpty: "还没有拍档",
  skillAccept: "启用",
  skillAdd: "添加技能",
  skillContentLabel: "做法",
  skillContentPlaceholder: "写下步骤、要检查的地方、模板或例子，支持 Markdown",
  skillDeleteDetail: "它以后不会再用这个技能，内容也一起删掉。",
  skillDeleteTitle: "删除技能「{name}」？",
  skillDescLabel: "什么时候用",
  skillDescPlaceholder: "一两句话说清它做什么、什么时候用",
  skillDraftCard: "{name} 想记下一个技能：{skill}",
  skillDraftMore: "还有 {count} 份待确认",
  skillEdit: "修改技能",
  skillHideContent: "收起内容",
  skillNameHint: "用小写字母、数字和短横线，比如 weekly-report",
  skillNameLabel: "技能名称",
  skillNameTaken: "已经有叫 {name} 的技能了",
  skillReject: "丢弃",
  skillReplaces: "确认后会替换同名的现有技能",
  skillShowContent: "查看内容",
  skillToggle: "启用「{name}」",
  skillsEmpty: "还没有。它发现值得复用的做法时会提一份草稿，你也可以自己添加。",
  skillsFailed: "技能操作失败：{error}",
  skillsHint: "只有它能用的技能。全局技能在「设置 › 技能」里管理。",
  skillsPending: "待确认 · {count}",
  skillsTitle: "技能",
  statusAwaiting: "等你确认",
  statusFailed: "出错了",
  statusReplying: "回复中…",
  stopAll: "全部停止",
  tabChat: "对话",
  tabConfig: "配置",
  tabConfigPending: "配置 · {count}",
  waitingToReply: "等着接话",
  you: "你",
  chatAttachFiles: "添加附件",
  chatCancelShortcut: "取消 (Esc)",
  chatEditMessageLabel: "编辑消息",
  chatSendShortcut: "发送 (Enter)",
  commonAdd: "添加",
  commonCancel: "取消",
  commonCopy: "复制",
  commonCreate: "创建",
  commonDelete: "删除",
  commonDone: "完成",
  commonRetry: "重试",
  commonSave: "保存",
  commonSend: "发送",
  sessionMenuArchive: "归档",
  sessionMenuRename: "重命名",
  settingsPermissionAsk: "请求批准",
  settingsPermissionAuto: "帮我批准",
  settingsPermissionFull: "完全访问",
  sidebarRowUnarchive: "取消归档",
}

const EN_COPY: BotsCopy = {
  archivedGroups: "Archived · {count}",
  charCount: "{count} chars",
  chatPlaceholder: "Message {name}",
  chatUnavailable: "This partner's chat can't be found",
  chooseAvatar: "Choose avatar",
  createFailed: "Couldn't create",
  creating: "Creating…",
  defaultName: "New partner",
  deleteAgent: "Delete partner",
  deleteAgentHint: "Leaves all groups and clears its memory; your chat is archived",
  deleteDetail: "It leaves all its groups and its memory is cleared. Your chat with it moves to Settings › Archived chats.",
  deleteFailed: "Couldn't delete: {error}",
  deleteOwnerNote: "Groups it owns ({groups}) pass to their earliest-joined member.",
  deleteTitle: "Delete “{name}”?",
  descriptionPlaceholder: "One-line description (optional)",
  draftHint: "Pick a model to create it. You can change the name and instructions any time",
  editAgain: "Edit again",
  emptyTitle: "Create a partner and chat with it",
  everyoneDesc: "Ask every member to reply",
  everyoneMention: "everyone",
  failError: "Something went wrong: {error}",
  failInterrupted: "Plume closed midway and the reply was cut off",
  failMaxTurns: "Ran out of steps before finishing",
  failNoReply: "Didn't give a reply this time",
  failNotStarted: "Couldn't start replying",
  failStalled: "Kept repeating the same steps, so it was stopped",
  failUnavailable: "It's no longer in the group, or the message is gone",
  fieldInstructions: "Instructions",
  fieldModel: "Model",
  fieldPeerContact: "Allow workspace session contact",
  fieldPermission: "Permission",
  formerMember: "Former member",
  groupAddMember: "Add member",
  groupCreateFailed: "Couldn't create the group: {error}",
  groupDelete: "Delete group",
  groupDeleteDetail: "The group's messages are deleted too. The partners themselves stay.",
  groupDeleteHint: "Its messages are deleted; the partners stay",
  groupDeleteTitle: 'Delete group "{name}"?',
  groupEmpty: "Send a message to get started. @ someone to pick who replies, or let the owner decide.",
  groupFieldMembers: "Members",
  groupMembers: "{count} members",
  groupMinMembers: "A group needs at least 2 members",
  groupNameLabel: "Group name",
  groupNamePlaceholder: "Defaults to member names",
  groupNoMoreBots: "Every partner is already in this group",
  groupOwner: "Owner",
  groupOwnerHint: "When no one is mentioned, the owner decides who replies",
  groupOwnerMoved: "{name} is now the owner",
  groupOwnerPickFirst: "Pick members first",
  groupPickMembers: "Pick at least 2 members",
  groupPlaceholder: "Message {name}, @ to mention members",
  groupPreview: "{name}: {text}",
  groupProject: "Projects",
  groupProjectAdd: "Add project",
  groupProjectHint: "Partners read code and run commands in the project each task is about; when the group mentions a new project, you'll be asked first.",
  groupProjectPick: "Choose another folder…",
  groupProjectRemove: "Remove {name}",
  groupRemoveAsk: "Remove {name} from {group}?",
  groupRemoveConfirm: "Remove",
  groupRemoveMember: "Remove {name}",
  groupRemoveOwner: "Remove {name}; {next} becomes owner",
  groupRemoveOwnerAsk: "Remove {name} from {group}? {next} becomes owner",
  groupReplying: "{name} is replying…",
  hintEveryone: "Everyone will reply",
  hintOwner: "Owner {name} will decide who replies",
  hintWillReply: "{names} will reply",
  instructionsPlaceholder: "Tell it who it is, what it's good at and how to answer…",
  jobFailed: "Failed",
  jobQueued: "Queued",
  jobRunning: "Replying",
  jobStopped: "Stopped",
  loadFailed: "Couldn't load partners: {error}",
  memberPermission: "Permission: {mode}",
  memoryAdd: "Add memory",
  memoryCount: "{count} saved",
  memoryEdit: "Edit",
  memoryEmpty: "Nothing remembered yet",
  memoryFailed: "Couldn't update memory: {error}",
  memoryHint: "It remembers important things from your chats and recalls them next time. This memory belongs only to this partner, and you can edit it here.",
  memoryOff: "Off: it won't remember anything from your chats.",
  memoryOffKept: "Off: it won't remember new things or use the {count} it already remembers. Turn it back on to pick up where it left off.",
  memoryPlaceholder: "Something it should always remember. Press Enter to save",
  memoryTitle: "Memory",
  memoryToggle: "Remember chats",
  menuMute: "Mute",
  menuPin: "Pin",
  menuUnmute: "Unmute",
  menuUnpin: "Unpin",
  modelGone: "Its model is no longer available. Pick another one.",
  modelRequired: "Choose a model for it",
  modelTip: "The model it uses. Change it in Configure",
  muted: "Muted",
  nameLabel: "Name",
  nameSeparator: ", ",
  newAgent: "New partner",
  newGroup: "New group",
  noMatch: "No matching partners",
  noTextModel: "No text model yet. Add one in Settings › Models first",
  noticeProjectAccept: "Add",
  noticeProjectAdded: "Added to projects: {name}",
  noticeProjectDecline: "No",
  noticeProjectSuggest: "Add “{name}” to this group’s projects?",
  peerContactDetail: "When enabled, other sessions in your workspace can discover and message this partner (subject to inbound peer policy)",
  permissionEffective: "Actually runs as “{mode}”",
  permissionFollow: "Follow global",
  permissionNoLooser: "The global setting is “Ask for approval”, so this can't be looser",
  queued: "{names} queued",
  relayFrom: "Relayed from {name}",
  replyFailed: "No reply",
  replyStopped: "Stopped",
  retryFailed: "Couldn't retry: {error}",
  routeFailed: "Deciding failed, so owner {name} replies",
  routeInterrupted: "Deciding was cut off, so owner {name} replies",
  routeJudging: "Owner {name} is deciding who should reply…",
  routePicked: "Owner {name} asked {names} to reply",
  routeSelf: "Owner {name} will reply",
  routeStopped: "Stopped before anyone was asked to reply",
  routeTimedOut: "Deciding took too long, so owner {name} replies",
  routeUnsure: "Couldn't tell who should reply, so owner {name} replies",
  saveFailed: "Save failed",
  saveFailedDetail: "Couldn't save: {error}",
  searchPlaceholder: "Search partners",
  sectionAgents: "Partners",
  sectionGroups: "Groups",
  sendFailed: "Couldn't send: {error}",
  sidebarEmpty: "No partners yet",
  skillAccept: "Enable",
  skillAdd: "Add skill",
  skillContentLabel: "Instructions",
  skillContentPlaceholder: "Steps, checks, templates or examples. Markdown works.",
  skillDeleteDetail: "It won't use this skill anymore, and its content is deleted too.",
  skillDeleteTitle: "Delete the skill “{name}”?",
  skillDescLabel: "When to use it",
  skillDescPlaceholder: "One or two sentences on what it does and when to use it",
  skillDraftCard: "{name} wants to save a skill: {skill}",
  skillDraftMore: "{count} more to review",
  skillEdit: "Edit skill",
  skillHideContent: "Hide content",
  skillNameHint: "Lowercase letters, digits and hyphens, e.g. weekly-report",
  skillNameLabel: "Skill name",
  skillNameTaken: "There's already a skill called {name}",
  skillReject: "Discard",
  skillReplaces: "Enabling it replaces the existing skill with the same name",
  skillShowContent: "Show content",
  skillToggle: "Enable {name}",
  skillsEmpty: "None yet. It proposes a draft when it finds something worth reusing, or you can add one yourself.",
  skillsFailed: "Couldn't update skills: {error}",
  skillsHint: "Skills only this partner uses. Manage global skills in Settings › Skills.",
  skillsPending: "To review · {count}",
  skillsTitle: "Skills",
  statusAwaiting: "Waiting for you",
  statusFailed: "Something went wrong",
  statusReplying: "Replying…",
  stopAll: "Stop all",
  tabChat: "Chat",
  tabConfig: "Configure",
  tabConfigPending: "Configure · {count}",
  waitingToReply: "up next",
  you: "You",
  chatAttachFiles: "Attach files",
  chatCancelShortcut: "Cancel (Esc)",
  chatEditMessageLabel: "Edit message",
  chatSendShortcut: "Send (Enter)",
  commonAdd: "Add",
  commonCancel: "Cancel",
  commonCopy: "Copy",
  commonCreate: "Create",
  commonDelete: "Delete",
  commonDone: "Done",
  commonRetry: "Retry",
  commonSave: "Save",
  commonSend: "Send",
  sessionMenuArchive: "Archive",
  sessionMenuRename: "Rename",
  settingsPermissionAsk: "Ask",
  settingsPermissionAuto: "Auto-approve",
  settingsPermissionFull: "Full access",
  sidebarRowUnarchive: "Unarchive",
}

const ANIMAL_ZH: Record<string, string> = {
  fox: "小狐狸",
  cat: "小猫",
  shiba: "柴犬",
  rabbit: "小兔",
  panda: "熊猫",
  bear: "小熊",
  owl: "猫头鹰",
  penguin: "企鹅",
  koala: "考拉",
  otter: "水獭",
  deer: "小鹿",
  duck: "小鸭",
  squirrel: "松鼠",
  whale: "鲸鱼",
  hedgehog: "刺猬",
  sheep: "小羊",
}

const ANIMAL_EN: Record<string, string> = {
  fox: "Fox",
  cat: "Cat",
  shiba: "Shiba",
  rabbit: "Rabbit",
  panda: "Panda",
  bear: "Bear",
  owl: "Owl",
  penguin: "Penguin",
  koala: "Koala",
  otter: "Otter",
  deer: "Deer",
  duck: "Duck",
  squirrel: "Squirrel",
  whale: "Whale",
  hedgehog: "Hedgehog",
  sheep: "Sheep",
}

export function isZhLocale(locale: string): boolean {
  return String(locale || "").toLowerCase().startsWith("zh")
}

export function copyOf(locale: string): BotsCopy {
  return isZhLocale(locale) ? ZH_COPY : EN_COPY
}

export function animalLabel(locale: string, key: string): string {
  const table = isZhLocale(locale) ? ANIMAL_ZH : ANIMAL_EN
  return table[key] || key
}

export function fmt(template: string, vars: Record<string, string | number>): string {
  let out = template
  for (const k of Object.keys(vars)) {
    out = out.split("{" + k + "}").join(String(vars[k]))
  }
  return out
}

export function permLabel(perm: string, c: BotsCopy): string {
  if (perm === PERM_ASK) return c.settingsPermissionAsk
  if (perm === PERM_AUTO) return c.settingsPermissionAuto
  return c.settingsPermissionFull
}

export function failText(m: GroupMessage, c: BotsCopy): string {
  switch (m.reason) {
    case FAIL_ERROR:
      return m.error ? fmt(c.failError, { error: m.error }) : c.jobFailed
    case FAIL_MAX_TURNS:
      return c.failMaxTurns
    case FAIL_STALLED:
      return c.failStalled
    case FAIL_INTERRUPTED:
      return c.failInterrupted
    case FAIL_NO_REPLY:
      return c.failNoReply
    case FAIL_NOT_STARTED:
      return c.failNotStarted
    case FAIL_UNAVAILABLE:
      return c.failUnavailable
    default:
      return c.replyFailed
  }
}

export function baseName(rawPath: string): string {
  const clean = String(rawPath || "").replace(/[\\/]+$/, "")
  if (!clean) return rawPath || ""
  const slash = Math.max(clean.lastIndexOf("/"), clean.lastIndexOf("\\"))
  return slash >= 0 ? clean.slice(slash + 1) : clean
}

export function shortPath(rawPath: string, maxLen: number): string {
  const s = String(rawPath || "")
  if (s.length <= maxLen || maxLen < 8) return s
  const keep = Math.floor((maxLen - 1) / 2)
  return s.slice(0, keep) + "…" + s.slice(s.length - keep)
}

export function formatClock(ms: number): string {
  if (!ms || ms <= 0) return ""
  const at = new Date(ms)
  const now = new Date()
  const hh = String(at.getHours()).padStart(2, "0")
  const mm = String(at.getMinutes()).padStart(2, "0")
  if (
    at.getFullYear() === now.getFullYear() &&
    at.getMonth() === now.getMonth() &&
    at.getDate() === now.getDate()
  ) {
    return `${hh}:${mm}`
  }
  return `${at.getMonth() + 1}/${at.getDate()} ${hh}:${mm}`
}

export function userCopyPayload(m: GroupMessage): string {
  if (String(m.text || "").trim() !== "") return m.text
  return (m.attachments || []).map((p) => baseName(p)).join("\n")
}

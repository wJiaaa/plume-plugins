import { Box, Column, For, Row, Show, Spacer, Text, createMemo, createSignal, onCleanup } from "mygo/ui"
import {
  PlumeBadge,
  PlumeButton,
  PlumeCallout,
  PlumeCard,
  PlumeConfirmDialog,
  PlumeDialog,
  PlumeHost,
  PlumeIcon,
  PlumeIconButton,
  PlumeSelect,
  PlumeSwitch,
  PlumeTextField,
  onEvent,
  useSignal,
} from "mygo/go"
import { copyForLocale } from "./i18n"
import { defaultTheme, withAlpha, type ThemeTokens } from "./theme"
import {
  PLATFORMS,
  accountDisplayTitle,
  accountSubtitle,
  platformInfoFor,
  tokenCreateUrlFor,
  type AccountView,
  type AccountsListResponse,
  type Platform,
} from "./types"

const PLATFORM_SELECT_OPTIONS = JSON.stringify(
  PLATFORMS.map((p) => ({ id: p.id, label: p.name })),
)

export default function PRSettings() {
  const [hostLocale] = useSignal<string>("locale")
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const th = () => themeSig() || defaultTheme
  const copy = createMemo(() => copyForLocale(hostLocale()))

  const [accounts, setAccounts] = createSignal<AccountView[]>([])
  const [accountErrors, setAccountErrors] = createSignal<Record<string, string>>({})
  const [errMsg, setErrMsg] = createSignal<string>("")
  const [verifying, setVerifying] = createSignal<boolean>(false)

  const [dialogOpen, setDialogOpen] = createSignal<boolean>(false)
  const [editingId, setEditingId] = createSignal<string>("")
  const [platform, setPlatform] = createSignal<Platform>("github")
  const [baseUrl, setBaseUrl] = createSignal<string>("https://github.com")
  const [label, setLabel] = createSignal<string>("")
  const [token, setToken] = createSignal<string>("")
  const [dialogErr, setDialogErr] = createSignal<string>("")

  const [deleteTarget, setDeleteTarget] = createSignal<AccountView | null>(null)

  let disposed = false
  onCleanup(() => {
    disposed = true
    setToken("")
  })

  const accountsById = createMemo(() => {
    const map = new Map<string, AccountView>()
    for (const a of accounts()) map.set(a.id, a)
    return map
  })

  const applyResp = (resp: AccountsListResponse) => {
    setAccounts(Array.isArray(resp?.accounts) ? resp.accounts : [])
    setAccountErrors(resp?.accountErrors || {})
  }

  const loadAccounts = async () => {
    try {
      const resp = (await PlumeHost.rpc("pr.accounts.list", {})) as AccountsListResponse
      if (!disposed) {
        setErrMsg("")
        applyResp(resp)
      }
    } catch (e: any) {
      if (!disposed) setErrMsg(String(e?.message ?? e))
    }
  }

  setTimeout(() => {
    if (!disposed) void loadAccounts()
  }, 0)

  onEvent("pr.accounts.changed", () => {
    void loadAccounts()
  })

  const closeEditor = () => {
    if (verifying()) return
    // 关闭/取消立即清零内存明文令牌，严禁残留
    setToken("")
    setDialogErr("")
    setDialogOpen(false)
  }

  const openAddDialog = () => {
    setToken("")
    setEditingId("")
    setPlatform("github")
    setBaseUrl(platformInfoFor("github").defaultBaseUrl)
    setLabel("")
    setDialogErr("")
    setDeleteTarget(null)
    setErrMsg("")
    setDialogOpen(true)
  }

  const openEditDialog = (acct: AccountView) => {
    // 编辑态严禁回显明文令牌，token 始终留空
    setToken("")
    setEditingId(acct.id)
    setPlatform(acct.platform)
    setBaseUrl(acct.baseUrl)
    setLabel(acct.label)
    setDialogErr("")
    setDeleteTarget(null)
    setErrMsg("")
    setDialogOpen(true)
  }

  const handlePlatformChange = (next: string) => {
    const p = (next || "github") as Platform
    const prevDefault = platformInfoFor(platform()).defaultBaseUrl
    setPlatform(p)
    const cur = baseUrl().trim()
    if (!cur || cur === prevDefault) {
      setBaseUrl(platformInfoFor(p).defaultBaseUrl)
    }
    setDialogErr("")
  }

  const handleSave = async () => {
    if (verifying()) return
    const isEdit = editingId() !== ""
    const tok = token().trim()
    if (!isEdit && !tok) {
      setDialogErr(copy().settingsTokenRequired)
      return
    }
    setVerifying(true)
    setDialogErr("")
    try {
      const resp = (await PlumeHost.rpc("pr.accounts.save", {
        id: editingId(),
        platform: platform(),
        baseUrl: baseUrl().trim(),
        label: label().trim(),
        token: tok,
      })) as AccountsListResponse
      if (disposed) {
        setToken("")
        return
      }
      setToken("")
      setDialogOpen(false)
      setErrMsg("")
      applyResp(resp)
    } catch (e: any) {
      if (!disposed) {
        setDialogErr(String(e?.message ?? e))
      }
    } finally {
      if (!disposed) setVerifying(false)
    }
  }

  const handleToggleEnabled = async (acct: AccountView, enabled: boolean) => {
    try {
      const resp = (await PlumeHost.rpc("pr.accounts.set_enabled", {
        id: acct.id,
        enabled,
      })) as AccountsListResponse
      if (!disposed) {
        setErrMsg("")
        applyResp(resp)
      }
    } catch (e: any) {
      if (!disposed) setErrMsg(String(e?.message ?? e))
    }
  }

  const handleConfirmDelete = async () => {
    const target = deleteTarget()
    if (!target || verifying()) return
    setDeleteTarget(null)
    try {
      const resp = (await PlumeHost.rpc("pr.accounts.delete", { id: target.id })) as AccountsListResponse
      if (!disposed) {
        setErrMsg("")
        applyResp(resp)
      }
    } catch (e: any) {
      if (!disposed) setErrMsg(String(e?.message ?? e))
    }
  }

  return (
    <Column key="pr-settings-body" style={{ width: "fill", gap: 16 }}>
      <Show when={() => errMsg() !== ""}>
        <PlumeCallout tone="danger" icon="circle-alert" text={errMsg} />
      </Show>

      {/* 顶部操作栏：添加账号（主钮）+ 拉取请求页（仅有账号时展示） */}
      <Row key="pr-settings-top-actions" style={{ width: "fill", align: "center", gap: 8 }}>
        <PlumeButton
          key="pr-settings-add-btn"
          text={() => copy().settingsAddAccount}
          icon="plus"
          tone="primary"
          size="md"
          onClick={openAddDialog}
        />
        <Show when={() => accounts().length > 0}>
          <PlumeButton
            key="pr-settings-open-page-btn"
            text={() => copy().settingsOpenPage}
            icon="git-pull-request-arrow"
            tone="outline"
            size="md"
            onClick={() => void PlumeHost.rpcWithGesture("pr.accounts.open_page", {})}
          />
        </Show>
        <Spacer />
      </Row>

      {/* 无账号引导空卡 */}
      <Show when={() => accounts().length === 0}>
        <PlumeCard
          key="pr-settings-empty-card"
          variant="settings"
          padX={16}
          padY={24}
          style={{ width: "fill", align: "center", justify: "center" }}
        >
          <Text
            style={{
              fontSize: 12,
              lineHeight: 1.5,
              color: () => th().inkMuted,
              textAlign: "center",
            }}
          >
            {() => copy().settingsNoAccounts}
          </Text>
        </PlumeCard>
      </Show>

      {/* 单卡分组账号列表 */}
      <Show when={() => accounts().length > 0}>
        <PlumeCard key="pr-settings-acct-list" variant="settings" flush dividers style={{ width: "fill" }}>
          <For each={accounts} keyFn={(a: AccountView) => a.id}>
            {(initAcct: AccountView) => {
              const cur = () => accountsById().get(initAcct.id) || initAcct
              const acctErr = () => accountErrors()[initAcct.id] || ""
              return (
                <Row
                  key={`pr-acct-row-${initAcct.id}`}
                  style={{
                    width: "fill",
                    padding: [12, 16, 12, 16],
                    gap: 12,
                    align: "center",
                    background: "transparent",
                    hover: () => ({ background: withAlpha(th().cardHover, 0.6) }),
                  }}
                >
                  <PlumeIcon name={() => `brand:${cur().platform}`} size={32} />

                  <Column style={{ grow: 1, minWidth: 0, gap: 4 }}>
                    <Row style={{ width: "fill", align: "center", gap: 8, wrap: true }}>
                      <Text
                        style={{
                          fontSize: 13.5,
                          fontWeight: "medium",
                          singleLine: true,
                          color: () => th().ink,
                        }}
                      >
                        {() => accountDisplayTitle(cur())}
                      </Text>
                      <PlumeBadge
                        text={() => platformInfoFor(cur().platform).name}
                        tone="neutral"
                        dot={false}
                      />
                      <Show when={() => cur().hasToken}>
                        <PlumeBadge text={() => copy().settingsTokenSaved} tone="success" dot />
                      </Show>
                      <Show when={() => !cur().hasToken}>
                        <PlumeBadge text={() => copy().settingsTokenMissing} tone="warning" dot />
                      </Show>
                    </Row>

                    <Text style={{ fontSize: 11.5, singleLine: true, color: () => th().inkMuted }}>
                      {() => accountSubtitle(cur())}
                    </Text>

                    <Show when={() => acctErr() !== ""}>
                      <Text style={{ fontSize: 12, lineHeight: 1.45, color: () => th().danger }}>
                        {acctErr}
                      </Text>
                    </Show>
                  </Column>

                  <Row style={{ noShrink: true, align: "center", gap: 6 }}>
                    <PlumeSwitch
                      key={`pr-acct-sw-${initAcct.id}`}
                      label={() => accountDisplayTitle(cur())}
                      checked={() => cur().enabled}
                      onChange={(next: boolean) => void handleToggleEnabled(cur(), next)}
                    />
                    <PlumeIconButton
                      key={`pr-acct-edit-${initAcct.id}`}
                      icon="pencil"
                      size={28}
                      iconSize={14}
                      tooltip={() => copy().settingsEditAccount}
                      onClick={() => openEditDialog(cur())}
                    />
                    <PlumeIconButton
                      key={`pr-acct-del-${initAcct.id}`}
                      icon="trash-2"
                      size={28}
                      iconSize={14}
                      tone="ghost"
                      tooltip={() => copy().settingsDeleteBtn}
                      onClick={() => setDeleteTarget(cur())}
                    />
                  </Row>
                </Row>
              )
            }}
          </For>
        </PlumeCard>
      </Show>

      {/* 添加 / 编辑账号弹窗 */}
      <PlumeDialog
        key="pr-acct-ed-dialog"
        open={dialogOpen}
        title={() => (editingId() ? copy().settingsEditAccount : copy().settingsAddAccount)}
        width={520}
        cancelLabel={() => copy().confirmCancel}
        confirmLabel={() => (verifying() ? copy().settingsVerifying : copy().settingsVerifyAndSave)}
        confirmTone="primary"
        cancelDisabled={verifying}
        confirmDisabled={verifying}
        onClose={closeEditor}
        onConfirm={() => void handleSave()}
      >
        <Column style={{ width: "fill", gap: 12 }}>
          <PlumeSelect
            key="pr-ed-plat"
            label={() => copy().settingsPlatform}
            value={platform}
            options={PLATFORM_SELECT_OPTIONS}
            disabled={() => editingId() !== "" || verifying()}
            onChange={handlePlatformChange}
          />

          <PlumeTextField
            key="pr-ed-url-in"
            label={() => copy().settingsBaseUrl}
            value={baseUrl}
            placeholder={() => platformInfoFor(platform()).defaultBaseUrl}
            monospace
            disabled={verifying}
            onChange={(v: string) => setBaseUrl(v)}
          />

          <Column style={{ width: "fill", gap: 4 }}>
            <PlumeTextField
              key="pr-ed-tok-in"
              label={() => copy().settingsToken}
              value={token}
              placeholder={() =>
                editingId() ? copy().settingsTokenEditPlaceholder : copy().settingsTokenPlaceholder
              }
              password
              monospace
              disabled={verifying}
              onChange={(v: string) => setToken(v)}
            />
            <Text style={{ fontSize: 11.5, color: () => th().inkMuted }}>
              {() => copy().settingsTokenHint}
            </Text>
          </Column>

          {/* 所需权限与前往创建令牌独立说明框 */}
          <Column
            key="pr-ed-scopes-box"
            style={{
              width: "fill",
              padding: [10, 12, 10, 12],
              gap: 6,
              borderWidth: 1,
              radius: () => th().radiusSM,
              background: () => th().card,
              borderColor: () => th().lineSoft,
            }}
          >
            <Row style={{ width: "fill", align: "center" }}>
              <Text
                style={{
                  fontSize: 11.5,
                  fontWeight: "medium",
                  color: () => th().ink,
                  grow: 1,
                  minWidth: 0,
                }}
              >
                {() => copy().settingsScopesLabel}
              </Text>
              <PlumeButton
                key="pr-ed-create-tok-link"
                text={() => copy().settingsCreateTokenLink}
                icon="external-link"
                tone="ghost"
                size="xs"
                disabled={verifying}
                onClick={() =>
                  void PlumeHost.openExternal(tokenCreateUrlFor(platform(), baseUrl())).catch((err: any) => {
                    if (!disposed) PlumeHost.notify(String(err?.message ?? err), "error")
                  })
                }
              />
            </Row>
            <Text style={{ fontSize: 11.5, lineHeight: 1.45, color: () => th().inkMuted }}>
              {() => copy().scopesFor(platform())}
            </Text>
          </Column>

          <PlumeTextField
            key="pr-ed-lbl-in"
            label={() => copy().settingsLabel}
            value={label}
            placeholder={() => platformInfoFor(platform()).name}
            disabled={verifying}
            onChange={(v: string) => setLabel(v)}
          />

          <Show when={() => dialogErr() !== ""}>
            <Text style={{ fontSize: 12, color: () => th().danger }}>{dialogErr}</Text>
          </Show>
        </Column>
      </PlumeDialog>

      {/* 删除确认弹窗 */}
      <PlumeConfirmDialog
        key="pr-acct-del-dialog"
        open={() => deleteTarget() !== null}
        title={() => copy().settingsDeleteTitle}
        detail={() => {
          const t = deleteTarget()
          return t ? copy().settingsDeleteDetail(accountDisplayTitle(t)) : ""
        }}
        cancelLabel={() => copy().confirmCancel}
        confirmLabel={() => copy().settingsDeleteBtn}
        confirmTone="danger"
        onCancel={() => setDeleteTarget(null)}
        onConfirm={() => void handleConfirmDelete()}
      />
    </Column>
  )
}

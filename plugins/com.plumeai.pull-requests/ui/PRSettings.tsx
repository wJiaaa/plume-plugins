import { Column, For, Row, Show, Spacer, Text, createMemo, createSignal } from "mygo/ui"
import {
  PlumeBadge,
  PlumeButton,
  PlumeCallout,
  PlumeCard,
  PlumeConfirmDialog,
  PlumeDialog,
  PlumeEmptyState,
  PlumeHost,
  PlumeSelect,
  PlumeSwitch,
  PlumeTextField,
  onEvent,
  useSignal,
} from "mygo/go"
import { copyForLocale } from "./i18n"
import { defaultTheme, type ThemeTokens } from "./theme"
import {
  PLATFORMS,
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
  const [status, setStatus] = createSignal<string>("")
  const [statusTone, setStatusTone] = createSignal<"success" | "danger">("success")
  const [busy, setBusy] = createSignal<boolean>(false)

  const [dialogOpen, setDialogOpen] = createSignal<boolean>(false)
  const [editingId, setEditingId] = createSignal<string>("")
  const [platform, setPlatform] = createSignal<Platform>("github")
  const [baseUrl, setBaseUrl] = createSignal<string>("https://github.com")
  const [label, setLabel] = createSignal<string>("")
  const [token, setToken] = createSignal<string>("")
  const [dialogErr, setDialogErr] = createSignal<string>("")

  const [deleteTarget, setDeleteTarget] = createSignal<AccountView | null>(null)

  const applyResp = (resp: AccountsListResponse) => {
    setAccounts(Array.isArray(resp?.accounts) ? resp.accounts : [])
    setAccountErrors(resp?.accountErrors || {})
  }

  const loadAccounts = async () => {
    try {
      const resp = (await PlumeHost.rpc("pr.accounts.list", {})) as AccountsListResponse
      applyResp(resp)
    } catch (e: any) {
      setStatusTone("danger")
      setStatus(String(e?.message ?? e))
    }
  }

  setTimeout(() => {
    void loadAccounts()
  }, 0)

  onEvent("pr.accounts.changed", () => {
    void loadAccounts()
  })

  const openAddDialog = () => {
    setEditingId("")
    setPlatform("github")
    setBaseUrl(platformInfoFor("github").defaultBaseUrl)
    setLabel("")
    setToken("")
    setDialogErr("")
    setDialogOpen(true)
  }

  const openEditDialog = (acct: AccountView) => {
    setEditingId(acct.id)
    setPlatform(acct.platform)
    setBaseUrl(acct.baseUrl)
    setLabel(acct.label)
    setToken("")
    setDialogErr("")
    setDialogOpen(true)
  }

  const handlePlatformChange = (next: string) => {
    const p = (next || "github") as Platform
    const prevMeta = platformInfoFor(platform())
    setPlatform(p)
    if (!baseUrl().trim() || baseUrl().trim() === prevMeta.defaultBaseUrl) {
      setBaseUrl(platformInfoFor(p).defaultBaseUrl)
    }
  }

  const handleSave = async () => {
    if (busy()) return
    setBusy(true)
    setDialogErr("")
    try {
      const resp = (await PlumeHost.rpc("pr.accounts.save", {
        id: editingId(),
        platform: platform(),
        baseUrl: baseUrl().trim(),
        label: label().trim(),
        token: token().trim(),
      })) as AccountsListResponse
      applyResp(resp)
      setDialogOpen(false)
      setToken("")
      setStatusTone("success")
      setStatus(copy().accountSaved)
    } catch (e: any) {
      setDialogErr(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }

  const handleToggleEnabled = async (acct: AccountView, enabled: boolean) => {
    try {
      const resp = (await PlumeHost.rpc("pr.accounts.set_enabled", {
        id: acct.id,
        enabled,
      })) as AccountsListResponse
      applyResp(resp)
    } catch (e: any) {
      setStatusTone("danger")
      setStatus(String(e?.message ?? e))
    }
  }

  const handleConfirmDelete = async () => {
    const target = deleteTarget()
    if (!target || busy()) return
    setBusy(true)
    try {
      const resp = (await PlumeHost.rpc("pr.accounts.delete", { id: target.id })) as AccountsListResponse
      applyResp(resp)
      setDeleteTarget(null)
      setStatusTone("success")
      setStatus(copy().accountDeleted)
    } catch (e: any) {
      setStatusTone("danger")
      setStatus(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }

  const currentScopeHint = createMemo(() => {
    const info = platformInfoFor(platform())
    return copy().isEn ? info.scopesEn : info.scopesZh
  })

  return (
    <Column style={{ width: "fill", gap: 12 }}>
      <Row style={{ width: "fill", align: "center", gap: 10 }}>
        <Column style={{ grow: 1, minWidth: 0, gap: 4 }}>
          <Text style={{ fontSize: 15, fontWeight: "semibold", color: () => th().ink }}>
            {() => copy().settingsTitle}
          </Text>
          <Text style={{ fontSize: 12.5, color: () => th().inkMuted }}>
            {() => copy().settingsDesc}
          </Text>
        </Column>
        <PlumeButton
          key="pr-set-open-page"
          text={() => copy().openPRPage}
          icon="git-pull-request"
          tone="ghost"
          size="sm"
          onClick={() => void PlumeHost.rpcWithGesture("pr.accounts.open_page", {})}
        />
        <PlumeButton
          key="pr-set-add"
          text={() => copy().addAccount}
          icon="plus"
          tone="primary"
          size="sm"
          onClick={openAddDialog}
        />
      </Row>

      <Show when={() => status() !== ""}>
        <PlumeCallout tone={statusTone} text={status} />
      </Show>

      <Show when={() => accounts().length === 0}>
        <PlumeCard variant="settings" padX={16} padY={24} style={{ width: "fill" }}>
          <PlumeEmptyState
            key="pr-set-empty"
            icon="git-pull-request"
            title={() => copy().noAccountsConnected}
            subtitle={() => copy().noAccountsConnectedSub}
            actionLabel={() => copy().addAccount}
            actionTone="primary"
            onAction={openAddDialog}
          />
        </PlumeCard>
      </Show>

      <Show when={() => accounts().length > 0}>
        <PlumeCard variant="settings" flush dividers style={{ width: "fill" }}>
          <For each={accounts} keyFn={(a: AccountView) => a.id}>
            {(a: AccountView) => {
              const acctErr = () => accountErrors()[a.id] || ""
              const displayTitle = () => a.label || `${platformInfoFor(a.platform).name} (@${a.username})`
              return (
                <Column style={{ width: "fill", padding: [12, 16, 12, 16], gap: 8 }}>
                  <Row style={{ width: "fill", align: "center", gap: 10 }}>
                    <Column style={{ grow: 1, minWidth: 0, gap: 3 }}>
                      <Row style={{ align: "center", gap: 6, wrap: true }}>
                        <Text style={{ fontSize: 13.5, fontWeight: "semibold", color: () => th().ink }}>
                          {displayTitle}
                        </Text>
                        <PlumeBadge text={platformInfoFor(a.platform).name} tone="info" />
                        <PlumeBadge
                          text={() => (a.enabled ? copy().accountEnabled : copy().accountDisabled)}
                          tone={() => (a.enabled ? "success" : "neutral")}
                        />
                      </Row>
                      <Text style={{ fontSize: 12, color: () => th().inkMuted }}>
                        {`@${a.username} · ${a.baseUrl}`}
                      </Text>
                    </Column>

                    <PlumeSwitch
                      key={`pr-acct-en-${a.id}`}
                      checked={a.enabled}
                      onChange={(next: boolean) => void handleToggleEnabled(a, next)}
                    />
                    <PlumeButton
                      key={`pr-acct-edit-${a.id}`}
                      text={() => copy().edit}
                      tone="ghost"
                      size="xs"
                      onClick={() => openEditDialog(a)}
                    />
                    <PlumeButton
                      key={`pr-acct-del-${a.id}`}
                      text={() => copy().del}
                      tone="danger"
                      size="xs"
                      onClick={() => setDeleteTarget(a)}
                    />
                  </Row>

                  <Show when={() => acctErr() !== ""}>
                    <PlumeCallout tone="warning" text={acctErr} />
                  </Show>
                </Column>
              )
            }}
          </For>
        </PlumeCard>
      </Show>

      <PlumeDialog
        key="pr-acct-dialog"
        open={dialogOpen}
        title={() => (editingId() ? copy().dialogEditTitle : copy().dialogAddTitle)}
        width={480}
        cancelLabel={() => copy().cancel}
        confirmLabel={() => (busy() ? copy().saving : copy().verifyAndSave)}
        confirmTone="primary"
        confirmDisabled={busy}
        onClose={() => !busy() && setDialogOpen(false)}
        onConfirm={() => void handleSave()}
      >
        <Column style={{ width: "fill", gap: 12 }}>
          <Show when={() => dialogErr() !== ""}>
            <PlumeCallout tone="danger" text={dialogErr} />
          </Show>

          <PlumeSelect
            key="pr-dlg-platform"
            label={() => copy().fieldPlatform}
            value={platform}
            options={PLATFORM_SELECT_OPTIONS}
            disabled={() => editingId() !== ""}
            onChange={handlePlatformChange}
          />

          <Column style={{ width: "fill", gap: 4 }}>
            <PlumeTextField
              key="pr-dlg-baseurl"
              label={() => copy().fieldBaseUrl}
              value={baseUrl}
              placeholder={() => platformInfoFor(platform()).defaultBaseUrl}
              monospace
              onChange={(v: string) => setBaseUrl(v)}
            />
            <Text style={{ fontSize: 11.5, color: () => th().inkMuted }}>
              {() => copy().fieldBaseUrlHint}
            </Text>
          </Column>

          <PlumeTextField
            key="pr-dlg-label"
            label={() => copy().fieldLabel}
            value={label}
            placeholder={() => copy().fieldLabelPlaceholder}
            onChange={(v: string) => setLabel(v)}
          />

          <Column style={{ width: "fill", gap: 6 }}>
            <Row style={{ width: "fill", align: "center" }}>
              <Text style={{ fontSize: 12, fontWeight: "medium", color: () => th().ink }}>
                {() => copy().fieldToken}
              </Text>
              <Spacer />
              <PlumeButton
                key="pr-dlg-token-url"
                text={() => copy().openTokenPage}
                icon="external-link"
                tone="ghost"
                size="xs"
                onClick={() => void PlumeHost.openExternal(tokenCreateUrlFor(platform(), baseUrl()))}
              />
            </Row>
            <PlumeTextField
              key="pr-dlg-token"
              value={token}
              placeholder={() =>
                editingId() ? copy().fieldTokenEditPlaceholder : copy().fieldTokenPlaceholder
              }
              password
              monospace
              onChange={(v: string) => setToken(v)}
            />
            <Text style={{ fontSize: 11.5, color: () => th().inkMuted }}>
              {currentScopeHint}
            </Text>
          </Column>
        </Column>
      </PlumeDialog>

      <PlumeConfirmDialog
        key="pr-acct-del-confirm"
        open={() => deleteTarget() !== null}
        title={() => copy().deleteTitle}
        detail={() => {
          const t = deleteTarget()
          return t ? copy().deleteDetail(t.label || `@${t.username}`) : ""
        }}
        icon="trash-2"
        cancelLabel={() => copy().cancel}
        confirmLabel={() => copy().confirmDelete}
        confirmTone="danger"
        confirmDisabled={busy}
        onCancel={() => setDeleteTarget(null)}
        onConfirm={() => void handleConfirmDelete()}
      />
    </Column>
  )
}

import { Column, Row, Box, Text, Spacer, Show, For, createSignal, createMemo } from "mygo/ui"
import {
  PlumeHost,
  PlumeButton,
  PlumeIconButton,
  PlumeIcon,
  PlumeDialog,
  PlumeTextField,
  PlumeBadge,
  PlumeScrollView,
  useSignal,
} from "mygo/go"
import type {
  BatchResult,
  BatchSnapshot,
  ImportPreview,
  ImportPreviewRow,
  LocalConfigHost,
  SSHCopy,
  SSHHostView,
  SSHSession,
  TOFUChallenge,
} from "./i18n"
import { clipRunes, defaultTheme, formatEndpoint, type ThemeTokens } from "./theme"

function normalizeTags(raw: string): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const part of raw.split(",")) {
    const t = part.trim()
    if (t && !seen.has(t)) {
      seen.add(t)
      out.push(t)
    }
  }
  return out
}

// HostFormDialog 1:1 对齐原版 host_form_modal.go + host_form_auth.go：
// 四钮认证方式切换、条件显隐密码/私钥字段、眼睛显隐掩码切换、标签字段、删除/测试连接/取消/保存底栏。
export function HostFormDialog(props: {
  open: () => boolean
  editing: () => SSHHostView | null
  groupHint: () => string
  copy: () => SSHCopy
  onClose: () => void
  onSaved: () => void
  onRequestDelete?: (host: SSHHostView) => void
}) {
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const th = () => themeSig() || defaultTheme

  const init = props.editing()
  const isEdit = Boolean(init?.id)
  const [name, setName] = createSignal(init?.name || "")
  const [group, setGroup] = createSignal(init?.group || props.groupHint() || "")
  const [tags, setTags] = createSignal(Array.isArray(init?.tags) ? init!.tags!.join(", ") : "")
  const [address, setAddress] = createSignal(init?.address || "")
  const [port, setPort] = createSignal(String(init?.port || 22))
  const [user, setUser] = createSignal(init?.user || "root")
  const [authType, setAuthType] = createSignal(init?.authType || "auto")
  const [password, setPassword] = createSignal("")
  const [showPwd, setShowPwd] = createSignal(false)
  const [keyPath, setKeyPath] = createSignal(init?.keyPath || "")
  const [passphrase, setPassphrase] = createSignal("")
  const [showPass, setShowPass] = createSignal(false)
  const [proxyJump, setProxyJump] = createSignal(init?.proxyJump || "")
  const [notes, setNotes] = createSignal(init?.notes || "")

  const [saving, setSaving] = createSignal(false)
  const [testing, setTesting] = createSignal(false)
  const [testMsg, setTestMsg] = createSignal("")
  const [testOK, setTestOK] = createSignal(false)
  const [errMsg, setErrMsg] = createSignal("")

  const handleSave = async () => {
    if (saving()) return
    setErrMsg("")
    const pNum = Number(port().trim())
    if (!Number.isInteger(pNum) || pNum < 1 || pNum > 65535) {
      setErrMsg(`${props.copy().formPort}: 1-65535`)
      return
    }
    if (!name().trim() || !address().trim() || !user().trim()) {
      setErrMsg(`${props.copy().formName} / ${props.copy().formAddress} / ${props.copy().formUser}`)
      return
    }
    if (!isEdit && authType() === "password" && password() === "") {
      setErrMsg(props.copy().formPasswordRequired)
      return
    }
    setSaving(true)
    try {
      await PlumeHost.rpc("ssh.host.save", {
        id: init?.id || "",
        name: name().trim(),
        group: group().trim(),
        address: address().trim(),
        port: pNum,
        user: user().trim(),
        authType: authType(),
        password: password(),
        keyPath: keyPath().trim(),
        passphrase: passphrase(),
        proxyJump: proxyJump().trim(),
        tags: normalizeTags(tags()),
        notes: notes().trim(),
      })
      setPassword("")
      setPassphrase("")
      props.onSaved()
      props.onClose()
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    } finally {
      setSaving(false)
    }
  }

  const handleTest = async () => {
    if (testing()) return
    setErrMsg("")
    setTestOK(false)
    setTestMsg(props.copy().testingConn)
    setTesting(true)
    try {
      const res = await PlumeHost.rpc("ssh.host.test", {
        hostId: init?.id || "",
        address: address().trim(),
        port: Number(port()) || 22,
        user: user().trim(),
        authType: authType(),
        password: password(),
        keyPath: keyPath().trim(),
        passphrase: passphrase(),
        proxyJump: proxyJump().trim(),
      })
      if (res?.ok) {
        setTestOK(true)
        setTestMsg(props.copy().testSuccess(Number(res.latencyMs || 1)))
      } else {
        setTestOK(false)
        setTestMsg(String(res?.message || "Connection failed"))
      }
    } catch (e: any) {
      setTestOK(false)
      setTestMsg(String(e?.message ?? e))
    } finally {
      setTesting(false)
    }
  }

  const handlePickKey = async () => {
    const res = await PlumeHost.pickFiles({ title: props.copy().pickKey, multiple: false })
    if (res && res.status === "ok" && res.paths?.length) {
      setKeyPath(res.paths[0])
    }
  }

  const authChoices = [
    { id: "auto", label: () => props.copy().formAuthAuto },
    { id: "password", label: () => props.copy().formAuthPassword },
    { id: "key", label: () => props.copy().formAuthKey },
    { id: "agent", label: () => props.copy().formAuthAgent },
  ]

  return (
    <PlumeDialog
      key="ssh-host-form"
      open={() => props.open()}
      title={() => (isEdit ? props.copy().editHost : props.copy().newHost)}
      width={480}
      hideFooter
      cancelDisabled={() => saving() || testing()}
      onClose={props.onClose}
    >
      <Column style={{ width: "fill", gap: 8 }}>
        <PlumeTextField
          key="ssh-f-name"
          label={() => props.copy().formName}
          placeholder={() => props.copy().formName}
          value={() => name()}
          onChange={setName}
          onSubmit={() => {
            void handleSave()
          }}
        />

        <Row style={{ width: "fill", gap: 8 }}>
          <PlumeTextField
            key="ssh-f-addr"
            label={() => props.copy().formAddress}
            placeholder="10.0.0.10"
            value={() => address()}
            style={{ grow: 3, minWidth: 0 }}
            onChange={setAddress}
            onSubmit={() => {
              void handleSave()
            }}
          />
          <PlumeTextField
            key="ssh-f-port"
            label={() => props.copy().formPort}
            placeholder="22"
            value={() => port()}
            style={{ grow: 1, minWidth: 68 }}
            onChange={setPort}
            onSubmit={() => {
              void handleSave()
            }}
          />
        </Row>

        <PlumeTextField
          key="ssh-f-user"
          label={() => props.copy().formUser}
          placeholder="root"
          value={() => user()}
          onChange={setUser}
          onSubmit={() => {
            void handleSave()
          }}
        />

        {/* 4 钮认证方式切换行（1:1 对齐 host_form_auth.go） */}
        <Row style={{ width: "fill", gap: 6, align: "center" }}>
          {authChoices.map((opt) => (
            <PlumeButton
              key={`ssh-f-auth-${opt.id}`}
              text={() => opt.label()}
              tone={() => (authType() === opt.id ? "primary" : "outline")}
              size="xs"
              onClick={() => setAuthType(opt.id)}
            />
          ))}
        </Row>

        <Show when={() => authType() === "auto" || authType() === "password"}>
          <Row style={{ width: "fill", gap: 6, align: "center" }}>
            <Show when={() => !showPwd()}>
              <PlumeTextField
                key="ssh-f-pwd-masked"
                label={() => props.copy().formPassword}
                placeholder={() => (isEdit ? props.copy().formPasswordKeepHint : props.copy().formPassword)}
                value={() => password()}
                password
                style={{ grow: 1, minWidth: 0 }}
                onChange={setPassword}
                onSubmit={() => {
                  void handleSave()
                }}
              />
            </Show>
            <Show when={() => showPwd()}>
              <PlumeTextField
                key="ssh-f-pwd-plain"
                label={() => props.copy().formPassword}
                placeholder={() => (isEdit ? props.copy().formPasswordKeepHint : props.copy().formPassword)}
                value={() => password()}
                style={{ grow: 1, minWidth: 0 }}
                onChange={setPassword}
                onSubmit={() => {
                  void handleSave()
                }}
              />
            </Show>
            <PlumeIconButton
              icon={() => (showPwd() ? "eye-off" : "eye")}
              label={() => (showPwd() ? props.copy().formHidePassword : props.copy().formShowPassword)}
              tooltip={() => (showPwd() ? props.copy().formHidePassword : props.copy().formShowPassword)}
              size={28}
              iconSize={13.5}
              onClick={() => setShowPwd(!showPwd())}
            />
          </Row>
        </Show>

        <Show when={() => authType() === "auto" || authType() === "key"}>
          <Row style={{ width: "fill", gap: 6, align: "center" }}>
            <PlumeTextField
              key="ssh-f-keypath"
              label={() => props.copy().formKeyPath}
              placeholder={() => props.copy().formKeyPath}
              value={() => keyPath()}
              style={{ grow: 1, minWidth: 0 }}
              onChange={setKeyPath}
            />
            <PlumeButton
              text={() => props.copy().pickKey}
              tone="outline"
              size="sm"
              onClick={() => {
                void handlePickKey()
              }}
            />
          </Row>
          <Row style={{ width: "fill", gap: 6, align: "center" }}>
            <Show when={() => !showPass()}>
              <PlumeTextField
                key="ssh-f-pass-masked"
                label={() => props.copy().formPassphrase}
                placeholder={() => props.copy().formPassphrase}
                value={() => passphrase()}
                password
                style={{ grow: 1, minWidth: 0 }}
                onChange={setPassphrase}
              />
            </Show>
            <Show when={() => showPass()}>
              <PlumeTextField
                key="ssh-f-pass-plain"
                label={() => props.copy().formPassphrase}
                placeholder={() => props.copy().formPassphrase}
                value={() => passphrase()}
                style={{ grow: 1, minWidth: 0 }}
                onChange={setPassphrase}
              />
            </Show>
            <PlumeIconButton
              icon={() => (showPass() ? "eye-off" : "eye")}
              label={() => (showPass() ? props.copy().formHidePassword : props.copy().formShowPassword)}
              tooltip={() => (showPass() ? props.copy().formHidePassword : props.copy().formShowPassword)}
              size={28}
              iconSize={13.5}
              onClick={() => setShowPass(!showPass())}
            />
          </Row>
        </Show>

        <PlumeTextField
          key="ssh-f-proxyjump"
          label={() => props.copy().formProxyJump}
          placeholder={() => props.copy().formProxyJump}
          value={() => proxyJump()}
          onChange={setProxyJump}
        />

        <Row style={{ width: "fill", gap: 8 }}>
          <PlumeTextField
            key="ssh-f-group"
            label={() => props.copy().formGroup}
            placeholder={() => props.copy().formGroup}
            value={() => group()}
            style={{ grow: 1, minWidth: 0 }}
            onChange={setGroup}
          />
          <PlumeTextField
            key="ssh-f-tags"
            label={() => props.copy().formTags}
            placeholder="web, prod"
            value={() => tags()}
            style={{ grow: 1, minWidth: 0 }}
            onChange={setTags}
          />
        </Row>

        <PlumeTextField
          key="ssh-f-notes"
          label={() => props.copy().formNotes}
          placeholder={() => props.copy().formNotes}
          value={() => notes()}
          onChange={setNotes}
        />

        <Show when={() => testMsg() !== ""}>
          <Text
            style={{
              fontSize: 11.5,
              color: () => (testOK() ? th().ok : testing() ? th().inkMuted : th().danger),
            }}
          >
            {() => testMsg()}
          </Text>
        </Show>

        <Show when={() => errMsg() !== ""}>
          <Text style={{ fontSize: 11.5, color: () => th().danger }}>{() => errMsg()}</Text>
        </Show>

        {/* 底栏：左 删除（编辑态）+ 测试连接；右 取消 + 保存 */}
        <Row style={{ width: "fill", align: "center", gap: 6, padding: [6, 0, 0, 0] }}>
          <Show when={isEdit && Boolean(props.onRequestDelete)}>
            <PlumeButton
              key="ssh-host-del"
              text={() => props.copy().deleteHost}
              tone="danger-outline"
              size="md"
              disabled={() => saving() || testing()}
              onClick={() => {
                if (init && props.onRequestDelete) props.onRequestDelete(init)
              }}
            />
          </Show>
          <PlumeButton
            key="ssh-host-test"
            text={() => props.copy().testConn}
            icon="plug"
            tone="outline"
            size="md"
            disabled={() => saving() || testing()}
            onClick={() => {
              void handleTest()
            }}
          />
          <Spacer />
          <PlumeButton
            key="ssh-host-cancel"
            text={() => props.copy().cancel}
            tone="secondary"
            size="md"
            disabled={() => saving() || testing()}
            onClick={props.onClose}
          />
          <PlumeButton
            key="ssh-host-save"
            text={() => props.copy().save}
            tone="primary"
            size="md"
            disabled={() => saving()}
            onClick={() => {
              void handleSave()
            }}
          />
        </Row>
      </Column>
    </PlumeDialog>
  )
}

// TOFUDialog 1:1 对齐 approval_card.go:184-237：shield-check 图标 + 边框指纹卡 + 一键复制指纹。
export function TOFUDialog(props: {
  challenge: () => TOFUChallenge | null
  copy: () => SSHCopy
  onClose: () => void
  onTrust: (c: TOFUChallenge) => void
}) {
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const th = () => themeSig() || defaultTheme

  return (
    <PlumeDialog
      key="ssh-tofu-dialog"
      open={() => props.challenge() !== null}
      title={() => props.copy().tofuTitle}
      width={440}
      cancelLabel={() => props.copy().cancel}
      confirmLabel={() => props.copy().tofuTrust}
      confirmTone="primary"
      onClose={props.onClose}
      onConfirm={() => {
        const c = props.challenge()
        if (c) props.onTrust(c)
      }}
    >
      <Column style={{ width: "fill", gap: 10 }}>
        <Row style={{ width: "fill", gap: 8, align: "start" }}>
          <PlumeIcon name="shield-check" size={18} tone="accent" />
          <Text style={{ fontSize: 12.5, lineHeight: 1.5, color: () => th().inkMuted, grow: 1, minWidth: 0 }}>
            {() => props.copy().tofuDetail}
          </Text>
        </Row>
        <Column
          key="ssh-tofu-fp-box"
          style={{
            width: "fill",
            padding: 10,
            gap: 4,
            borderWidth: 1,
            radius: () => th().radiusBtn,
            background: () => th().card,
            borderColor: () => th().lineSoft,
          }}
        >
          <Row style={{ width: "fill", align: "center", gap: 6 }}>
            <Text
              style={{
                fontSize: 12,
                fontWeight: "medium",
                grow: 1,
                minWidth: 0,
                singleLine: true,
                ellipsis: true,
                color: () => th().ink,
              }}
            >
              {() => {
                const c = props.challenge()
                return c ? `${c.addr} (${c.keyType})` : ""
              }}
            </Text>
            <PlumeIconButton
              key="ssh-tofu-copy-fp"
              icon="copy"
              label={() => props.copy().copy}
              tooltip={() => props.copy().copy}
              size={20}
              iconSize={12}
              onClick={() => {
                const fp = props.challenge()?.fingerprint || ""
                if (fp) {
                  void PlumeHost.copyText(fp).then(() => PlumeHost.notify(props.copy().copied, "success"))
                }
              }}
            />
          </Row>
          <Text style={{ fontSize: 12, fontFamily: "monospace", color: () => th().accent }}>
            {() => props.challenge()?.fingerprint || ""}
          </Text>
        </Column>
      </Column>
    </PlumeDialog>
  )
}

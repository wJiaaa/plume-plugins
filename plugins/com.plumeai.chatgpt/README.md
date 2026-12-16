# ChatGPT 订阅（`com.plumeai.chatgpt`）

`com.plumeai.chatgpt` 是 Plume 官方**纯 Go 原生二进制（`runtime: "native-bin"`、`execution: "direct"`）**与**零 WebView 原生声明式 UI（`native_settings`）**模型供应商插件，零第三方 Go 依赖、零 cgo。

## 功能特性

- **OAuth 2.0 + DCR + PKCE S256 授权**：通过系统浏览器完成 ChatGPT 订阅登录，支持本机环境代理（`HTTP_PROXY`/`HTTPS_PROXY`）与 `127.0.0.1` 环回免代理回调。
- **单飞令牌刷新与防竞态保护**：多并发对话触发过期刷新时仅发送一次上游请求；遇到 429/5xx 瞬时故障保留凭据，遇到 `invalid_grant`/401 或套餐额度耗尽（`provider-usage-limit`）自动暂停供应商。
- **先落盘后吊销的换号与切换工作区**：切换账号或旋转 `agentHostId` 切换工作区时，先校验新账号 `id_token`（JWKS RS256/ES256 强制验签）并加密落盘成功，再尽力吊销旧刷新令牌；取消或失败绝不破坏当前已登录账号。
- **宿主 Vault 隔离加密**：访问令牌与刷新令牌全部经宿主 `secrets.seal` / `secrets.unseal` 加密后写入插件私有存储，绝不明文落盘或透传至设置页前端，运行时由宿主按需经 `provider.token` 拉取。

## 权限说明

- `secrets.seal` / `secrets.unseal`：通过宿主按插件 ID 隔离的密钥库加解密 OAuth 令牌。
- `store.read` / `store.write`：持久化密文凭据外壳、账号摘要与模型列表。
- `ui.publish` / `ui.host_action`：渲染「设置 › 基础设置 › ChatGPT 订阅」原生管理页，携带一次性用户手势打开系统浏览器授权与查看订阅用量。

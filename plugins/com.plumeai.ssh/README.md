# SSH 运维台（com.plumeai.ssh）

Plume 官方市场原生 SSH 运维插件，完全基于 Plume v2 公共契约构建，零宿主私有依赖。

## 功能概览

- **主机管理与安全凭据**：支持分组、搜索、置顶、折叠、连通性探活、ProxyJump 多跳跳板、本机 `~/.ssh/config`（含 `Include`）导入及 `.xlsx` 模板导出与安全导入（ZIP Bomb 限流与公式注入拦截）。密码与私钥口令全部经宿主 `secrets.seal` / `secrets.unseal` 加密持久化，落盘与脱敏快照零明文。
- **原生流式终端**：通过 `terminal.stream` 与 `<PlumeTerminal>` 承载多标签交互式 PTY 会话（8–16ms 输出合帧与 256 KiB 流控），支持严格 TOFU 指纹首次核验与变更阻断、keepalive 心跳与断连通知。
- **SFTP 文件传输**：支持远端目录浏览、软链识别、上传（禁目录/非常规文件与拖放区 `<PlumeFileDropZone>`）、原子序号防重名下载、新建目录、重命名、删除文件/空目录与后台传输进度取消。
- **资源监控**：活跃聚焦态每 5 秒采样 CPU / 内存 / 磁盘 / 网卡速率，切页或失焦时自动零发包暂停。
- **SSH 运维助手与强制审批**：内置专属隐藏会话 `<PlumeChatPane>`（`sessionScope: "plugin_owned"` 且禁用本地 `bash`/`powershell`），`ssh_run` 每次调用必须经 `human.request` 与精准 `request_card`（`com.plumeai.ssh/ssh_run`）人工审阅并支持执行前编辑命令；输出按主机密文库与通用规则双层脱敏，状态未知时严禁自动重试。
- **批量多机命令**：执行前冻结主机账号、地址与指纹快照，发前二次核验，任意变更立即中止，结果绝不写入 AI 对话历史。

## 权限说明

- `terminal.stream`：向宿主原生终端控件推送双向 PTY 字节流与窗口尺寸控制。
- `human.request`：在 `ssh_run` 执行前拉起可编辑命令的人工审批卡。
- `secrets.seal` / `secrets.unseal`：使用宿主按插件派生的子密钥加密与解密 SSH 主机密码和私钥口令。
- `store.read` / `store.write`：持久化插件偏好设置与侧栏置顶/折叠状态。
- `ui.publish` / `ui.host_action` / `ui.notifications`：同步界面事件、维护待审角标并发送待审批系统通知。
- `sessions.read`：核验 `model.context` 与运维工具仅在归属本插件的专属助手会话内生效。

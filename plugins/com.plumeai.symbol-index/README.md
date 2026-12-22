# Plume Symbol Index (`com.plumeai.symbol-index`)

`com.plumeai.symbol-index` 是 Plume 官方**纯 Go 原生二进制（`runtime: "native-bin"`）**与**原生 `mygo-tsx` 界面（`presentation: "tsx"`）**市场插件，提供基于纯正则的 20 语言工作区符号索引、只读 `symbol` Agent 工具及设置页实时试搜跳转能力（与内置语言服务 LSP 互补）。

## 核心能力

- **20 语言纯正则符号提取**：覆盖 Go、TypeScript、JavaScript、Python、Rust、Java、Kotlin、C、C++、C#、Swift、Ruby、PHP、Scala、Dart、Lua、Shell、SQL、Vue 与 Svelte，自动跳过注释、二进制文件、超过 800KB 的大文件及分层 `.gitignore` 规则匹配路径。
- **按需拉起 + 磁盘快照缓热**：采用 `onDemand` 生命周期，结合 10 分钟内存与私有磁盘原子快照缓存（`PLUME_PLUGIN_DATA_DIR/cache/`），空闲回收后再次打开设置页或调用工具仍可秒级命中有效缓存。
- **只读 `symbol` Agent 工具**：支持精确、前缀、驼峰/下划线首字母、子串与模糊子序列 6 档相关性排序，并提供零 IPC `tool_line` 紧凑渲染模板。
- **原生设置页试搜与行级跳转**：挂载于「设置 › 智能体与工具 › 符号索引」，支持多项目切换、一键重建、语言占比分布条、实时试搜，以及点击命中项经受控宿主动作 `file_preview` 直达源码对应行。

## 权限最小化

本插件仅申请两项受控能力：
- `sessions.read`：读取已登记项目工作区列表与当前活跃会话工作目录，供切换工作区和按需解析索引根目录。
- `ui.host_action`：响应用户点击搜索命中项，请求宿主在受控文件预览面板中打开目标文件并定位至符号定义行。

## 本地验证

```bash
cd plugins/com.plumeai.symbol-index
GOWORK=off go test -race ./...
GOWORK=off go vet ./...
```

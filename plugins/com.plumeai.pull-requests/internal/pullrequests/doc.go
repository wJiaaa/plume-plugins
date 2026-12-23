// Package pullrequests 实现 com.plumeai.pull-requests 多平台拉取请求纯契约市场插件。
// 本包零 plume/internal/ 依赖，仅使用 Go 1.22 标准库与 pkg/{pluginapi,pluginsdk,uischema}，
// 涵盖 GitHub/GitLab/Gitea/Gitee 四平台客户端、KV/Secrets 加密凭据管理、已读状态、
// read_pull_request 只读工具、私有 pr.* TSX ui.rpc 以及环境与开始页声明式轻槽位。
package pullrequests

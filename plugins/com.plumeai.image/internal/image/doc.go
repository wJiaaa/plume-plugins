// Package image 提供 com.plumeai.image 外置 AI 生图纯契约插件实现：
// 仅依赖 Go 1.22 标准库与 pkg/{pluginapi,pluginsdk,uischema}，零内部依赖与第三方库；
// 包含纯标准库图片魔数与尺寸解析（含 WebP VP8/VP8L/VP8X）、会话历史与工作区参考图解析及越界审批护栏、
// image_generate 工具、media.rw/upsert_asset 通用媒体资产元数据落库及生图卡片受控交互 RPC（NewServer / ContractSpec）。
package image

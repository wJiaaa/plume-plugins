# 画廊 / Gallery（`com.plumeai.gallery`）

Plume v2.13 官方市场通用媒体画廊插件，基于宿主中立媒体资产与血缘底座（`media.rw`），汇集全站生成的图片、批注图与截屏，提供原生 GPU 渲染的按日等高相册、衍生谱系树、全屏缩放灯箱与原地批注改图工作台。

A universal media gallery plugin for Plume v2.13 built on the host's neutral `media.rw` asset and lineage foundation. It brings together generated images, annotated pictures, and screenshots in a native GPU-rendered gallery with justified day-grouped rows, derivative lineage trees, a full-screen zoom/pan lightbox, and in-place annotation and iterative editing.

## 核心特性 / Features

- **按日等高相册与多维筛选**：按本地日历日分组并采用自适应等高行排版（`justifyRows`），支持「全部 / 生图 / 批注 / 截屏」分类筛选、来源对话筛选与多词检索，不向主相册混入未请求的纯参考原图。
- **衍生谱系拓扑树**：单列深度优先拓扑排布（多父合流连线全部向下），原生 `<Canvas>` 绘制矢量圆角折线槽道并高亮当前作品祖先链路，一键切换任意历史或衍生节点。
- **全屏缩放灯箱与共享元素飞图**：支持 `25%–500%` 滚轮缩放与拖拽平移、原图渐进加载、共享元素飞入/回飞过渡、复制图片、手势另存为、访达定位与灯箱内直达原生批注编辑器。
- **原地批注与继续修改**：在详情页底部直接拉起宿主批注编辑器生成标绘芯片，支持附带文字或仅凭标绘图一键投递至来源对话（会话空闲时直发、忙碌或有草稿时自动安全写入草稿框）。
- **扩展参数前瞻兼容与按需激活**：自动透传并展示任意第三方生图插件写入的 `extra` 参数（如 `seed`、`steps`、`workflow`）；采用 `onDemand` 懒启动，未打开画廊零常驻开销。
- **安全删除语义**：在画廊内确认移除时，仅摘除共享作用域索引与元数据，保留仍在对话消息中的图片附件。

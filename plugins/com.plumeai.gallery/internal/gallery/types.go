// types.go 定义 com.plumeai.gallery 私有 ui.rpc 方法名、动作常量与前后端交互 DTO 结构。
package gallery

import (
	"encoding/json"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

// RPC 方法名、事件名与动作常量。
const (
	RPCMethodList       = "gallery.list"
	RPCMethodDetail     = "gallery.detail"
	RPCMethodAction     = "gallery.action"
	RPCMethodPanelWidth = "gallery.panel_width"

	EventGalleryUpdated = "gallery.updated"

	ActionCopy        = "copy"
	ActionSaveAs      = "save_as"
	ActionReveal      = "reveal"
	ActionAttach      = "attach"
	ActionOpenSession = "open_session"
	ActionEditSend    = "edit_send"
	ActionDelete      = "delete"

	KindAll        = "all"
	KindGenerated  = "generated"
	KindAnnotated  = "annotated"
	KindScreenshot = "screenshot"
	KindReference  = "reference"
)

// GalleryItem 表示下发给画廊前端的单条脱敏媒体资产（含扩展参数透传与常用详情字段提取）。
type GalleryItem struct {
	ID            string          `json:"id"`
	ObjectID      string          `json:"objectId"`
	MediaRef      string          `json:"mediaRef"`
	ThumbRef      string          `json:"thumbRef,omitempty"`
	Scope         string          `json:"scope,omitempty"`
	Kind          string          `json:"kind"`
	Source        string          `json:"source,omitempty"`
	MIME          string          `json:"mime,omitempty"`
	Title         string          `json:"title,omitempty"`
	Prompt        string          `json:"prompt,omitempty"`
	Model         string          `json:"model,omitempty"`
	ModelName     string          `json:"modelName,omitempty"`
	AspectRatio   string          `json:"aspectRatio,omitempty"`
	SessionID     string          `json:"sessionId,omitempty"`
	SessionTitle  string          `json:"sessionTitle,omitempty"`
	ProjectName   string          `json:"projectName,omitempty"`
	CallID        string          `json:"callId,omitempty"`
	Width         int             `json:"width,omitempty"`
	Height        int             `json:"height,omitempty"`
	Size          int64           `json:"size,omitempty"`
	BatchIndex    int             `json:"batchIndex,omitempty"`
	BatchCount    int             `json:"batchCount,omitempty"`
	RevisedPrompt string          `json:"revisedPrompt,omitempty"`
	Quality       string          `json:"quality,omitempty"`
	DurationMs    int64           `json:"durationMs,omitempty"`
	FamilySize    int             `json:"familySize"`
	CreatedAtUnix int64           `json:"createdAtUnix,omitempty"`
	UpdatedAtUnix int64           `json:"updatedAtUnix,omitempty"`
	ParentIDs     []string        `json:"parentIds,omitempty"`
	ChildIDs      []string        `json:"childIds,omitempty"`
	Extra         json.RawMessage `json:"extra,omitempty"`
}

// SessionOption 描述画廊来源会话筛选下拉选项及其包含的图片数量。
type SessionOption struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	ProjectName string `json:"projectName,omitempty"`
	Count       int    `json:"count"`
}

// ListRequest 描述 gallery.list 的分类、来源会话、多词检索与分页请求载荷。
type ListRequest struct {
	Kind      string `json:"kind,omitempty"`
	Source    string `json:"source,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	Query     string `json:"query,omitempty"`
	Offset    int    `json:"offset,omitempty"`
	Limit     int    `json:"limit,omitempty"`
}

// ListResponse 描述 gallery.list 返回的资产列表、分类计数、来源会话列表与空库区分标记。
type ListResponse struct {
	Items        []GalleryItem   `json:"items"`
	Total        int             `json:"total"`
	LibraryTotal int             `json:"libraryTotal"`
	EmptyLibrary bool            `json:"emptyLibrary"`
	Offset       int             `json:"offset"`
	Limit        int             `json:"limit"`
	HasMore      bool            `json:"hasMore"`
	Counts       map[string]int  `json:"counts,omitempty"`
	Sessions     []SessionOption `json:"sessions,omitempty"`
}

// DetailRequest 描述 gallery.detail 的目标媒体资产查询载荷。
type DetailRequest struct {
	ItemID   string `json:"itemId,omitempty"`
	MediaRef string `json:"mediaRef,omitempty"`
}

// LineageNodeLayout 描述衍生谱系单列拓扑树中的单行节点布局属性。
type LineageNodeLayout struct {
	ID           string   `json:"id"`
	Row          int      `json:"row"`
	Parents      []string `json:"parents,omitempty"`
	IsAnnotation bool     `json:"isAnnotation,omitempty"`
	IsReference  bool     `json:"isReference,omitempty"`
}

// LineageLinkLayout 描述衍生谱系图中单条向下父子连线的行跨度、槽道编号与祖先高亮标记。
type LineageLinkLayout struct {
	From   int  `json:"from"`
	To     int  `json:"to"`
	Lane   int  `json:"lane"`
	OnPath bool `json:"onPath"`
}

// DetailResponse 描述 gallery.detail 返回的当前作品、拓扑排序家族成员、连线槽道与会话跳转信息。
type DetailResponse struct {
	Item          GalleryItem                  `json:"item"`
	Family        []GalleryItem                `json:"family"`
	Nodes         []LineageNodeLayout          `json:"nodes"`
	Links         []LineageLinkLayout          `json:"links"`
	Lanes         int                          `json:"lanes"`
	Edges         []pluginapi.MediaLineageEdge `json:"edges"`
	HasSession    bool                         `json:"hasSession"`
	OpenSessionID string                       `json:"openSessionId,omitempty"`
}

// ActionRequest 描述 gallery.action 的通用交互动作请求载荷（由前端经 rpc 或 rpcWithGesture 提交）。
type ActionRequest struct {
	Action        string `json:"action"`
	ItemID        string `json:"itemId,omitempty"`
	MediaRef      string `json:"mediaRef,omitempty"`
	ExtraMediaRef string `json:"extraMediaRef,omitempty"`
	SessionID     string `json:"sessionId,omitempty"`
	Text          string `json:"text,omitempty"`
	Filename      string `json:"filename,omitempty"`
	Append        *bool  `json:"append,omitempty"`
	OpenSession   *bool  `json:"openSession,omitempty"`
	GestureToken  string `json:"gestureToken,omitempty"`
	SurfaceID     string `json:"surfaceId,omitempty"`
}

// ActionResponse 描述 gallery.action 的执行结果与用户反馈状态。
type ActionResponse struct {
	OK        bool   `json:"ok"`
	Action    string `json:"action"`
	Status    string `json:"status"`
	Message   string `json:"message,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	Path      string `json:"path,omitempty"`
	Refresh   bool   `json:"refresh,omitempty"`
}

// PanelWidthRequest 描述 gallery.panel_width 读写右侧信息栏宽度的请求载荷。
type PanelWidthRequest struct {
	Op    string  `json:"op,omitempty"`
	Width float64 `json:"width,omitempty"`
}

// PanelWidthResponse 描述 gallery.panel_width 返回的归一化宽度值。
type PanelWidthResponse struct {
	Width float64 `json:"width"`
}

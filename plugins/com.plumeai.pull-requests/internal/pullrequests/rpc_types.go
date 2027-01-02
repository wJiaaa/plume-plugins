// rpc_types.go 定义 com.plumeai.pull-requests 私有 ui.rpc 请求/响应模型与载荷预算上限，完全解耦公共 pluginapi。
package pullrequests

const (
	rpcPRList            = "pr.list"
	rpcPRDetail          = "pr.detail"
	rpcPRPatch           = "pr.patch"
	rpcPRAction          = "pr.action"
	rpcPRSelect          = "pr.select"
	rpcPRAssistantEnsure = "pr.assistant.ensure"

	eventPRUpdated  = "pr.updated"
	eventPRSelected = "pr.selected"

	defaultPRListLimit  = 50
	maxPRListLimit      = 200
	maxPRFiles          = 300
	maxPRTextBytes      = 32 * 1024
	maxPRTitleRunes     = 200
	maxPRShortTextRunes = 512
	maxPRPatchBytes     = 192 * 1024
)

// PRBadge 描述列表条目的语义徽章。
type PRBadge struct {
	Text string `json:"text"`
	Tone string `json:"tone,omitempty"`
	Icon string `json:"icon,omitempty"`
}

// PRActionSpec 描述详情页可执行动作元数据。
type PRActionSpec struct {
	ID           string `json:"id"`
	Label        string `json:"label"`
	Icon         string `json:"icon,omitempty"`
	Tone         string `json:"tone,omitempty"`
	Style        string `json:"style,omitempty"`
	RequiresBody bool   `json:"requiresBody,omitempty"`
	Disabled     bool   `json:"disabled,omitempty"`
}

// PRItem 描述 PR 列表与详情共用的单条拉取请求摘要。
type PRItem struct {
	ID            string            `json:"id"`
	Title         string            `json:"title"`
	Subtitle      string            `json:"subtitle,omitempty"`
	Repo          string            `json:"repo,omitempty"`
	Number        int               `json:"number,omitempty"`
	State         string            `json:"state,omitempty"`
	Author        string            `json:"author,omitempty"`
	AvatarURL     string            `json:"avatarUrl,omitempty"`
	BranchHead    string            `json:"branchHead,omitempty"`
	BranchBase    string            `json:"branchBase,omitempty"`
	Draft         bool              `json:"draft,omitempty"`
	Unread        bool              `json:"unread,omitempty"`
	UpdatedAtUnix int64             `json:"updatedAtUnix,omitempty"`
	Added         int               `json:"added,omitempty"`
	Removed       int               `json:"removed,omitempty"`
	ChangedFiles  int               `json:"changedFiles,omitempty"`
	Badges        []PRBadge         `json:"badges,omitempty"`
	URL           string            `json:"url,omitempty"`
	Untrusted     bool              `json:"untrusted"`
	Meta          map[string]string `json:"meta,omitempty"`
}

// PRListRequest 描述 pr.list 检索请求参数。
type PRListRequest struct {
	Filter  string `json:"filter,omitempty"`
	State   string `json:"state,omitempty"`
	Repo    string `json:"repo,omitempty"`
	Query   string `json:"query,omitempty"`
	Cursor  string `json:"cursor,omitempty"`
	Offset  int    `json:"offset,omitempty"`
	Limit   int    `json:"limit,omitempty"`
	Refresh bool   `json:"refresh,omitempty"`
}

// PRListResponse 描述 pr.list 分页检索响应。
type PRListResponse struct {
	Items              []PRItem          `json:"items"`
	Total              int               `json:"total"`
	Offset             int               `json:"offset"`
	Limit              int               `json:"limit"`
	HasMore            bool              `json:"hasMore"`
	NextCursor         string            `json:"nextCursor,omitempty"`
	Unread             int               `json:"unread"`
	Filters            []string          `json:"filters,omitempty"`
	EmptyHint          string            `json:"emptyHint,omitempty"`
	SelectedItemID     string            `json:"selectedItemId,omitempty"`
	AssistantSessionID string            `json:"assistantSessionId,omitempty"`
	AccountErrors      map[string]string `json:"accountErrors,omitempty"`
	FetchedAtUnix      int64             `json:"fetchedAtUnix,omitempty"`
}

// PRFile 描述详情中单个变更文件的元数据与可选内联补丁。
type PRFile struct {
	Path        string `json:"path"`
	OldPath     string `json:"oldPath,omitempty"`
	Status      string `json:"status,omitempty"`
	Added       int    `json:"added,omitempty"`
	Removed     int    `json:"removed,omitempty"`
	Binary      bool   `json:"binary,omitempty"`
	TooLarge    bool   `json:"tooLarge,omitempty"`
	PatchRef    string `json:"patchRef,omitempty"`
	Version     string `json:"version,omitempty"`
	InlinePatch string `json:"inlinePatch,omitempty"`
}

// PRCommentItem 描述详情中的评论与审查意见记录。
type PRCommentItem struct {
	ID            string `json:"id"`
	Author        string `json:"author,omitempty"`
	AvatarURL     string `json:"avatarUrl,omitempty"`
	Body          string `json:"body"`
	Path          string `json:"path,omitempty"`
	Line          int    `json:"line,omitempty"`
	CreatedAtUnix int64  `json:"createdAtUnix,omitempty"`
	Untrusted     bool   `json:"untrusted"`
}

// PRCheckItem 描述详情中单条流水线或状态检查。
type PRCheckItem struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion,omitempty"`
	URL        string `json:"url,omitempty"`
}

// PRDetailRequest 描述 pr.detail 详情查询请求。
type PRDetailRequest struct {
	ItemID  string `json:"itemId"`
	Refresh bool   `json:"refresh,omitempty"`
}

// PRDetailResponse 描述 pr.detail 详情响应。
type PRDetailResponse struct {
	Item           PRItem          `json:"item"`
	Body           string          `json:"body,omitempty"`
	Untrusted      bool            `json:"untrusted"`
	Files          []PRFile        `json:"files"`
	TotalFiles     int             `json:"totalFiles"`
	TruncatedFiles bool            `json:"truncatedFiles,omitempty"`
	Comments       []PRCommentItem `json:"comments,omitempty"`
	Checks         []PRCheckItem   `json:"checks,omitempty"`
	Actions        []PRActionSpec  `json:"actions,omitempty"`
}

// PRPatchRequest 描述 pr.patch 单文件按需补丁请求。
type PRPatchRequest struct {
	ItemID   string `json:"itemId"`
	FilePath string `json:"filePath"`
	PatchRef string `json:"patchRef,omitempty"`
	Version  string `json:"version,omitempty"`
}

// PRPatchResponse 描述 pr.patch 单文件补丁响应。
type PRPatchResponse struct {
	ItemID    string `json:"itemId"`
	FilePath  string `json:"filePath"`
	PatchRef  string `json:"patchRef,omitempty"`
	Version   string `json:"version,omitempty"`
	Patch     string `json:"patch,omitempty"`
	OldText   string `json:"oldText,omitempty"`
	NewText   string `json:"newText,omitempty"`
	Binary    bool   `json:"binary,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	ByteSize  int    `json:"byteSize,omitempty"`
}

// PRActionRequest 描述 pr.action 动作执行请求。
type PRActionRequest struct {
	ItemID       string            `json:"itemId"`
	ActionID     string            `json:"actionId"`
	Body         string            `json:"body,omitempty"`
	FilePath     string            `json:"filePath,omitempty"`
	Line         int               `json:"line,omitempty"`
	Params       map[string]string `json:"params,omitempty"`
	GestureToken string            `json:"gestureToken,omitempty"`
}

// PRActionResponse 描述 pr.action 动作执行响应。
type PRActionResponse struct {
	OK                 bool   `json:"ok"`
	Message            string `json:"message,omitempty"`
	RefreshList        bool   `json:"refreshList,omitempty"`
	RefreshDetail      bool   `json:"refreshDetail,omitempty"`
	Unread             *bool  `json:"unread,omitempty"`
	PromptText         string `json:"promptText,omitempty"`
	OpenURL            string `json:"openUrl,omitempty"`
	DraftText          string `json:"draftText,omitempty"`
	AssistantSessionID string `json:"assistantSessionId,omitempty"`
}

// PRSelectRequest 描述 pr.select 跨表面（侧栏 -> 主页）选中同步请求。
type PRSelectRequest struct {
	ItemID string `json:"itemId"`
}

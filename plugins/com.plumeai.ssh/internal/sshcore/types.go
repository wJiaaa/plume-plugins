// types.go 定义独立 SSH 插件内核的数据模型、脱敏快照、传输状态、哨兵错误与端点规范化函数。
package sshcore

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

const (
	// PluginID 为官方市场 SSH 插件标识。
	PluginID = "com.plumeai.ssh"
	// DefaultSSHPort 为默认 SSH 端口。
	DefaultSSHPort = 22
	// DefaultExecOutputLimit 为单次远端命令输出截断上限（64 KiB）。
	DefaultExecOutputLimit = 64 * 1024
	// DefaultExecTimeout 为单次远端命令默认超时时间。
	DefaultExecTimeout = 60 * time.Second
	// DefaultDialTimeout 为 SSH TCP 建连默认超时时间。
	DefaultDialTimeout = 15 * time.Second
	// DefaultTransferProgressInterval 为 SFTP 后台传输进度回调默认节流间隔。
	DefaultTransferProgressInterval = 50 * time.Millisecond
)

var (
	// ErrHostNotFound 表示目标主机 ID 不存在。
	ErrHostNotFound = errors.New("ssh: host not found")
	// ErrSessionNotFound 表示目标活跃 SSH 会话不存在或已断开。
	ErrSessionNotFound = errors.New("ssh: session not found")
	// ErrPTYUnavailable 表示会话未开启交互式 PTY 通道。
	ErrPTYUnavailable = errors.New("ssh: pty unavailable on session")
	// ErrInvalidHost 表示主机必填字段或端口非法。
	ErrInvalidHost = errors.New("ssh: invalid host config")
	// ErrInvalidArgument 表示请求参数为空或格式非法。
	ErrInvalidArgument = errors.New("ssh: invalid argument")
	// ErrHostKeyUnknown 表示首次连接尚未在 KnownHosts 中登记指纹。
	ErrHostKeyUnknown = errors.New("ssh: unknown host key fingerprint")
	// ErrHostKeyMismatch 表示远端主机密钥指纹与 KnownHosts 既有记录不符。
	ErrHostKeyMismatch = errors.New("ssh: host key fingerprint mismatch")
	// ErrIdentityChanged 表示确认后目标主机账号、地址或指纹已变更。
	ErrIdentityChanged = errors.New("ssh: target identity changed after confirmation")
	// ErrFolderUploadBlocked 表示 SFTP 上传拒绝目录。
	ErrFolderUploadBlocked = errors.New("ssh: uploading directories is not allowed")
	// ErrNonRegularUploadBlocked 表示 SFTP 上传拒绝非常规文件。
	ErrNonRegularUploadBlocked = errors.New("ssh: uploading non-regular files is not allowed")
	// ErrUnsafePath 表示路径或文件名包含非法穿越段、分隔符或控制字符。
	ErrUnsafePath = errors.New("ssh: unsafe path or filename")
	// ErrSFTPReqIDMismatch 表示 SFTP 响应 reqID 不匹配。
	ErrSFTPReqIDMismatch = errors.New("ssh: sftp response request id mismatch")
	// ErrNotEmptyDir 表示 SFTP 仅允许删除文件或空目录。
	ErrNotEmptyDir = errors.New("ssh: directory is not empty")
	// ErrTransferNotFound 表示传输任务不存在。
	ErrTransferNotFound = errors.New("ssh: transfer not found")
	// ErrSealerUnavailable 表示宿主 secrets 加解密能力未就绪，拒绝以明文落盘凭据。
	ErrSealerUnavailable = errors.New("ssh: host secrets sealer unavailable")
)

// Sealer 抽象宿主 secrets.seal / secrets.unseal 能力，确保磁盘零明文凭据。
type Sealer interface {
	Seal(ctx context.Context, plaintext string) (string, error)
	Unseal(ctx context.Context, sealed string) (string, error)
}

// HostKeyUnknownError 携带首次连接时的目标地址、密钥算法与 SHA256 指纹。
type HostKeyUnknownError struct {
	Addr        string
	KeyType     string
	Fingerprint string
}

func (e *HostKeyUnknownError) Error() string {
	return fmt.Sprintf("unknown host key for %s (%s): %s", e.Addr, e.KeyType, e.Fingerprint)
}

func (e *HostKeyUnknownError) Unwrap() error { return ErrHostKeyUnknown }

// HostKeyMismatchError 携带期望与实际指纹，严格阻断中间人风险。
type HostKeyMismatchError struct {
	Addr       string
	KeyType    string
	ExpectedFP string
	ActualFP   string
}

func (e *HostKeyMismatchError) Error() string {
	return fmt.Sprintf("host key mismatch for %s: expected %s, got %s", e.Addr, e.ExpectedFP, e.ActualFP)
}

func (e *HostKeyMismatchError) Unwrap() error { return ErrHostKeyMismatch }

// Host 保存内存中解密后的主机记录（仅在包内建连与脱敏替换时读取，绝不直接序列化输出）。
type Host struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Group           string   `json:"group,omitempty"`
	Address         string   `json:"address"`
	Port            int      `json:"port"`
	User            string   `json:"user"`
	AuthType        string   `json:"authType,omitempty"`
	Password        string   `json:"-"`
	KeyPath         string   `json:"keyPath,omitempty"`
	Passphrase      string   `json:"-"`
	ProxyJump       string   `json:"proxyJump,omitempty"`
	Tags            []string `json:"tags,omitempty"`
	Notes           string   `json:"notes,omitempty"`
	LastConnectedAt int64    `json:"lastConnectedAt,omitempty"`
	CreatedAt       int64    `json:"createdAt"`
	UpdatedAt       int64    `json:"updatedAt"`
}

// JoinEndpoint 规范化拼装 host:port（域名小写归一，兼容 IPv6）。
func JoinEndpoint(address string, port int) string {
	if port <= 0 {
		port = DefaultSSHPort
	}
	addr := strings.TrimSpace(address)
	if strings.HasPrefix(addr, "[") && strings.HasSuffix(addr, "]") {
		addr = addr[1 : len(addr)-1]
	}
	addr = strings.ToLower(addr)
	return net.JoinHostPort(addr, strconv.Itoa(port))
}

// Endpoint 返回主机规范化 host:port 地址。
func (h Host) Endpoint() string { return JoinEndpoint(h.Address, h.Port) }

// PublicHost 是面向界面与 AI 工具的脱敏主机视图，结构上彻底不含任何密码或口令。
type PublicHost struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Group           string   `json:"group,omitempty"`
	Address         string   `json:"address"`
	Port            int      `json:"port"`
	User            string   `json:"user"`
	AuthType        string   `json:"authType,omitempty"`
	KeyPath         string   `json:"keyPath,omitempty"`
	HasPassphrase   bool     `json:"hasPassphrase,omitempty"`
	ProxyJump       string   `json:"proxyJump,omitempty"`
	HasPassword     bool     `json:"hasPassword"`
	Tags            []string `json:"tags,omitempty"`
	Notes           string   `json:"notes,omitempty"`
	LastConnectedAt int64    `json:"lastConnectedAt,omitempty"`
	Fingerprint     string   `json:"fingerprint,omitempty"`
}

// Endpoint 返回脱敏主机的规范化 host:port 地址。
func (h PublicHost) Endpoint() string { return JoinEndpoint(h.Address, h.Port) }

// KnownHost 记录经 TOFU 核验信任的远端主机公钥指纹。
type KnownHost struct {
	Addr        string `json:"addr"`
	KeyType     string `json:"keyType"`
	Fingerprint string `json:"fingerprint"`
	AddedAt     int64  `json:"addedAt"`
}

// HostInput 描述新建或编辑主机的表单（编辑时 Password/Passphrase 为空表示保留原密文）。
type HostInput struct {
	ID         string   `json:"id,omitempty"`
	Name       string   `json:"name"`
	Group      string   `json:"group,omitempty"`
	Address    string   `json:"address"`
	Port       int      `json:"port"`
	User       string   `json:"user"`
	AuthType   string   `json:"authType,omitempty"`
	Password   string   `json:"password,omitempty"`
	KeyPath    string   `json:"keyPath,omitempty"`
	Passphrase string   `json:"passphrase,omitempty"`
	ProxyJump  string   `json:"proxyJump,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	Notes      string   `json:"notes,omitempty"`
}

// MetricsSnapshot 保存单台远端主机最近一次监控快照。
type MetricsSnapshot struct {
	CPUPercent     float64 `json:"cpuPercent"`
	MemUsedBytes   uint64  `json:"memUsedBytes"`
	MemTotalBytes  uint64  `json:"memTotalBytes"`
	DiskUsedBytes  uint64  `json:"diskUsedBytes"`
	DiskTotalBytes uint64  `json:"diskTotalBytes"`
	NetRxBps       float64 `json:"netRxBps"`
	NetTxBps       float64 `json:"netTxBps"`
	UpdatedAt      int64   `json:"updatedAt"`
	Err            string  `json:"err,omitempty"`
}

// SFTPEntry 描述 SFTP 目录列表中的单个文件或目录条目。
type SFTPEntry struct {
	Name    string    `json:"name"`
	Path    string    `json:"path"`
	Size    uint64    `json:"size"`
	IsDir   bool      `json:"isDir"`
	Mode    uint32    `json:"mode"`
	ModTime time.Time `json:"modTime"`
}

// ImportRow 描述 Excel 批量导入预览中的内部行（含仅在写入前消费的密码）。
type ImportRow struct {
	RowNum     int
	Name       string
	Address    string
	Port       int
	User       string
	Password   string
	Group      string
	Tags       []string
	Notes      string
	HasFormula bool
	Duplicate  bool
	Selectable bool
	Selected   bool
	Reason     string
}

// PublicImportRow 描述对外返回的脱敏导入预览行（零密码字段）。
type PublicImportRow struct {
	RowNum      int      `json:"rowNum"`
	Name        string   `json:"name"`
	Address     string   `json:"address"`
	Port        int      `json:"port"`
	User        string   `json:"user"`
	HasPassword bool     `json:"hasPassword"`
	Group       string   `json:"group,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Notes       string   `json:"notes,omitempty"`
	HasFormula  bool     `json:"hasFormula,omitempty"`
	Duplicate   bool     `json:"duplicate,omitempty"`
	Selectable  bool     `json:"selectable"`
	Selected    bool     `json:"selected"`
	Reason      string   `json:"reason,omitempty"`
}

// ImportPreview 汇总一次内部 .xlsx 解析预览。
type ImportPreview struct {
	Path         string
	Rows         []ImportRow
	ValidCount   int
	FormulaCount int
	ErrorCount   int
	DuplicateCnt int
}

// PublicImportPreview 汇总一次对外可见的脱敏预览（零密码字段）。
type PublicImportPreview struct {
	Path         string            `json:"path"`
	Rows         []PublicImportRow `json:"rows"`
	ValidCount   int               `json:"validCount"`
	FormulaCount int               `json:"formulaCount"`
	ErrorCount   int               `json:"errorCount"`
	DuplicateCnt int               `json:"duplicateCount"`
}

// ImportCommitResult 汇总主机批量导入结果（零密码字段）。
type ImportCommitResult struct {
	Imported int          `json:"imported"`
	Skipped  int          `json:"skipped"`
	Hosts    []PublicHost `json:"hosts,omitempty"`
}

// SessionSnapshot 描述活跃 SSH 会话的只读脱敏快照。
type SessionSnapshot struct {
	ConnectionID string          `json:"connectionId"`
	HostID       string          `json:"hostId"`
	HostName     string          `json:"hostName"`
	Group        string          `json:"group,omitempty"`
	User         string          `json:"user"`
	Addr         string          `json:"addr"`
	Fingerprint  string          `json:"fingerprint"`
	Connected    bool            `json:"connected"`
	ConnectedAt  int64           `json:"connectedAt"`
	Metrics      MetricsSnapshot `json:"metrics,omitempty"`
}

// ExecOutcome 描述单次远端命令执行结果，精确区分明确完成与 unknown 状态。
type ExecOutcome struct {
	Output     string
	ExitCode   int
	Unknown    bool
	UnknownWhy string
	Truncated  bool
	DurationMS int64
	Err        error
}

// TransferDirection 标识 SFTP 传输方向。
type TransferDirection string

const (
	TransferUpload   TransferDirection = "upload"
	TransferDownload TransferDirection = "download"
)

// TransferState 标识 SFTP 传输任务状态。
type TransferState string

const (
	TransferPending   TransferState = "pending"
	TransferRunning   TransferState = "running"
	TransferCompleted TransferState = "completed"
	TransferFailed    TransferState = "failed"
	TransferCanceled  TransferState = "cancelled"
)

// IsTerminal 报告该状态是否为终态。
func (s TransferState) IsTerminal() bool {
	return s == TransferCompleted || s == TransferFailed || s == TransferCanceled
}

// TransferSnapshot 描述后台 SFTP 传输任务的只读快照。
type TransferSnapshot struct {
	TransferID    string            `json:"transferId"`
	ConnectionID  string            `json:"connectionId"`
	Direction     TransferDirection `json:"direction"`
	RemotePath    string            `json:"remotePath"`
	LocalPath     string            `json:"localPath"`
	BytesDone     int64             `json:"bytesDone"`
	TotalBytes    int64             `json:"totalBytes"`
	State         TransferState     `json:"state"`
	Error         string            `json:"error,omitempty"`
	UpdatedAtUnix int64             `json:"updatedAtUnix"`
}

// TransferProgressCallback 在传输状态变化或达到节流间隔时回调。
type TransferProgressCallback func(TransferSnapshot)

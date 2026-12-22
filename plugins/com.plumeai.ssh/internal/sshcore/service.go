// service.go 聚合加密主机库、TOFU 连接池、SFTP 共享通道/后台传输与失焦暂停资源监控。
package sshcore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ServiceOptions 配置 SSH 核心服务的数据目录、轮询/节流间隔与宿主事件回调。
type ServiceOptions struct {
	DataDir                  string
	Sealer                   Sealer
	MetricsInterval          time.Duration
	TransferProgressInterval time.Duration
	DialTimeout              time.Duration
	OnMetricsUpdate          func(connectionID string, snap MetricsSnapshot)
	OnTransferUpdate         TransferProgressCallback
	OnSessionDisconnect      func(connectionID string, exitCode int)
	Clock                    func() time.Time
}

// Service 管理主机库、活跃 SSH 连接池、SFTP 文件传输与资源监控。
type Service struct {
	store *Store
	pool  *Pool

	metrics *MetricsPoller

	transferMu          sync.RWMutex
	transfers           map[string]*transferTask
	transferOrder       []string
	progressInterval    time.Duration
	onTransferUpdate    TransferProgressCallback
	onSessionDisconnect func(connectionID string, exitCode int)
	clock               func() time.Time
}

// NewService 创建并初始化 SSH 核心服务。
func NewService(opts ServiceOptions) (*Service, error) {
	st, err := openStoreWithClock(opts.DataDir, opts.Sealer, opts.Clock)
	if err != nil {
		return nil, err
	}
	pool := NewPool(st)
	if opts.DialTimeout > 0 {
		pool.SetDialTimeout(opts.DialTimeout)
	}
	progressInterval := opts.TransferProgressInterval
	if progressInterval <= 0 {
		progressInterval = DefaultTransferProgressInterval
	}
	clock := opts.Clock
	if clock == nil {
		clock = time.Now
	}

	svc := &Service{
		store:               st,
		pool:                pool,
		transfers:           map[string]*transferTask{},
		progressInterval:    progressInterval,
		onTransferUpdate:    opts.OnTransferUpdate,
		onSessionDisconnect: opts.OnSessionDisconnect,
		clock:               clock,
	}
	svc.metrics = NewMetricsPoller(opts.MetricsInterval, func(connID string, snap MetricsSnapshot) {
		if ls, ok := svc.pool.Get(connID); ok {
			ls.SetMetrics(snap)
		}
		if opts.OnMetricsUpdate != nil {
			opts.OnMetricsUpdate(connID, snap)
		}
	})
	return svc, nil
}

// Store 返回主机库实例。
func (s *Service) Store() *Store { return s.store }

// Pool 返回连接池实例。
func (s *Service) Pool() *Pool { return s.pool }

func (s *Service) now() time.Time {
	if s.clock != nil {
		return s.clock()
	}
	return time.Now()
}

func (s *Service) redactText(text string) string {
	if s.store != nil {
		text = s.store.RedactHostSecrets(text)
	}
	return RedactText(text)
}

// Connect 建立严格 TOFU 校验的 SSH 连接与交互 PTY 通道。
func (s *Service) Connect(ctx context.Context, hostID string, opts ConnectOptions) (*LiveSession, error) {
	ls, err := s.pool.Connect(ctx, hostID, opts)
	if err != nil {
		return nil, err
	}
	ls.SetOnRemoteExit(func(exitCode int) {
		s.handleRemoteDisconnect(ls.ID, exitCode)
	})
	return ls, nil
}

func (s *Service) handleRemoteDisconnect(connectionID string, exitCode int) {
	if _, exists := s.pool.Get(connectionID); !exists {
		return
	}
	s.cancelTransfersMatching(func(snap TransferSnapshot) bool {
		return snap.ConnectionID == connectionID
	})
	s.metrics.ForgetSession(connectionID)
	if s.metrics.CurrentTargetID() == connectionID {
		s.metrics.SetTarget(nil)
	}
	if s.onSessionDisconnect != nil {
		s.onSessionDisconnect(connectionID, exitCode)
	}
}

// Disconnect 断开指定连接并清理其 SFTP 传输与指标采样基线。
func (s *Service) Disconnect(connectionID string) error {
	cid := strings.TrimSpace(connectionID)
	if _, ok := s.pool.Get(cid); !ok {
		return ErrSessionNotFound
	}
	s.cancelTransfersMatching(func(snap TransferSnapshot) bool {
		return snap.ConnectionID == cid
	})
	s.metrics.ForgetSession(cid)
	return s.pool.Disconnect(cid)
}

// DisconnectByHostID 断开指定主机当前全部活跃连接。
func (s *Service) DisconnectByHostID(hostID string) {
	hid := strings.TrimSpace(hostID)
	if hid == "" {
		return
	}
	for _, snap := range s.pool.ListSnapshots() {
		if snap.HostID == hid {
			_ = s.Disconnect(snap.ConnectionID)
		}
	}
}

// Close 关闭监控轮询、在途传输与全部活跃 SSH 连接。
func (s *Service) Close() {
	s.metrics.Stop()
	s.cancelTransfersMatching(func(TransferSnapshot) bool { return true })
	s.pool.CloseAll()
}

// GetSession 查询单条活跃会话脱敏快照。
func (s *Service) GetSession(connectionID string) (SessionSnapshot, error) {
	ls, ok := s.pool.Get(connectionID)
	if !ok {
		return SessionSnapshot{}, ErrSessionNotFound
	}
	return ls.Snapshot(), nil
}

// ListSessions 列出全部活跃会话脱敏快照。
func (s *Service) ListSessions() []SessionSnapshot {
	return s.pool.ListSnapshots()
}

func (s *Service) requireLiveSession(connectionID string) (*LiveSession, error) {
	ls, ok := s.pool.Get(strings.TrimSpace(connectionID))
	if !ok || ls == nil || !ls.Snapshot().Connected {
		return nil, ErrSessionNotFound
	}
	return ls, nil
}

// SetMetricsActive 切换监控轮询启停与目标连接（active=false 时零网络发包）。
func (s *Service) SetMetricsActive(active bool, connectionID string) error {
	cid := strings.TrimSpace(connectionID)
	if cid != "" {
		if ls, ok := s.pool.Get(cid); ok {
			s.metrics.SetTarget(NewLiveMetricsTarget(ls))
		} else if active {
			return ErrSessionNotFound
		}
	}
	s.metrics.SetActive(active)
	return nil
}

// StartMetrics 启动后台周期资源监控轮询。
func (s *Service) StartMetrics(ctx context.Context) { s.metrics.Start(ctx) }

// StopMetrics 停止后台周期资源监控轮询。
func (s *Service) StopMetrics() { s.metrics.Stop() }

// MetricsPaused 报告资源监控当前是否处于暂停零发包状态。
func (s *Service) MetricsPaused() bool { return s.metrics.Paused() }

// ValidateRegularFile 校验经宿主文件对话框或拖放传入的本地上传文件路径（拒绝相对路径、符号链接与非常规文件）。
func ValidateRegularFile(rawPath string) (string, error) {
	clean, err := validateRawAbsPath(rawPath)
	if err != nil {
		return "", err
	}
	linfo, err := os.Lstat(clean)
	if err != nil {
		return "", err
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%w: symlink not allowed", ErrUnsafePath)
	}
	if linfo.IsDir() {
		return "", ErrFolderUploadBlocked
	}
	if !linfo.Mode().IsRegular() {
		return "", ErrNonRegularUploadBlocked
	}
	realPath, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", err
	}
	return realPath, nil
}

// ValidateLocalDir 校验经宿主目录对话框传入的本地下载目录路径（拒绝相对路径与符号链接）。
func ValidateLocalDir(rawPath string) (string, error) {
	clean, err := validateRawAbsPath(rawPath)
	if err != nil {
		return "", err
	}
	linfo, err := os.Lstat(clean)
	if err != nil {
		return "", err
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%w: symlink not allowed", ErrUnsafePath)
	}
	if !linfo.IsDir() {
		return "", errors.New("ssh: target path is not a directory")
	}
	return filepath.EvalSymlinks(clean)
}

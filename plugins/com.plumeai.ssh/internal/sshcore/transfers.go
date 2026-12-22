// transfers.go 实现后台 SFTP 流式上传/下载任务生命周期管理、进度节流与取消清理。
package sshcore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const maxRetainedTransfers = 512

type transferTask struct {
	mu           sync.Mutex
	snap         TransferSnapshot
	cancel       context.CancelFunc
	sftpClient   *SFTPClient
	canceledFlag bool
	done         chan struct{}
}

func (t *transferTask) snapshot() TransferSnapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.snap
}

func (t *transferTask) update(fn func(*TransferSnapshot)) TransferSnapshot {
	t.mu.Lock()
	fn(&t.snap)
	cp := t.snap
	t.mu.Unlock()
	return cp
}

func (t *transferTask) finalize(fn func(sp *TransferSnapshot, canceled bool)) TransferSnapshot {
	t.mu.Lock()
	fn(&t.snap, t.canceledFlag)
	cp := t.snap
	t.mu.Unlock()
	return cp
}

func (t *transferTask) attachSFTP(cli *SFTPClient) bool {
	t.mu.Lock()
	if t.canceledFlag {
		t.mu.Unlock()
		_ = cli.Close()
		return false
	}
	t.sftpClient = cli
	t.mu.Unlock()
	return true
}

func (t *transferTask) detachSFTP() *SFTPClient {
	t.mu.Lock()
	cli := t.sftpClient
	t.sftpClient = nil
	t.mu.Unlock()
	return cli
}

func (t *transferTask) abort() {
	t.mu.Lock()
	t.canceledFlag = true
	cancel := t.cancel
	cli := t.sftpClient
	t.sftpClient = nil
	t.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if cli != nil {
		_ = cli.Close()
	}
}

type progressThrottle struct {
	interval time.Duration
	clock    func() time.Time
	lastEmit time.Time
	emitted  bool
}

func (p *progressThrottle) allow() bool {
	now := p.clock()
	if !p.emitted || p.interval <= 0 || now.Sub(p.lastEmit) >= p.interval {
		p.lastEmit = now
		p.emitted = true
		return true
	}
	return false
}

// StartUpload 启动后台 SFTP 流式上传任务并返回初始快照。
func (s *Service) StartUpload(
	ctx context.Context,
	connectionID string,
	localPath string,
	remoteDir string,
	onProgress TransferProgressCallback,
) (TransferSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	realLocal, err := ValidateRegularFile(localPath)
	if err != nil {
		return TransferSnapshot{}, err
	}
	info, err := os.Stat(realLocal)
	if err != nil {
		return TransferSnapshot{}, err
	}
	baseName := filepath.Base(realLocal)
	if !IsSafeEntryName(baseName) {
		return TransferSnapshot{}, fmt.Errorf("%w: %q", ErrUnsafePath, baseName)
	}
	if err := ValidateRemotePath(remoteDir); err != nil {
		return TransferSnapshot{}, err
	}
	ls, err := s.requireLiveSession(connectionID)
	if err != nil {
		return TransferSnapshot{}, err
	}

	taskCtx, cancel := context.WithCancel(ctx)
	task := &transferTask{
		snap: TransferSnapshot{
			TransferID:    "xfer-" + randomShortHex(),
			ConnectionID:  ls.ID,
			Direction:     TransferUpload,
			RemotePath:    path.Join(cleanRemotePath(remoteDir), baseName),
			LocalPath:     realLocal,
			TotalBytes:    info.Size(),
			State:         TransferPending,
			UpdatedAtUnix: s.now().Unix(),
		},
		cancel: cancel,
		done:   make(chan struct{}),
	}
	s.registerTransfer(task)
	initSnap := task.snapshot()
	go s.runUploadTransfer(taskCtx, task, ls, realLocal, remoteDir, onProgress)
	return initSnap, nil
}

// StartDownload 启动后台 SFTP 流式下载任务并返回初始快照。
func (s *Service) StartDownload(
	ctx context.Context,
	connectionID string,
	remotePath string,
	localDir string,
	onProgress TransferProgressCallback,
) (TransferSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	realDir, err := ValidateLocalDir(localDir)
	if err != nil {
		return TransferSnapshot{}, err
	}
	if err := ValidateRemotePath(remotePath); err != nil {
		return TransferSnapshot{}, err
	}
	rawBase := path.Base(strings.TrimRight(strings.TrimSpace(remotePath), "/"))
	if !IsSafeEntryName(rawBase) {
		return TransferSnapshot{}, fmt.Errorf("%w: %q", ErrUnsafePath, remotePath)
	}
	ls, err := s.requireLiveSession(connectionID)
	if err != nil {
		return TransferSnapshot{}, err
	}

	taskCtx, cancel := context.WithCancel(ctx)
	task := &transferTask{
		snap: TransferSnapshot{
			TransferID:    "xfer-" + randomShortHex(),
			ConnectionID:  ls.ID,
			Direction:     TransferDownload,
			RemotePath:    cleanRemotePath(remotePath),
			LocalPath:     realDir,
			State:         TransferPending,
			UpdatedAtUnix: s.now().Unix(),
		},
		cancel: cancel,
		done:   make(chan struct{}),
	}
	s.registerTransfer(task)
	initSnap := task.snapshot()
	go s.runDownloadTransfer(taskCtx, task, ls, remotePath, realDir, onProgress)
	return initSnap, nil
}

func (s *Service) runUploadTransfer(ctx context.Context, task *transferTask, ls *LiveSession, localPath, remoteDir string, onProgress TransferProgressCallback) {
	defer close(task.done)
	defer func() {
		if cli := task.detachSFTP(); cli != nil {
			_ = cli.Close()
		}
	}()
	throttle := progressThrottle{interval: s.progressInterval, clock: s.now}
	sftpCli, err := ls.OpenSFTP(ctx)
	if err != nil {
		s.finishTransfer(task, "", "", 0, 0, err, ctx, onProgress)
		return
	}
	if !task.attachSFTP(sftpCli) {
		s.finishTransfer(task, "", "", 0, 0, context.Canceled, ctx, onProgress)
		return
	}
	running := task.update(func(sp *TransferSnapshot) {
		sp.State = TransferRunning
		sp.UpdatedAtUnix = s.now().Unix()
	})
	if throttle.allow() {
		s.emitTransfer(running, onProgress)
	}
	var lastWritten, lastTotal int64
	uploadedPath, err := sftpCli.UploadFile(ctx, localPath, remoteDir, func(written, total int64) {
		lastWritten, lastTotal = written, total
		cur := task.update(func(sp *TransferSnapshot) {
			sp.State = TransferRunning
			sp.BytesDone = written
			sp.TotalBytes = total
			sp.UpdatedAtUnix = s.now().Unix()
		})
		if throttle.allow() {
			s.emitTransfer(cur, onProgress)
		}
	})
	if err == nil && lastTotal > 0 {
		lastWritten = lastTotal
	}
	s.finishTransfer(task, uploadedPath, "", lastWritten, lastTotal, err, ctx, onProgress)
}

func (s *Service) runDownloadTransfer(ctx context.Context, task *transferTask, ls *LiveSession, remotePath, localDir string, onProgress TransferProgressCallback) {
	defer close(task.done)
	defer func() {
		if cli := task.detachSFTP(); cli != nil {
			_ = cli.Close()
		}
	}()
	throttle := progressThrottle{interval: s.progressInterval, clock: s.now}
	sftpCli, err := ls.OpenSFTP(ctx)
	if err != nil {
		s.finishTransfer(task, "", "", 0, 0, err, ctx, onProgress)
		return
	}
	if !task.attachSFTP(sftpCli) {
		s.finishTransfer(task, "", "", 0, 0, context.Canceled, ctx, onProgress)
		return
	}
	totalBytes, statErr := sftpCli.StatSize(ctx, remotePath)
	if statErr != nil {
		totalBytes = 0
	}
	running := task.update(func(sp *TransferSnapshot) {
		sp.State = TransferRunning
		sp.TotalBytes = totalBytes
		sp.UpdatedAtUnix = s.now().Unix()
	})
	if throttle.allow() {
		s.emitTransfer(running, onProgress)
	}
	var lastRead int64
	savedPath, err := sftpCli.DownloadFile(ctx, remotePath, localDir, func(read int64) {
		lastRead = read
		cur := task.update(func(sp *TransferSnapshot) {
			sp.State = TransferRunning
			sp.BytesDone = read
			if sp.TotalBytes < read {
				sp.TotalBytes = read
			}
			sp.UpdatedAtUnix = s.now().Unix()
		})
		if throttle.allow() {
			s.emitTransfer(cur, onProgress)
		}
	})
	if err == nil && totalBytes == 0 {
		totalBytes = lastRead
	}
	s.finishTransfer(task, "", savedPath, lastRead, totalBytes, err, ctx, onProgress)
}

func (s *Service) finishTransfer(task *transferTask, remotePath, localPath string, bytesDone, totalBytes int64, err error, ctx context.Context, onProgress TransferProgressCallback) {
	finalSnap := task.finalize(func(sp *TransferSnapshot, canceled bool) {
		if remotePath != "" {
			sp.RemotePath = remotePath
		}
		if localPath != "" {
			sp.LocalPath = localPath
		}
		if bytesDone > sp.BytesDone {
			sp.BytesDone = bytesDone
		}
		if totalBytes > sp.TotalBytes {
			sp.TotalBytes = totalBytes
		}
		sp.UpdatedAtUnix = s.now().Unix()
		switch {
		case err == nil && !canceled:
			sp.State = TransferCompleted
			if sp.TotalBytes == 0 {
				sp.TotalBytes = sp.BytesDone
			}
		case canceled || errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled):
			sp.State = TransferCanceled
			if err != nil {
				sp.Error = s.redactText(err.Error())
			} else {
				sp.Error = context.Canceled.Error()
			}
		default:
			sp.State = TransferFailed
			sp.Error = s.redactText(err.Error())
		}
	})
	s.emitTransfer(finalSnap, onProgress)
}

func (s *Service) emitTransfer(snap TransferSnapshot, onProgress TransferProgressCallback) {
	if onProgress != nil {
		onProgress(snap)
	}
	if s.onTransferUpdate != nil {
		s.onTransferUpdate(snap)
	}
}

func (s *Service) registerTransfer(task *transferTask) {
	s.transferMu.Lock()
	defer s.transferMu.Unlock()
	s.transfers[task.snap.TransferID] = task
	s.transferOrder = append(s.transferOrder, task.snap.TransferID)
	for len(s.transferOrder) > maxRetainedTransfers {
		evicted := false
		for i, id := range s.transferOrder {
			if t := s.transfers[id]; t != nil && !t.snapshot().State.IsTerminal() {
				continue
			}
			delete(s.transfers, id)
			s.transferOrder = append(s.transferOrder[:i], s.transferOrder[i+1:]...)
			evicted = true
			break
		}
		if !evicted {
			break
		}
	}
}

// CancelTransfer 取消指定在途 SFTP 传输任务。
func (s *Service) CancelTransfer(transferID string) error {
	s.transferMu.RLock()
	task := s.transfers[strings.TrimSpace(transferID)]
	s.transferMu.RUnlock()
	if task == nil {
		return ErrTransferNotFound
	}
	task.abort()
	return nil
}

// ListTransfers 按创建顺序列出指定连接（或全部）的 SFTP 传输任务快照。
func (s *Service) ListTransfers(connectionID string) []TransferSnapshot {
	cid := strings.TrimSpace(connectionID)
	s.transferMu.RLock()
	order := slices.Clone(s.transferOrder)
	tasks := make([]*transferTask, 0, len(order))
	for _, id := range order {
		if t := s.transfers[id]; t != nil {
			tasks = append(tasks, t)
		}
	}
	s.transferMu.RUnlock()
	out := make([]TransferSnapshot, 0, len(tasks))
	for _, t := range tasks {
		snap := t.snapshot()
		if cid != "" && snap.ConnectionID != cid {
			continue
		}
		out = append(out, snap)
	}
	return out
}

func (s *Service) cancelTransfersMatching(match func(TransferSnapshot) bool) {
	s.transferMu.RLock()
	var targets []*transferTask
	for _, t := range s.transfers {
		if t == nil {
			continue
		}
		snap := t.snapshot()
		if !snap.State.IsTerminal() && match(snap) {
			targets = append(targets, t)
		}
	}
	s.transferMu.RUnlock()
	for _, t := range targets {
		t.abort()
	}
}

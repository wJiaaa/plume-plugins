// Package atomicfile 提供同目录私有临时文件的原子替换写入（WritePrivate）与跨平台重命名重试（RenameWithRetry）原语。
// 本包仅承担同目录排他创建 0600 临时文件、完整写入与文件 Sync、关闭及权限校验、
// 重命名替换（Windows 瞬时占用按递增退避重试，非 Windows 仅尝试 1 次）与失败清理；
// 父目录创建、业务锁、非 0600 权限定制、编码加密及 SQLite checkpoint 等语义均由调用方负责。
package sshcore

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"time"
)

const (
	privateFileMode        os.FileMode = 0o600
	tempRandomBytes                    = 6
	windowsRenameAttempts              = 8
	windowsRenameBaseDelay             = 15 * time.Millisecond
)

type tempFile interface {
	Write(p []byte) (int, error)
	Sync() error
	Close() error
}

type renamePolicy struct {
	attempts  int
	baseDelay time.Duration
}

type writeOps struct {
	randRead func([]byte) (int, error)
	openTemp func(path string) (tempFile, error)
	chmod    func(path string, mode os.FileMode) error
	rename   func(oldpath, newpath string) error
	remove   func(path string) error
	sleep    func(time.Duration)
	policy   renamePolicy
}

// WritePrivate 将完整内容写入同目录的私有临时文件（0600），同步并关闭后再替换目标文件。
// 调用方须预先创建父目录，并自行负责业务锁、数据编码与加密。
//
// 任一步骤失败时均返回错误并清理临时文件；在重命名替换成功之前，已有目标文件内容保持不变。
// Windows 上重命名遇到瞬时占用时会按递增退避重试。
// 本函数仅对临时文件执行 Sync，不执行父目录 fsync，因此不承诺断电级持久化恢复。
func writePrivateFile(path string, data []byte) error {
	return writePrivateWith(path, data, defaultWriteOps())
}

// RenameWithRetry 执行文件或目录原子重命名，供自控临时文件权限、目录交换或 SQLite 备份路径复用统一重试策略。
// Windows 上遇到杀毒软件或索引进程瞬时占用时按递增退避最多尝试 8 次（基准间隔 15ms），
// 非 Windows 平台仅尝试 1 次。持续失败时返回最后一次 os.Rename 错误，源临时文件或备份目录清理由调用方负责。
func renameWithRetryPath(src, dst string) error {
	return renameWithRetry(src, dst, os.Rename, time.Sleep, defaultRenamePolicy(runtime.GOOS))
}

func defaultWriteOps() writeOps {
	return writeOps{
		randRead: rand.Read,
		openTemp: openPrivateTempFile,
		chmod:    os.Chmod,
		rename:   os.Rename,
		remove:   os.Remove,
		sleep:    time.Sleep,
		policy:   defaultRenamePolicy(runtime.GOOS),
	}
}

func defaultRenamePolicy(goos string) renamePolicy {
	if goos == "windows" {
		return renamePolicy{
			attempts:  windowsRenameAttempts,
			baseDelay: windowsRenameBaseDelay,
		}
	}
	return renamePolicy{attempts: 1}
}

func openPrivateTempFile(path string) (tempFile, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, privateFileMode)
}

func writePrivateWith(path string, data []byte, ops writeOps) (retErr error) {
	if strings.TrimSpace(path) == "" {
		return errors.New("atomicfile: target path is empty")
	}
	tmp, err := nextTempPath(path, ops.randRead)
	if err != nil {
		return fmt.Errorf("atomicfile: generate temp name: %w", err)
	}
	f, err := ops.openTemp(tmp)
	if err != nil {
		return fmt.Errorf("atomicfile: create temp file: %w", err)
	}

	closed := false
	renamed := false
	defer func() {
		retErr = cleanupTemp(tmp, f, tempCleanupState{closed: closed, renamed: renamed}, ops.remove, retErr)
	}()

	if err := writeAndSyncTemp(f, data); err != nil {
		return err
	}
	closed = true
	if err := f.Close(); err != nil {
		return fmt.Errorf("atomicfile: close temp file: %w", err)
	}
	if err := ops.chmod(tmp, privateFileMode); err != nil {
		return fmt.Errorf("atomicfile: chmod temp file: %w", err)
	}
	if err := renameWithRetry(tmp, path, ops.rename, ops.sleep, ops.policy); err != nil {
		return fmt.Errorf("atomicfile: replace target: %w", err)
	}
	renamed = true
	return nil
}

func nextTempPath(path string, randRead func([]byte) (int, error)) (string, error) {
	var randBuf [tempRandomBytes]byte
	n, err := randRead(randBuf[:])
	if err != nil {
		return "", err
	}
	if n != len(randBuf) {
		return "", io.ErrUnexpectedEOF
	}
	return fmt.Sprintf("%s.%s.tmp", path, hex.EncodeToString(randBuf[:])), nil
}

func writeAndSyncTemp(f tempFile, data []byte) error {
	n, err := f.Write(data)
	if err != nil {
		return fmt.Errorf("atomicfile: write temp file: %w", err)
	}
	if n != len(data) {
		return fmt.Errorf("atomicfile: write temp file: %w", io.ErrShortWrite)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("atomicfile: sync temp file: %w", err)
	}
	return nil
}

func renameWithRetry(
	tmp string,
	target string,
	rename func(oldpath, newpath string) error,
	sleep func(time.Duration),
	policy renamePolicy,
) error {
	attempts := policy.attempts
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	for i := 0; i < attempts; i++ {
		if err := rename(tmp, target); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if i+1 < attempts && policy.baseDelay > 0 {
			sleep(time.Duration(i+1) * policy.baseDelay)
		}
	}
	return lastErr
}

type tempCleanupState struct {
	closed  bool
	renamed bool
}

func cleanupTemp(
	tmp string,
	f tempFile,
	state tempCleanupState,
	remove func(string) error,
	retErr error,
) error {
	if state.renamed {
		return retErr
	}
	var cleanupErrs []error
	if !state.closed {
		if cerr := f.Close(); cerr != nil {
			cleanupErrs = append(cleanupErrs, fmt.Errorf("atomicfile: close temp on failure: %w", cerr))
		}
	}
	if rerr := remove(tmp); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		cleanupErrs = append(cleanupErrs, fmt.Errorf("atomicfile: remove temp file: %w", rerr))
	}
	if len(cleanupErrs) == 0 {
		return retErr
	}
	if retErr == nil {
		return errors.Join(cleanupErrs...)
	}
	return errors.Join(append([]error{retErr}, cleanupErrs...)...)
}

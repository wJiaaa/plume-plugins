// sftp.go 提供精简 SFTP v3 高层文件操作（家目录、列目录、文件大小探测、上传禁目录/非常规文件、下载原子 O_EXCL 序号防重名、重命名与仅删文件/空目录）。
package sshcore

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/crypto/ssh"
)

// SFTPClient 封装精简 SFTP v3 协议客户端（纯 Go 标准库 + golang.org/x/crypto/ssh）。
type SFTPClient struct {
	mu     sync.Mutex
	r      io.Reader
	w      io.WriteCloser
	closer func() error
	nextID atomic.Uint32
	closed atomic.Bool
}

// DialSFTP 在既有 SSH 连接上启动 sftp 子系统并完成 v3 握手。
func DialSFTP(ctx context.Context, client *ssh.Client) (*SFTPClient, error) {
	if client == nil {
		return nil, ErrSessionNotFound
	}
	sess, err := client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("ssh: sftp new session: %w", err)
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	stdin, err := sess.StdinPipe()
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	if err := sess.RequestSubsystem("sftp"); err != nil {
		_ = sess.Close()
		return nil, fmt.Errorf("ssh: sftp subsystem: %w", err)
	}
	c, err := NewSFTPFromPipes(ctx, stdout, stdin, sess.Close)
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	return c, nil
}

// NewSFTPFromPipes 在任意全双工流上完成 SFTP v3 握手（供真实子系统与纯内存环回单测共用）。
func NewSFTPFromPipes(ctx context.Context, r io.Reader, w io.WriteCloser, closer func() error) (*SFTPClient, error) {
	sc := &SFTPClient{r: r, w: w, closer: closer}
	var initBody [4]byte
	binary.BigEndian.PutUint32(initBody[:], 3)
	typ, _, err := sc.roundTrip(ctx, fxpInit, initBody[:], false)
	if err != nil {
		_ = sc.Close()
		return nil, err
	}
	if typ != fxpVersion {
		_ = sc.Close()
		return nil, fmt.Errorf("ssh: sftp unexpected handshake packet type %d", typ)
	}
	return sc, nil
}

// Close 幂等关闭 SFTP 子系统会话。
func (c *SFTPClient) Close() error {
	if !c.closed.CompareAndSwap(false, true) {
		return nil
	}
	var errs []error
	if c.w != nil {
		_ = c.w.Close()
	}
	if c.closer != nil {
		if err := c.closer(); err != nil && !errors.Is(err, io.EOF) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// HomeDir 通过 SSH_FXP_REALPATH(".") 解析远端用户家目录。
func (c *SFTPClient) HomeDir(ctx context.Context) (string, error) {
	typ, resp, err := c.roundTrip(ctx, fxpRealpath, appendStr(nil, "."), true)
	if err != nil {
		return "", err
	}
	if typ == fxpStatus {
		return "", parseStatusErr(resp, false)
	}
	if typ != fxpName {
		return "", fmt.Errorf("ssh: sftp realpath unexpected type %d", typ)
	}
	entries, err := parseNamePacket(resp, "")
	if err != nil || len(entries) == 0 {
		return "/", err
	}
	return entries[0].Name, nil
}

// StatSize 通过 SSH_FXP_STAT 探测远端文件字节数（供后台下载进度汇报总量，不含文件目录穿越）。
func (c *SFTPClient) StatSize(ctx context.Context, remotePath string) (int64, error) {
	if err := ValidateRemotePath(remotePath); err != nil {
		return 0, err
	}
	typ, resp, err := c.roundTrip(ctx, fxpStat, appendStr(nil, cleanRemotePath(remotePath)), true)
	if err != nil {
		return 0, err
	}
	if typ == fxpStatus {
		return 0, parseStatusErr(resp, false)
	}
	if typ != fxpAttrs {
		return 0, fmt.Errorf("ssh: sftp stat unexpected type %d", typ)
	}
	size, _, _, _, err := readAttrs(resp, 0)
	if err != nil {
		return 0, err
	}
	return int64(size), nil
}

// ListDir 列出远端目录内容（目录优先，按名称排序）。
func (c *SFTPClient) ListDir(ctx context.Context, dir string) ([]SFTPEntry, error) {
	if err := ValidateRemotePath(dir); err != nil {
		return nil, err
	}
	cleanDir := cleanRemotePath(dir)
	handle, err := c.openHandle(ctx, fxpOpendir, appendStr(nil, cleanDir))
	if err != nil {
		return nil, err
	}
	defer c.closeHandle(context.Background(), handle)

	var entries []SFTPEntry
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		typ, resp, err := c.roundTrip(ctx, fxpReaddir, appendStr(nil, string(handle)), true)
		if err != nil {
			return nil, err
		}
		if typ == fxpStatus {
			code, msg := parseStatus(resp)
			if code == fxEOF {
				break
			}
			return nil, fmt.Errorf("ssh: sftp readdir failed (%d): %s", code, msg)
		}
		if typ != fxpName {
			return nil, fmt.Errorf("ssh: sftp readdir unexpected type %d", typ)
		}
		batch, err := parseNamePacket(resp, cleanDir)
		if err != nil {
			return nil, err
		}
		for _, e := range batch {
			if e.Name == "." || e.Name == ".." {
				continue
			}
			// 远端符号链接（S_IFLNK=0120000）补做一次 SSH_FXP_STAT，正确识别指向目录的软链以便 SFTP 直接双击进入。
			if !e.IsDir && (e.Mode&0o170000) == 0o120000 {
				if stType, stResp, stErr := c.roundTrip(ctx, fxpStat, appendStr(nil, e.Path), true); stErr == nil && stType == fxpAttrs {
					if sz, mode, _, _, aerr := readAttrs(stResp, 0); aerr == nil {
						e.IsDir = (mode & 0o170000) == 0o040000
						if !e.IsDir && sz > 0 {
							e.Size = sz
						}
					}
				}
			}
			entries = append(entries, e)
		}
	}
	slices.SortStableFunc(entries, func(a, b SFTPEntry) int {
		if a.IsDir != b.IsDir {
			if a.IsDir {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return entries, nil
}

// UploadFile 上传单个本地常规文件至远端目录（覆盖同名远端文件，严格拒绝目录及 FIFO/设备等非常规文件，支持 ctx 取消）。
func (c *SFTPClient) UploadFile(ctx context.Context, localPath, remoteDir string, onProgress func(written, total int64)) (string, error) {
	if err := ValidateRemotePath(remoteDir); err != nil {
		return "", err
	}
	info, err := os.Stat(localPath)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", ErrFolderUploadBlocked
	}
	if !info.Mode().IsRegular() {
		return "", ErrNonRegularUploadBlocked
	}
	baseName := filepath.Base(localPath)
	if !IsSafeEntryName(baseName) {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, baseName)
	}
	src, err := os.Open(localPath)
	if err != nil {
		return "", err
	}
	defer func() { _ = src.Close() }()
	if finfo, ferr := src.Stat(); ferr != nil {
		return "", ferr
	} else if !finfo.Mode().IsRegular() {
		return "", ErrNonRegularUploadBlocked
	}

	remotePath := path.Join(cleanRemotePath(remoteDir), baseName)
	body := appendStr(nil, remotePath)
	body = binary.BigEndian.AppendUint32(body, fxfWrite|fxfCreat|fxfTrunc)
	body = binary.BigEndian.AppendUint32(body, 0)

	handle, err := c.openHandle(ctx, fxpOpen, body)
	if err != nil {
		return "", err
	}
	defer c.closeHandle(context.Background(), handle)

	buf := make([]byte, sftpChunkBytes)
	var offset uint64
	total := info.Size()
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			req := appendStr(nil, string(handle))
			req = binary.BigEndian.AppendUint64(req, offset)
			req = appendBytes(req, buf[:n])
			typ, resp, werr := c.roundTrip(ctx, fxpWrite, req, true)
			if werr != nil {
				return "", werr
			}
			if typ != fxpStatus {
				return "", fmt.Errorf("ssh: sftp write unexpected type %d", typ)
			}
			if serr := parseStatusErr(resp, false); serr != nil {
				return "", serr
			}
			offset += uint64(n)
			if onProgress != nil {
				onProgress(int64(offset), total)
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return "", rerr
		}
	}
	return remotePath, nil
}

// DownloadFile 下载远端文件至本地目录（重名在 O_EXCL 遇 ErrExist 时原子递增 (1)/(2) 序号重试不覆盖，严防路径穿越）。
func (c *SFTPClient) DownloadFile(ctx context.Context, remotePath, localDir string, onProgress func(read int64)) (string, error) {
	if err := ValidateRemotePath(remotePath); err != nil {
		return "", err
	}
	rawBase := sanitizeLocalDownloadFilename(path.Base(strings.TrimRight(strings.TrimSpace(remotePath), "/")))
	if !IsSafeEntryName(rawBase) {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, remotePath)
	}
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		return "", err
	}
	body := appendStr(nil, cleanRemotePath(remotePath))
	body = binary.BigEndian.AppendUint32(body, fxfRead)
	body = binary.BigEndian.AppendUint32(body, 0)

	handle, err := c.openHandle(ctx, fxpOpen, body)
	if err != nil {
		return "", err
	}
	defer c.closeHandle(context.Background(), handle)

	dst, dstPath, err := openUniqueLocalFile(localDir, rawBase)
	if err != nil {
		return "", err
	}
	okDone := false
	dstClosed := false
	defer func() {
		if !dstClosed {
			// 错误或取消提前返回路径关闭本地文件，随后删除半成品避免残余损坏文件。
			_ = dst.Close()
		}
		if !okDone {
			// 下载中途取消或失败时清理半成品文件，不保留损坏副本。
			_ = os.Remove(dstPath)
		}
	}()

	var offset uint64
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		req := appendStr(nil, string(handle))
		req = binary.BigEndian.AppendUint64(req, offset)
		req = binary.BigEndian.AppendUint32(req, sftpChunkBytes)
		typ, resp, rerr := c.roundTrip(ctx, fxpRead, req, true)
		if rerr != nil {
			return "", rerr
		}
		if typ == fxpStatus {
			code, msg := parseStatus(resp)
			if code == fxEOF {
				break
			}
			return "", fmt.Errorf("ssh: sftp read failed (%d): %s", code, msg)
		}
		if typ != fxpData {
			return "", fmt.Errorf("ssh: sftp read unexpected type %d", typ)
		}
		chunk, _, perr := readBytes(resp, 0)
		if perr != nil {
			return "", perr
		}
		if len(chunk) == 0 {
			break
		}
		if _, werr := dst.Write(chunk); werr != nil {
			return "", werr
		}
		offset += uint64(len(chunk))
		if onProgress != nil {
			onProgress(int64(offset))
		}
	}
	dstClosed = true
	if err := dst.Close(); err != nil {
		return "", err
	}
	okDone = true
	return dstPath, nil
}

// Rename 重命名或移动远端路径（严防非法穿越段或控制字符）。
func (c *SFTPClient) Rename(ctx context.Context, oldPath, newPath string) error {
	if err := ValidateRemotePath(oldPath); err != nil {
		return err
	}
	if err := ValidateRemotePath(newPath); err != nil {
		return err
	}
	body := appendStr(nil, cleanRemotePath(oldPath))
	body = appendStr(body, cleanRemotePath(newPath))
	typ, resp, err := c.roundTrip(ctx, fxpRename, body, true)
	if err != nil {
		return err
	}
	if typ != fxpStatus {
		return fmt.Errorf("ssh: sftp rename unexpected type %d", typ)
	}
	return parseStatusErr(resp, false)
}

// Mkdir 在远端 SFTP 创建目录（SSH_FXP_MKDIR）。
func (c *SFTPClient) Mkdir(ctx context.Context, remotePath string) error {
	if err := ValidateRemotePath(remotePath); err != nil {
		return err
	}
	body := appendStr(nil, cleanRemotePath(remotePath))
	body = binary.BigEndian.AppendUint32(body, 0)
	typ, resp, err := c.roundTrip(ctx, fxpMkdir, body, true)
	if err != nil {
		return err
	}
	if typ != fxpStatus {
		return fmt.Errorf("ssh: sftp mkdir unexpected type %d", typ)
	}
	return parseStatusErr(resp, false)
}

// Delete 删除远端文件（REMOVE）或空目录（RMDIR）；非空目录返回 ErrNotEmptyDir，绝不递归删除。
func (c *SFTPClient) Delete(ctx context.Context, remotePath string, isDir bool) error {
	if err := ValidateRemotePath(remotePath); err != nil {
		return err
	}
	pktType := fxpRemove
	if isDir {
		pktType = fxpRmdir
	}
	typ, resp, err := c.roundTrip(ctx, pktType, appendStr(nil, cleanRemotePath(remotePath)), true)
	if err != nil {
		return err
	}
	if typ != fxpStatus {
		return fmt.Errorf("ssh: sftp delete unexpected type %d", typ)
	}
	return parseStatusErr(resp, isDir)
}

// UniqueLocalPath 为本地下载目录生成不重名的目标路径，严拒 ..、/、\ 及控制字符，冲突时自动追加 " (1)"、" (2)" 序号。
func UniqueLocalPath(dir, filename string) (string, error) {
	base := strings.TrimSpace(filename)
	if !IsSafeEntryName(base) {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, filename)
	}
	candidate := filepath.Join(dir, base)
	if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
		return candidate, nil
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for i := 1; i < 10000; i++ {
		next := filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if _, err := os.Stat(next); errors.Is(err, os.ErrNotExist) {
			return next, nil
		}
	}
	return filepath.Join(dir, fmt.Sprintf("%s-%s%s", stem, randomShortHex(), ext)), nil
}

func openUniqueLocalFile(dir, filename string) (*os.File, string, error) {
	base := strings.TrimSpace(filename)
	if !IsSafeEntryName(base) {
		return nil, "", fmt.Errorf("%w: %q", ErrUnsafePath, filename)
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	tryOpen := func(name string) (*os.File, string, error) {
		candidate := filepath.Join(dir, name)
		f, err := os.OpenFile(candidate, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		return f, candidate, err
	}
	for i := 0; i < 10000; i++ {
		name := base
		if i > 0 {
			name = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		if f, p, err := tryOpen(name); err == nil {
			return f, p, nil
		} else if !errors.Is(err, os.ErrExist) {
			return nil, "", err
		}
	}
	for i := 0; i < 8; i++ {
		if f, p, err := tryOpen(fmt.Sprintf("%s-%s%s", stem, randomShortHex(), ext)); err == nil {
			return f, p, nil
		} else if !errors.Is(err, os.ErrExist) {
			return nil, "", err
		}
	}
	return nil, "", errors.New("ssh: sftp failed to allocate unique local file")
}

// SFTPHomeDir 校验租约并解析指定活跃连接的远端家目录（复用长连接 SFTP 通道）。
func (s *Service) SFTPHomeDir(ctx context.Context, connectionID string) (string, error) {
	var out string
	err := s.withSharedSFTP(ctx, connectionID, func(cli *SFTPClient) error {
		var herr error
		out, herr = cli.HomeDir(ctx)
		return herr
	})
	return out, err
}

// SFTPListDir 校验租约并列出指定活跃连接的远端目录条目（复用长连接 SFTP 通道）。
func (s *Service) SFTPListDir(ctx context.Context, connectionID, remoteDir string) ([]SFTPEntry, error) {
	var out []SFTPEntry
	err := s.withSharedSFTP(ctx, connectionID, func(cli *SFTPClient) error {
		var lerr error
		out, lerr = cli.ListDir(ctx, remoteDir)
		return lerr
	})
	return out, err
}

// SFTPRename 校验租约并重命名远端文件或目录。
func (s *Service) SFTPRename(ctx context.Context, connectionID, oldPath, newPath string) error {
	return s.withSharedSFTP(ctx, connectionID, func(cli *SFTPClient) error {
		return cli.Rename(ctx, oldPath, newPath)
	})
}

// SFTPMkdir 校验租约并在远端 SFTP 创建新目录。
func (s *Service) SFTPMkdir(ctx context.Context, connectionID, remotePath string) error {
	return s.withSharedSFTP(ctx, connectionID, func(cli *SFTPClient) error {
		return cli.Mkdir(ctx, remotePath)
	})
}

// SFTPDelete 校验租约并删除远端文件或空目录（严禁递归删非空目录）。
func (s *Service) SFTPDelete(ctx context.Context, connectionID, remotePath string, isDir bool) error {
	return s.withSharedSFTP(ctx, connectionID, func(cli *SFTPClient) error {
		return cli.Delete(ctx, remotePath, isDir)
	})
}

func (s *Service) withSharedSFTP(ctx context.Context, connectionID string, fn func(*SFTPClient) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	ls, err := s.requireLiveSession(connectionID)
	if err != nil {
		return err
	}
	ls.sftpMu.Lock()
	defer ls.sftpMu.Unlock()
	for attempt := 0; attempt < 2; attempt++ {
		if ls.sftpCli == nil || ls.sftpCli.closed.Load() {
			cli, derr := ls.OpenSFTP(ctx)
			if derr != nil {
				return derr
			}
			ls.sftpCli = cli
		}
		err = fn(ls.sftpCli)
		if err == nil || !ls.sftpCli.closed.Load() || ctx.Err() != nil {
			return err
		}
		// 复用通道若意外 EOF 或关闭则自动重建一次再重试。
		_ = ls.sftpCli.Close()
		ls.sftpCli = nil
	}
	return err
}

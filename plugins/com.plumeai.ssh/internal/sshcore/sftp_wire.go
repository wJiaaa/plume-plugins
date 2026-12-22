// sftp_wire.go 实现精简 SFTP v3 协议常量、带 ctx 取消的往返收发、二进制包编解码与路径安全校验。
package sshcore

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	fxpInit     byte = 1
	fxpVersion  byte = 2
	fxpOpen     byte = 3
	fxpClose    byte = 4
	fxpRead     byte = 5
	fxpWrite    byte = 6
	fxpOpendir  byte = 11
	fxpReaddir  byte = 12
	fxpRemove   byte = 13
	fxpMkdir    byte = 14
	fxpRmdir    byte = 15
	fxpRealpath byte = 16
	fxpStat     byte = 17
	fxpRename   byte = 18
	fxpStatus   byte = 101
	fxpHandle   byte = 102
	fxpData     byte = 103
	fxpName     byte = 104
	fxpAttrs    byte = 105

	fxOK         uint32 = 0
	fxEOF        uint32 = 1
	fxNoSuchFile uint32 = 2
	fxPermDenied uint32 = 3
	fxFailure    uint32 = 4

	fxfRead  uint32 = 0x00000001
	fxfWrite uint32 = 0x00000002
	fxfCreat uint32 = 0x00000008
	fxfTrunc uint32 = 0x00000010

	attrSize        uint32 = 0x00000001
	attrUIDGID      uint32 = 0x00000002
	attrPermissions uint32 = 0x00000004
	attrACModTime   uint32 = 0x00000008
	attrExtended    uint32 = 0x80000000

	sftpChunkBytes = 64 * 1024
)

func (c *SFTPClient) openHandle(ctx context.Context, pktType byte, body []byte) ([]byte, error) {
	typ, resp, err := c.roundTrip(ctx, pktType, body, true)
	if err != nil {
		return nil, err
	}
	if typ == fxpStatus {
		return nil, parseStatusErr(resp, false)
	}
	if typ != fxpHandle {
		return nil, fmt.Errorf("ssh: sftp expected handle packet, got %d", typ)
	}
	h, _, err := readBytes(resp, 0)
	return h, err
}

func (c *SFTPClient) closeHandle(ctx context.Context, handle []byte) {
	if len(handle) == 0 || c.closed.Load() {
		return
	}
	// 关闭远端句柄属尽力释放，连接已断时忽略返回错误。
	_, _, _ = c.roundTrip(ctx, fxpClose, appendStr(nil, string(handle)), true)
}

func (c *SFTPClient) roundTrip(ctx context.Context, pktType byte, body []byte, withID bool) (byte, []byte, error) {
	if err := ctx.Err(); err != nil {
		return 0, nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, nil, err
	}

	var payload []byte
	var reqID uint32
	if withID {
		reqID = c.nextID.Add(1)
		payload = make([]byte, 1+4+len(body))
		payload[0] = pktType
		binary.BigEndian.PutUint32(payload[1:5], reqID)
		copy(payload[5:], body)
	} else {
		payload = make([]byte, 1+len(body))
		payload[0] = pktType
		copy(payload[1:], body)
	}

	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(payload)))
	if _, err := c.w.Write(hdr[:]); err != nil {
		return 0, nil, err
	}
	if _, err := c.w.Write(payload); err != nil {
		return 0, nil, err
	}

	type readRes struct {
		typ  byte
		data []byte
		err  error
	}
	ch := make(chan readRes, 1)
	go func() {
		var rh [4]byte
		if _, err := io.ReadFull(c.r, rh[:]); err != nil {
			ch <- readRes{err: err}
			return
		}
		plen := binary.BigEndian.Uint32(rh[:])
		if plen == 0 || plen > 16*1024*1024 {
			ch <- readRes{err: fmt.Errorf("ssh: sftp invalid packet length %d", plen)}
			return
		}
		pkt := make([]byte, plen)
		if _, err := io.ReadFull(c.r, pkt); err != nil {
			ch <- readRes{err: err}
			return
		}
		if withID {
			if len(pkt) < 5 {
				ch <- readRes{err: errors.New("ssh: sftp truncated response packet")}
				return
			}
			gotID := binary.BigEndian.Uint32(pkt[1:5])
			if gotID != reqID {
				ch <- readRes{err: fmt.Errorf("%w: want %d got %d", ErrSFTPReqIDMismatch, reqID, gotID)}
				return
			}
			ch <- readRes{typ: pkt[0], data: pkt[5:]}
			return
		}
		ch <- readRes{typ: pkt[0], data: pkt[1:]}
	}()

	select {
	case res := <-ch:
		if errors.Is(res.err, ErrSFTPReqIDMismatch) {
			_ = c.Close()
		}
		return res.typ, res.data, res.err
	case <-ctx.Done():
		_ = c.Close()
		return 0, nil, ctx.Err()
	}
}

func cleanRemotePath(p string) string {
	s := strings.TrimSpace(p)
	if s == "" {
		return "."
	}
	return path.Clean(s)
}

func appendStr(dst []byte, s string) []byte {
	dst = binary.BigEndian.AppendUint32(dst, uint32(len(s)))
	return append(dst, s...)
}

func appendBytes(dst, b []byte) []byte {
	dst = binary.BigEndian.AppendUint32(dst, uint32(len(b)))
	return append(dst, b...)
}

func readBytes(buf []byte, off int) ([]byte, int, error) {
	if off+4 > len(buf) {
		return nil, off, io.ErrUnexpectedEOF
	}
	n := int(binary.BigEndian.Uint32(buf[off : off+4]))
	off += 4
	if n < 0 || off+n > len(buf) {
		return nil, off, io.ErrUnexpectedEOF
	}
	out := make([]byte, n)
	copy(out, buf[off:off+n])
	return out, off + n, nil
}

func parseStatus(resp []byte) (uint32, string) {
	if len(resp) < 4 {
		return fxFailure, "truncated status"
	}
	code := binary.BigEndian.Uint32(resp[:4])
	msgB, _, err := readBytes(resp, 4)
	if err != nil {
		return code, ""
	}
	return code, string(msgB)
}

func parseStatusErr(resp []byte, isDirDelete bool) error {
	code, msg := parseStatus(resp)
	if code == fxOK {
		return nil
	}
	if isDirDelete && (code == fxFailure || strings.Contains(strings.ToLower(msg), "not empty")) {
		return fmt.Errorf("%w: %s", ErrNotEmptyDir, msg)
	}
	if msg == "" {
		return fmt.Errorf("ssh: sftp status error code %d", code)
	}
	return fmt.Errorf("ssh: sftp %s (code %d)", msg, code)
}

// IsSafeEntryName 校验单个文件/目录名是否安全，严拒空串、.、..、/、\ 以及任何控制字符（放行合法双点文件名如 v1..2.tar.gz）。
func IsSafeEntryName(name string) bool {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return false
	}
	return !hasControlChar(name)
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// ValidateRemotePath 校验远端 SFTP 路径，严拒反斜杠、控制字符与任何 .. 穿越段。
func ValidateRemotePath(p string) error {
	if strings.Contains(p, `\`) || hasControlChar(p) {
		return fmt.Errorf("%w: %q", ErrUnsafePath, p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return fmt.Errorf("%w: %q", ErrUnsafePath, p)
		}
	}
	return nil
}

func parseNamePacket(resp []byte, dir string) ([]SFTPEntry, error) {
	if len(resp) < 4 {
		return nil, io.ErrUnexpectedEOF
	}
	rawCount := binary.BigEndian.Uint32(resp[:4])
	// 因为每条 SSH_FXP_NAME 至少占 12 字节，先验上界可阻断恶意超大 count 触发 OOM。
	if uint64(rawCount) > uint64((len(resp)-4)/12) {
		return nil, io.ErrUnexpectedEOF
	}
	count := int(rawCount)
	off := 4
	out := make([]SFTPEntry, 0, min(count, 1024))
	for i := 0; i < count; i++ {
		nameB, nextOff, err := readBytes(resp, off)
		if err != nil {
			return nil, err
		}
		_, nextOff, err = readBytes(resp, nextOff)
		if err != nil {
			return nil, err
		}
		size, mode, mtime, nextOff, err := readAttrs(resp, nextOff)
		if err != nil {
			return nil, err
		}
		off = nextOff
		name := string(nameB)
		if dir != "" {
			if name == "." || name == ".." {
				continue
			}
			if !IsSafeEntryName(name) {
				return nil, fmt.Errorf("%w: unsafe remote entry %q", ErrUnsafePath, name)
			}
			out = append(out, SFTPEntry{
				Name:    name,
				Path:    path.Join(dir, name),
				Size:    size,
				Mode:    mode,
				IsDir:   (mode & 0o170000) == 0o040000,
				ModTime: time.Unix(int64(mtime), 0),
			})
			continue
		}
		if err := ValidateRemotePath(name); err != nil {
			return nil, err
		}
		out = append(out, SFTPEntry{
			Name:    name,
			Path:    name,
			Size:    size,
			Mode:    mode,
			IsDir:   (mode & 0o170000) == 0o040000,
			ModTime: time.Unix(int64(mtime), 0),
		})
	}
	return out, nil
}

func readAttrs(buf []byte, off int) (size uint64, mode, mtime uint32, next int, err error) {
	if off+4 > len(buf) {
		return 0, 0, 0, off, io.ErrUnexpectedEOF
	}
	flags := binary.BigEndian.Uint32(buf[off : off+4])
	off += 4
	if flags&attrSize != 0 {
		if off+8 > len(buf) {
			return 0, 0, 0, off, io.ErrUnexpectedEOF
		}
		size = binary.BigEndian.Uint64(buf[off : off+8])
		off += 8
	}
	if flags&attrUIDGID != 0 {
		if off+8 > len(buf) {
			return 0, 0, 0, off, io.ErrUnexpectedEOF
		}
		off += 8
	}
	if flags&attrPermissions != 0 {
		if off+4 > len(buf) {
			return 0, 0, 0, off, io.ErrUnexpectedEOF
		}
		mode = binary.BigEndian.Uint32(buf[off : off+4])
		off += 4
	}
	if flags&attrACModTime != 0 {
		if off+8 > len(buf) {
			return 0, 0, 0, off, io.ErrUnexpectedEOF
		}
		mtime = binary.BigEndian.Uint32(buf[off+4 : off+8])
		off += 8
	}
	if flags&attrExtended != 0 {
		if off+4 > len(buf) {
			return 0, 0, 0, off, io.ErrUnexpectedEOF
		}
		extCount := int(binary.BigEndian.Uint32(buf[off : off+4]))
		off += 4
		for i := 0; i < extCount; i++ {
			if _, off, err = readBytes(buf, off); err != nil {
				return 0, 0, 0, off, err
			}
			if _, off, err = readBytes(buf, off); err != nil {
				return 0, 0, 0, off, err
			}
		}
	}
	return size, mode, mtime, off, nil
}

func validateRawAbsPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%w: path is empty", ErrInvalidArgument)
	}
	if hasControlChar(trimmed) {
		return "", fmt.Errorf("%w: path contains control character", ErrUnsafePath)
	}
	if !filepath.IsAbs(trimmed) {
		return "", fmt.Errorf("%w: relative path rejected", ErrUnsafePath)
	}
	return filepath.Clean(trimmed), nil
}

func hasParentDotDot(raw string) bool {
	normalized := strings.ReplaceAll(raw, `\`, "/")
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func resolveRealOrAncestor(abs string) (string, bool) {
	cur := filepath.Clean(abs)
	var suffix []string
	for {
		if realPath, err := filepath.EvalSymlinks(cur); err == nil {
			slices.Reverse(suffix)
			return filepath.Clean(filepath.Join(append([]string{realPath}, suffix...)...)), true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", false
		}
		base := filepath.Base(cur)
		if base == ".." {
			return "", false
		}
		suffix = append(suffix, base)
		cur = parent
	}
}

func isWithinDir(target, root string) bool {
	tClean := filepath.Clean(target)
	rClean := filepath.Clean(root)
	if filepath.Separator == '\\' {
		tClean = strings.ToLower(tClean)
		rClean = strings.ToLower(rClean)
	}
	rel, err := filepath.Rel(rClean, tClean)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func authPathKey(canonical string) string {
	clean := filepath.Clean(canonical)
	if filepath.Separator == '\\' {
		return strings.ToLower(clean)
	}
	return clean
}

func sanitizeLocalDownloadFilename(name string) string {
	cleaned := strings.TrimSpace(name)
	if filepath.Separator == '\\' {
		repl := strings.NewReplacer("<", "_", ">", "_", ":", "_", "\"", "_", "|", "_", "?", "_", "*", "_")
		cleaned = strings.TrimRight(repl.Replace(cleaned), ". ")
	}
	return cleaned
}

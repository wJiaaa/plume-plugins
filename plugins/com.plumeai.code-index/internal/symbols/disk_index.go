// disk_index.go 定义 v2 纯磁盘流式符号索引的紧凑二进制编解码与轻量元数据读写。
package symbols

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"time"
)

const (
	diskCacheVersion       = 2
	maxDiskSnapshotBytes   = 32 * 1024 * 1024
	maxDiskMetaBytes       = 256 * 1024
	maxDiskSnapshotEntries = 32

	recordTagFile   byte = 'F'
	recordTagSymbol byte = 'S'
)

var diskIndexMagic = [4]byte{'P', 'L', 'S', 'Y'}

type diskMeta struct {
	Version   int        `json:"version"`
	Root      string     `json:"root"`
	ExpiresAt time.Time  `json:"expiresAt"`
	Stats     IndexStats `json:"stats"`
}

// indexWriter 按顺序把文件头与符号记录流式写入紧凑二进制索引，写入全程不整表驻留内存。
type indexWriter struct {
	bw  *bufio.Writer
	hdr [10]byte
}

func newIndexWriter(w io.Writer) (*indexWriter, error) {
	iw := &indexWriter{
		bw: bufio.NewWriterSize(w, 64*1024),
	}
	copy(iw.hdr[:4], diskIndexMagic[:])
	binary.BigEndian.PutUint16(iw.hdr[4:6], diskCacheVersion)
	if _, err := iw.bw.Write(iw.hdr[:6]); err != nil {
		return nil, err
	}
	return iw, nil
}

func (iw *indexWriter) WriteFile(relFile, lang string) error {
	if len(relFile) > math.MaxUint16 {
		relFile = relFile[:math.MaxUint16]
	}
	if len(lang) > math.MaxUint8 {
		lang = lang[:math.MaxUint8]
	}
	iw.hdr[0] = recordTagFile
	binary.BigEndian.PutUint16(iw.hdr[1:3], uint16(len(relFile)))
	if _, err := iw.bw.Write(iw.hdr[:3]); err != nil {
		return err
	}
	if _, err := iw.bw.WriteString(relFile); err != nil {
		return err
	}
	if err := iw.bw.WriteByte(byte(len(lang))); err != nil {
		return err
	}
	_, err := iw.bw.WriteString(lang)
	return err
}

func (iw *indexWriter) WriteSymbol(line int, kind SymbolKind, name, container string) error {
	if line < 0 {
		line = 0
	}
	kindStr := string(kind)
	if len(kindStr) > math.MaxUint8 {
		kindStr = kindStr[:math.MaxUint8]
	}
	if len(name) > math.MaxUint16 {
		name = name[:math.MaxUint16]
	}
	if len(container) > math.MaxUint16 {
		container = container[:math.MaxUint16]
	}

	iw.hdr[0] = recordTagSymbol
	binary.BigEndian.PutUint32(iw.hdr[1:5], uint32(line))
	iw.hdr[5] = byte(len(kindStr))
	if _, err := iw.bw.Write(iw.hdr[:6]); err != nil {
		return err
	}
	if _, err := iw.bw.WriteString(kindStr); err != nil {
		return err
	}
	binary.BigEndian.PutUint16(iw.hdr[0:2], uint16(len(name)))
	if _, err := iw.bw.Write(iw.hdr[:2]); err != nil {
		return err
	}
	if _, err := iw.bw.WriteString(name); err != nil {
		return err
	}
	binary.BigEndian.PutUint16(iw.hdr[0:2], uint16(len(container)))
	if _, err := iw.bw.Write(iw.hdr[:2]); err != nil {
		return err
	}
	_, err := iw.bw.WriteString(container)
	return err
}

func (iw *indexWriter) Flush() error {
	return iw.bw.Flush()
}

// streamIndex 流式读取 v2 二进制索引；对不命中的文件与符号全程复用局部字节缓冲，避免整表解码与高频分配。
func streamIndex(
	r io.Reader,
	acceptFile func(fileBytes, langBytes []byte) bool,
	onSymbol func(fileBytes, langBytes []byte, line int, kindBytes, nameBytes, contBytes []byte) error,
) error {
	br := bufio.NewReaderSize(io.LimitReader(r, maxDiskSnapshotBytes+1), 32*1024)
	var hdr [6]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return fmt.Errorf("read index header: %w", err)
	}
	if hdr[0] != diskIndexMagic[0] || hdr[1] != diskIndexMagic[1] || hdr[2] != diskIndexMagic[2] || hdr[3] != diskIndexMagic[3] {
		return errors.New("invalid symbol index magic")
	}
	if ver := binary.BigEndian.Uint16(hdr[4:6]); ver != diskCacheVersion {
		return fmt.Errorf("unsupported symbol index version %d", ver)
	}

	fileBuf := make([]byte, 0, 256)
	langBuf := make([]byte, 0, 32)
	kindBuf := make([]byte, 0, 32)
	nameBuf := make([]byte, 0, 128)
	contBuf := make([]byte, 0, 128)
	fileAccepted := false

	for {
		tag, err := br.ReadByte()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		switch tag {
		case recordTagFile:
			var lenBuf [2]byte
			if _, err := io.ReadFull(br, lenBuf[:]); err != nil {
				return err
			}
			fileBuf, err = readExactReuse(br, fileBuf, int(binary.BigEndian.Uint16(lenBuf[:])))
			if err != nil {
				return err
			}
			langLen, err := br.ReadByte()
			if err != nil {
				return err
			}
			langBuf, err = readExactReuse(br, langBuf, int(langLen))
			if err != nil {
				return err
			}
			fileAccepted = acceptFile == nil || acceptFile(fileBuf, langBuf)
		case recordTagSymbol:
			var metaBuf [5]byte
			if _, err := io.ReadFull(br, metaBuf[:]); err != nil {
				return err
			}
			line := int(binary.BigEndian.Uint32(metaBuf[0:4]))
			kindLen := int(metaBuf[4])
			kindBuf, err = readExactReuse(br, kindBuf, kindLen)
			if err != nil {
				return err
			}
			var lenBuf [2]byte
			if _, err := io.ReadFull(br, lenBuf[:]); err != nil {
				return err
			}
			nameBuf, err = readExactReuse(br, nameBuf, int(binary.BigEndian.Uint16(lenBuf[:])))
			if err != nil {
				return err
			}
			if _, err := io.ReadFull(br, lenBuf[:]); err != nil {
				return err
			}
			contBuf, err = readExactReuse(br, contBuf, int(binary.BigEndian.Uint16(lenBuf[:])))
			if err != nil {
				return err
			}
			if !fileAccepted {
				continue
			}
			if err := onSymbol(fileBuf, langBuf, line, kindBuf, nameBuf, contBuf); err != nil {
				return err
			}
		default:
			return fmt.Errorf("corrupt symbol index record tag 0x%x", tag)
		}
	}
}

func readExactReuse(r io.Reader, buf []byte, n int) ([]byte, error) {
	if cap(buf) < n {
		buf = make([]byte, n)
	} else {
		buf = buf[:n]
	}
	if n == 0 {
		return buf, nil
	}
	_, err := io.ReadFull(r, buf)
	return buf, err
}

func writeDiskMetaAtomic(metaPath string, meta diskMeta) error {
	dir := filepath.Dir(metaPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".meta-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName) // 失败路径尽力清理临时元数据文件。
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	enc := json.NewEncoder(tmp)
	if err := enc.Encode(meta); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, metaPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func readDiskMeta(metaPath, key string, now time.Time) (diskMeta, bool) {
	f, err := os.Open(metaPath)
	if err != nil {
		return diskMeta{}, false
	}
	defer func() { _ = f.Close() }() // 只读元数据文件关闭失败不影响已解码结果。
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxDiskMetaBytes {
		return diskMeta{}, false
	}
	var meta diskMeta
	if err := json.NewDecoder(io.LimitReader(f, maxDiskMetaBytes)).Decode(&meta); err != nil {
		return diskMeta{}, false
	}
	if meta.Version != diskCacheVersion || meta.Root != key || !now.Before(meta.ExpiresAt) {
		return diskMeta{}, false
	}
	return meta, true
}

// frame.go 实现 LSP Content-Length 帧的安全编解码，强制约束单行头上限（16KiB）、
// 最大头行数（64 行无空行终止即报错）与单帧最大体积（32MiB）。
package transport

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const (
	maxRPCMessageBytes    = 32 * 1024 * 1024
	maxRPCHeaderLines     = 64
	maxRPCHeaderLineBytes = 16 * 1024
)

// ReadMessage 从缓冲流中读取一条完整的 LSP Content-Length 帧载荷（完整兼容分包、粘包、单行上限与超大帧防护）。
func ReadMessage(r *bufio.Reader) ([]byte, error) {
	contentLength := -1
	sawHeader := false
	terminated := false
	for i := 0; i < maxRPCHeaderLines; i++ {
		line, err := readHeaderLine(r, maxRPCHeaderLineBytes)
		if err != nil {
			if errors.Is(err, io.EOF) && !sawHeader && len(line) == 0 {
				return nil, io.EOF
			}
			if errors.Is(err, io.EOF) {
				return nil, io.ErrUnexpectedEOF
			}
			return nil, fmt.Errorf("read lsp header: %w", err)
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			if !sawHeader {
				continue
			}
			terminated = true
			break
		}
		sawHeader = true
		colon := strings.IndexByte(trimmed, ':')
		if colon <= 0 {
			return nil, fmt.Errorf("malformed lsp header line %q", trimmed)
		}
		key := strings.ToLower(strings.TrimSpace(trimmed[:colon]))
		val := strings.TrimSpace(trimmed[colon+1:])
		if key == "content-length" {
			n, convErr := strconv.Atoi(val)
			if convErr != nil || n < 0 {
				return nil, fmt.Errorf("invalid Content-Length %q", val)
			}
			contentLength = n
		}
	}
	if !terminated {
		return nil, fmt.Errorf("lsp header exceeds max %d lines without empty terminator", maxRPCHeaderLines)
	}
	if contentLength < 0 {
		return nil, errors.New("missing Content-Length header")
	}
	if contentLength > maxRPCMessageBytes {
		return nil, fmt.Errorf("lsp frame size %d exceeds max %d", contentLength, maxRPCMessageBytes)
	}
	payload := make([]byte, contentLength)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, fmt.Errorf("read lsp body (%d bytes): %w", contentLength, err)
	}
	return payload, nil
}

// readHeaderLine 以严格字节上限读取单行 header（含结尾 '\n'），防止无换行的超大垃圾流耗尽内存。
func readHeaderLine(r *bufio.Reader, maxBytes int) (string, error) {
	var buf bytes.Buffer
	for {
		frag, err := r.ReadSlice('\n')
		if buf.Len()+len(frag) > maxBytes {
			return "", fmt.Errorf("lsp header line exceeds max %d bytes", maxBytes)
		}
		if len(frag) > 0 {
			buf.Write(frag)
		}
		if err == nil {
			return buf.String(), nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return buf.String(), err
	}
}

// WriteMessage 将单个 JSON 载荷封装为标准 Content-Length 帧写入目标输出流。
func WriteMessage(w io.Writer, payload []byte) error {
	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(payload))
	if _, err := io.WriteString(w, header); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

// mcp_stdio_bridge.go 实现纯 Go MCP Stdio-to-HTTP 回环桥接器：
// 严格限制目标端点为 127.0.0.1 / [::1] 明文 HTTP，显式禁代理、禁重定向，仅转发 JSON 与 HTTP 202 + Mcp-Session-Id，
// 拒绝原样透传 SSE 行，并在 stdin EOF、上下文取消或 stdout 写失败时立即中止全部在途请求。
package enginekit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// EnvMCPBridgeURL 为传入本机 Plume mcpbridge 回环端点的环境变量名。
	EnvMCPBridgeURL = "PLUME_MCP_BRIDGE_URL"
	// EnvMCPBridgeToken 为传入本机 Plume mcpbridge Bearer 认证令牌的环境变量名。
	EnvMCPBridgeToken = "PLUME_MCP_BRIDGE_TOKEN"
	// MCPStdioBridgeFlag 为直跑插件二进制拉起自托管 MCP Stdio 桥时约定的子命令标志。
	MCPStdioBridgeFlag = "--plume-mcp-stdio-bridge"

	mcpHeaderSessionID        = "Mcp-Session-Id"
	mcpBridgeMaxFrameBytes    = 4 * 1024 * 1024
	mcpBridgeMaxResponseBytes = 16 * 1024 * 1024
	mcpBridgeMaxInFlight      = 32

	mcpRPCCodeBridgeHTTP = -32000
	mcpRPCCodeInternal   = -32603
)

type mcpStdioBridgeConfig struct {
	URL              string
	Token            string
	MaxFrameBytes    int
	MaxResponseBytes int
	MaxInFlight      int
}

type mcpStdioBridge struct {
	targetURL    string
	token        string
	maxRespBytes int
	client       *http.Client
	stdout       io.Writer
	cancel       context.CancelFunc

	sessionMu sync.RWMutex
	sessionID string

	writeMu  sync.Mutex
	writeErr error
}

// RunMCPStdioBridge 从 PLUME_MCP_BRIDGE_URL 与 PLUME_MCP_BRIDGE_TOKEN 读取本机回环 MCP 端点，
// 将 stdin 上的 NDJSON JSON-RPC 2.0 帧转发至宿主 mcpbridge 并把合法 JSON 响应写回 stdout。
func RunMCPStdioBridge(ctx context.Context, stdin io.Reader, stdout io.Writer) error {
	return runMCPStdioBridgeWithConfig(ctx, mcpStdioBridgeConfig{
		URL:   os.Getenv(EnvMCPBridgeURL),
		Token: os.Getenv(EnvMCPBridgeToken),
	}, stdin, stdout)
}

func runMCPStdioBridgeWithConfig(ctx context.Context, cfg mcpStdioBridgeConfig, stdin io.Reader, stdout io.Writer) error {
	if stdin == nil || stdout == nil {
		return errors.New("enginekit: RunMCPStdioBridge requires non-nil stdin and stdout")
	}
	validatedURL, err := validateMCPBridgeURL(cfg.URL)
	if err != nil {
		return err
	}
	token := strings.TrimSpace(cfg.Token)
	if strings.ContainsAny(token, "\r\n\x00") {
		return errors.New("enginekit: PLUME_MCP_BRIDGE_TOKEN contains invalid control character")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	maxFrame := cfg.MaxFrameBytes
	if maxFrame <= 0 {
		maxFrame = mcpBridgeMaxFrameBytes
	}
	maxResp := cfg.MaxResponseBytes
	if maxResp <= 0 {
		maxResp = mcpBridgeMaxResponseBytes
	}
	maxInFlight := cfg.MaxInFlight
	if maxInFlight <= 0 {
		maxInFlight = mcpBridgeMaxInFlight
	}

	// 显式禁用代理（Proxy: nil）与重定向，确保流量绝不绕出本机回环或被 3xx 劫持至其他地址。
	transport := &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConnsPerHost: maxInFlight,
		IdleConnTimeout:     30 * time.Second,
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	bridgeCtx, bridgeCancel := context.WithCancel(ctx)
	defer bridgeCancel()

	bridge := &mcpStdioBridge{
		targetURL:    validatedURL.String(),
		token:        token,
		maxRespBytes: maxResp,
		client:       client,
		stdout:       stdout,
		cancel:       bridgeCancel,
	}

	type lineEvent struct {
		line []byte
		err  error
	}
	lineCh := make(chan lineEvent, 1)
	go func() {
		br := bufio.NewReaderSize(stdin, 64*1024)
		for {
			line, rerr := readBoundedNDJSONLine(br, maxFrame)
			ev := lineEvent{line: line, err: rerr}
			select {
			case lineCh <- ev:
			case <-bridgeCtx.Done():
				return
			}
			if rerr != nil {
				return
			}
		}
	}()

	sem := make(chan struct{}, maxInFlight)
	var wg sync.WaitGroup

	finish := func(readErr error) error {
		bridgeCancel()
		wg.Wait()
		if werr := bridge.firstWriteErr(); werr != nil {
			return werr
		}
		if readErr != nil {
			return readErr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return nil
	}

	for {
		select {
		case <-bridgeCtx.Done():
			return finish(nil)
		case ev := <-lineCh:
			if ev.err != nil {
				if errors.Is(ev.err, io.EOF) {
					return finish(nil)
				}
				return finish(ev.err)
			}
			trimmed := bytes.TrimSpace(ev.line)
			if len(trimmed) == 0 {
				continue
			}
			select {
			case sem <- struct{}{}:
			case <-bridgeCtx.Done():
				return finish(nil)
			}
			wg.Add(1)
			go func(payload []byte) {
				defer wg.Done()
				defer func() { <-sem }()
				bridge.forwardFrame(bridgeCtx, payload)
			}(trimmed)
		}
	}
}

// validateMCPBridgeURL 严格校验回环桥接地址：仅允许明文 http://127.0.0.1:<port>/... 或 http://[::1]:<port>/...。
func validateMCPBridgeURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("enginekit: PLUME_MCP_BRIDGE_URL is required")
	}
	if strings.ContainsAny(trimmed, "\r\n\x00") {
		return nil, errors.New("enginekit: PLUME_MCP_BRIDGE_URL contains invalid control character")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("enginekit: invalid PLUME_MCP_BRIDGE_URL: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "http") {
		return nil, fmt.Errorf("enginekit: PLUME_MCP_BRIDGE_URL scheme must be http (got %q)", u.Scheme)
	}
	if u.User != nil {
		return nil, errors.New("enginekit: PLUME_MCP_BRIDGE_URL must not contain userinfo")
	}
	if u.Fragment != "" {
		return nil, errors.New("enginekit: PLUME_MCP_BRIDGE_URL must not contain fragment")
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		return nil, fmt.Errorf("enginekit: PLUME_MCP_BRIDGE_URL must include explicit loopback host and port: %w", err)
	}
	if host != "127.0.0.1" && host != "::1" {
		return nil, fmt.Errorf("enginekit: PLUME_MCP_BRIDGE_URL host %q must be literal 127.0.0.1 or ::1", host)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("enginekit: PLUME_MCP_BRIDGE_URL has invalid port %q", portStr)
	}
	if u.Path == "" || !strings.HasPrefix(u.Path, "/") {
		return nil, errors.New("enginekit: PLUME_MCP_BRIDGE_URL requires a non-empty path starting with '/'")
	}
	return u, nil
}

func (b *mcpStdioBridge) forwardFrame(ctx context.Context, payload []byte) {
	reqID, hasID := extractJSONRPCID(payload)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.targetURL, bytes.NewReader(payload))
	if err != nil {
		if hasID && ctx.Err() == nil {
			b.writeRPCError(reqID, mcpRPCCodeInternal, "failed to construct MCP bridge request")
		}
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if b.token != "" {
		req.Header.Set("Authorization", "Bearer "+b.token)
	}
	if sid := b.currentSessionID(); sid != "" {
		req.Header.Set(mcpHeaderSessionID, sid)
	}

	resp, err := b.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		if hasID {
			b.writeRPCError(reqID, mcpRPCCodeBridgeHTTP, "MCP bridge HTTP transport error: "+err.Error())
		}
		return
	}
	defer resp.Body.Close()

	if sid := strings.TrimSpace(resp.Header.Get(mcpHeaderSessionID)); sid != "" {
		b.setSessionID(sid)
	}

	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
		// HTTP 202 / 204 表示单向通知已被接收，不向 stdout 写回任何帧。
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(b.maxRespBytes)+1))
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		if hasID {
			b.writeRPCError(reqID, mcpRPCCodeBridgeHTTP, "failed to read MCP bridge response")
		}
		return
	}
	if len(body) > b.maxRespBytes {
		if hasID {
			b.writeRPCError(reqID, mcpRPCCodeInternal, "MCP bridge response exceeded size limit")
		}
		return
	}

	isJSON := isJSONContentType(resp.Header.Get("Content-Type"))
	if resp.StatusCode == http.StatusOK {
		if !isJSON {
			// 严禁把 SSE（text/event-stream）或其他非 JSON 内容原样吐到 stdout。
			if hasID {
				b.writeRPCError(reqID, mcpRPCCodeInternal, "unsupported non-JSON response from MCP bridge")
			}
			return
		}
		trimmed := bytes.TrimSpace(body)
		if len(trimmed) == 0 {
			return
		}
		var compacted bytes.Buffer
		if err := json.Compact(&compacted, trimmed); err != nil {
			if hasID {
				b.writeRPCError(reqID, mcpRPCCodeInternal, "malformed JSON response from MCP bridge")
			}
			return
		}
		b.writeLine(compacted.Bytes())
		return
	}

	// 非 200/202 响应：若服务端返回了标准 JSON-RPC 2.0 错误体则压缩透传，否则在原请求有 id 时合成标准错误响应。
	if isJSON {
		if compacted, ok := compactIfJSONRPCEnvelope(body); ok {
			b.writeLine(compacted)
			return
		}
	}
	if hasID && ctx.Err() == nil {
		b.writeRPCError(reqID, mcpRPCCodeBridgeHTTP, fmt.Sprintf("MCP bridge returned HTTP %d", resp.StatusCode))
	}
}

func (b *mcpStdioBridge) currentSessionID() string {
	b.sessionMu.RLock()
	sid := b.sessionID
	b.sessionMu.RUnlock()
	return sid
}

func (b *mcpStdioBridge) setSessionID(sid string) {
	b.sessionMu.Lock()
	b.sessionID = sid
	b.sessionMu.Unlock()
}

func (b *mcpStdioBridge) writeRPCError(id json.RawMessage, code int, msg string) {
	frame, err := json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}{
		JSONRPC: "2.0",
		ID:      id,
		Error: struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}{Code: code, Message: msg},
	})
	if err != nil {
		return
	}
	b.writeLine(frame)
}

func (b *mcpStdioBridge) writeLine(line []byte) {
	buf := make([]byte, len(line)+1)
	copy(buf, line)
	buf[len(line)] = '\n'

	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	if b.writeErr != nil {
		return
	}
	if _, err := b.stdout.Write(buf); err != nil {
		b.writeErr = err
		// stdout 写入失败后立即取消全部在途 HTTP 请求并退出。
		b.cancel()
	}
}

func (b *mcpStdioBridge) firstWriteErr() error {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	return b.writeErr
}

func readBoundedNDJSONLine(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(buf)+len(frag) > maxBytes+1 {
			return nil, fmt.Errorf("enginekit: MCP stdio frame exceeds limit %d bytes", maxBytes)
		}
		buf = append(buf, frag...)
		if err == nil {
			break
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			if len(buf) == 0 {
				return nil, io.EOF
			}
			break
		}
		return nil, err
	}
	buf = bytes.TrimSuffix(buf, []byte{'\n'})
	buf = bytes.TrimSuffix(buf, []byte{'\r'})
	if len(buf) > maxBytes {
		return nil, fmt.Errorf("enginekit: MCP stdio frame exceeds limit %d bytes", maxBytes)
	}
	return buf, nil
}

func extractJSONRPCID(raw []byte) (json.RawMessage, bool) {
	var env struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(raw, &env) != nil {
		return nil, false
	}
	trimmed := bytes.TrimSpace(env.ID)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false
	}
	return trimmed, true
}

func isJSONContentType(header string) bool {
	if strings.TrimSpace(header) == "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(header)
	if err != nil {
		return false
	}
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	return mt == "application/json" || strings.HasSuffix(mt, "+json")
}

func compactIfJSONRPCEnvelope(raw []byte) ([]byte, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}
	var env struct {
		JSONRPC string `json:"jsonrpc"`
	}
	if json.Unmarshal(trimmed, &env) != nil || env.JSONRPC != "2.0" {
		return nil, false
	}
	var out bytes.Buffer
	if json.Compact(&out, trimmed) != nil {
		return nil, false
	}
	return out.Bytes(), true
}

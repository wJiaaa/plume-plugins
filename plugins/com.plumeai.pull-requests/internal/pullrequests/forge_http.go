// forge_http.go 提供外置插件直连标准库安全 HTTP 底座（禁重定向、零共享 Cookie、TLS 1.2+ 与有界读取）、
// URL 规范化、Unified Diff 解析与四大代码托管平台客户端工厂。
package pullrequests

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	// DefaultAPITimeout 为常规平台 API 请求超时上限（30 秒）。
	DefaultAPITimeout = 30 * time.Second
	// DiffAPITimeout 为拉取大 Diff 的请求超时上限（60 秒）。
	DiffAPITimeout = 60 * time.Second

	// MaxJSONBytes 为单个 JSON 响应体读取硬上限（8 MiB）。
	MaxJSONBytes int64 = 8 * 1024 * 1024
	// MaxDiffBytes 为单个 Diff 响应体读取硬上限（24 MiB）。
	MaxDiffBytes int64 = 24 * 1024 * 1024

	// MaxDiffFiles 为单次 PR Diff 最多展示的变更文件数。
	MaxDiffFiles = 300
	// MaxDiffLinesPerFile 为单个变更文件 Diff 最多保留的行数。
	MaxDiffLinesPerFile = 4000
)

var (
	directTransportOnce sync.Once
	directTransport     http.RoundTripper
)

type schemeGuardTransport struct {
	base http.RoundTripper
}

func (t *schemeGuardTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, errors.New("missing http request url")
	}
	scheme := strings.ToLower(strings.TrimSpace(req.URL.Scheme))
	if scheme != "https" && scheme != "http" {
		return nil, fmt.Errorf("disallowed url scheme %q", req.URL.Scheme)
	}
	if strings.TrimSpace(req.URL.Hostname()) == "" {
		return nil, errors.New("http request url missing host")
	}
	return t.base.RoundTrip(req)
}

var alibabaCloudMetadataIP = netip.AddrFrom4([4]byte{100, 100, 100, 200})

// validateForgeDialIP 放行公网、企业自建 RFC1918 私网与显式回环地址，
// 同时阻断云实例元数据、链路本地（169.254.0.0/16、fe80::/10）、未指定（0.0.0.0/8、::）及多播地址。
func validateForgeDialIP(addr netip.Addr) error {
	if !addr.IsValid() || addr.Zone() != "" {
		return ErrUnsafeTargetBlocked
	}
	u := addr.Unmap()
	if u.IsUnspecified() || u.IsLinkLocalUnicast() || u.IsLinkLocalMulticast() || u.IsMulticast() {
		return ErrUnsafeTargetBlocked
	}
	if u.Is4() && u.As4()[0] == 0 {
		return ErrUnsafeTargetBlocked
	}
	if u == alibabaCloudMetadataIP {
		return ErrUnsafeTargetBlocked
	}
	return nil
}

func safeForgeDialContext(ctx context.Context, dialer *net.Dialer, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	host = strings.TrimSpace(host)
	if host == "" {
		return nil, ErrInvalidBaseURL
	}
	if strings.Contains(host, "%") {
		return nil, ErrUnsafeTargetBlocked
	}
	// 因为企业内网自建实例需要放行 RFC1918 私网段，同时必须防御 DNS Rebinding 探测云实例元数据与链路本地地址，
	// 所以在拨号阶段先解析并逐 IP 复检，再按通过校验的字面 IP 直连。
	if ip, perr := netip.ParseAddr(host); perr == nil {
		if verr := validateForgeDialIP(ip); verr != nil {
			return nil, verr
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
	}
	addrs, lerr := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if lerr != nil {
		return nil, lerr
	}
	if len(addrs) == 0 {
		return nil, &net.DNSError{Err: "no such host", Name: host}
	}
	for _, ip := range addrs {
		if verr := validateForgeDialIP(ip); verr != nil {
			return nil, verr
		}
	}
	var lastErr error
	for _, ip := range addrs {
		conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if derr == nil {
			return conn, nil
		}
		lastErr = derr
	}
	return nil, lastErr
}

func sharedDirectTransport() http.RoundTripper {
	directTransportOnce.Do(func() {
		dialer := &net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}
		base := &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return safeForgeDialContext(ctx, dialer, network, addr)
			},
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          32,
			MaxIdleConnsPerHost:   8,
			IdleConnTimeout:       60 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
			TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		}
		directTransport = &schemeGuardTransport{base: base}
	})
	return directTransport
}

// NewForgeClient 根据账号所属平台构造对应的安全网络客户端。
func NewForgeClient(opts ClientOptions) (ForgeClient, error) {
	base, err := NormalizeBaseURL(opts.Account.Platform, opts.Account.BaseURL)
	if err != nil {
		return nil, err
	}
	opts.Account.BaseURL = base
	switch opts.Account.Platform {
	case PlatformGitHub:
		return newGitHubClient(opts), nil
	case PlatformGitLab:
		return newGitLabClient(opts), nil
	case PlatformGitee:
		return newGiteeClient(opts), nil
	case PlatformGitea:
		return newGiteaClient(opts), nil
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedPlatform, opts.Account.Platform)
	}
}

type safeHTTP struct {
	apiClient  *http.Client
	diffClient *http.Client
	token      string
	userAgent  string
}

func newSafeHTTP(token string, _ *pluginsdk.Host, customRT http.RoundTripper) *safeHTTP {
	rt := customRT
	if rt == nil {
		rt = sharedDirectTransport()
	}
	noRedirect := func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &safeHTTP{
		apiClient: &http.Client{
			Transport:     rt,
			Timeout:       DefaultAPITimeout,
			CheckRedirect: noRedirect,
			Jar:           nil, // 严禁携带任何共享 Cookie。
		},
		diffClient: &http.Client{
			Transport:     rt,
			Timeout:       DiffAPITimeout,
			CheckRedirect: noRedirect,
			Jar:           nil,
		},
		token:     token,
		userAgent: "Plume-PullRequests/1.0",
	}
}

func (h *safeHTTP) doBytes(
	ctx context.Context,
	method, rawURL string,
	headers map[string]string,
	body any,
	isDiff bool,
) ([]byte, http.Header, int, error) {
	var bodyReader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, nil, 0, err
		}
		bodyReader = bytes.NewReader(raw)
	}
	client := h.apiClient
	limit := MaxJSONBytes
	timeout := DefaultAPITimeout
	if isDiff {
		client = h.diffClient
		limit = MaxDiffBytes
		timeout = DiffAPITimeout
	}
	reqCtx, cancel := ensureTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, method, rawURL, bodyReader)
	if err != nil {
		return nil, nil, 0, h.sanitizeErr(err)
	}
	req.Header.Set("User-Agent", h.userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, 0, h.sanitizeErr(err)
	}
	defer func() {
		_ = resp.Body.Close() // 响应体消费完毕后关闭，无需向上传播关闭错。
	}()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, resp.Header, resp.StatusCode, fmt.Errorf("%w (HTTP %d)", ErrRedirectBlocked, resp.StatusCode)
	}

	data, err := readAllLimited(resp.Body, limit)
	if err != nil {
		return nil, resp.Header, resp.StatusCode, h.sanitizeErr(err)
	}

	if resp.StatusCode == http.StatusUnauthorized {
		return nil, resp.Header, resp.StatusCode, fmt.Errorf("%w: HTTP 401", ErrUnauthorized)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := extractAPIErrorMessage(data)
		if msg != "" {
			return nil, resp.Header, resp.StatusCode, fmt.Errorf("HTTP %d: %s", resp.StatusCode, h.sanitizeString(msg))
		}
		return nil, resp.Header, resp.StatusCode, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return data, resp.Header, resp.StatusCode, nil
}

func (h *safeHTTP) doJSON(
	ctx context.Context,
	method, rawURL string,
	headers map[string]string,
	body any,
	dst any,
) (http.Header, error) {
	data, hdr, _, err := h.doBytes(ctx, method, rawURL, headers, body, false)
	if err != nil {
		return hdr, err
	}
	if dst == nil || len(bytes.TrimSpace(data)) == 0 {
		return hdr, nil
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return hdr, fmt.Errorf("decode forge response: %s", h.sanitizeString(err.Error()))
	}
	return hdr, nil
}

func readAllLimited(r io.Reader, maxBytes int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%w (%d bytes)", ErrResponseTooLarge, maxBytes)
	}
	return data, nil
}

func (h *safeHTTP) sanitizeString(s string) string {
	return RedactText(s, h.token)
}

func (h *safeHTTP) sanitizeErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrRedirectBlocked) || errors.Is(err, ErrResponseTooLarge) ||
		errors.Is(err, ErrUnauthorized) || errors.Is(err, ErrUnsafeTargetBlocked) || errors.Is(err, ErrInvalidBaseURL) {
		return err
	}
	if isCanceledError(err) {
		return context.Canceled
	}
	if isDeadlineError(err) {
		return fmt.Errorf("%w: %w", ErrRequestTimeout, context.DeadlineExceeded)
	}
	// 解包标准库 *url.Error，避免将含内网实例完整路径与查询参数的原始 URL 直接暴露到 UI 报错框。
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.Err != nil {
		inner := strings.TrimSpace(h.sanitizeString(uerr.Err.Error()))
		if inner != "" {
			if parsed, perr := url.Parse(uerr.URL); perr == nil && strings.TrimSpace(parsed.Host) != "" {
				return fmt.Errorf("%s: %s", parsed.Host, inner)
			}
			return errors.New(inner)
		}
	}
	return errors.New(h.sanitizeString(err.Error()))
}

// runBoundedConcurrent 以有界并发度执行 [0, n) 任务；任一任务返回错误时取消兄弟任务并等待全部协程退出。
func runBoundedConcurrent(ctx context.Context, limit, n int, fn func(context.Context, int) error) error {
	if n <= 0 {
		return nil
	}
	if limit <= 0 || limit > n {
		limit = n
	}
	subCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		firstErr error
		sem      = make(chan struct{}, limit)
	)
loop:
	for i := 0; i < n; i++ {
		if subCtx.Err() != nil {
			break
		}
		select {
		case sem <- struct{}{}:
		case <-subCtx.Done():
			break loop
		}
		if subCtx.Err() != nil {
			<-sem
			break
		}
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if err := fn(subCtx, idx); err != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				errMu.Unlock()
				cancel()
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	return ctx.Err()
}

func extractAPIErrorMessage(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	var obj map[string]any
	if json.Unmarshal(data, &obj) == nil {
		for _, k := range []string{"message", "error_description", "error"} {
			if s, ok := obj[k].(string); ok && strings.TrimSpace(s) != "" {
				return clipStringRunes(strings.TrimSpace(s), 240)
			}
		}
	}
	return clipStringRunes(strings.TrimSpace(string(data)), 200)
}

func ensureTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) < d {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, d)
}

func clipStringRunes(s string, maxRunes int) string {
	cut, truncated := TruncateUTF8Runes(s, maxRunes)
	if !truncated {
		return s
	}
	return cut + "…"
}

// NormalizeBaseURL 校验并规范化平台实例基础地址（保留实例子路径、去除尾斜杠、仅允许 http/https 且阻断链路本地/云元数据字面地址）。
func NormalizeBaseURL(platform Platform, raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		s = MetaFor(platform).DefaultBaseURL
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidBaseURL, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", ErrInvalidBaseURL
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" || strings.TrimSpace(u.Host) == "" {
		return "", ErrInvalidBaseURL
	}
	if strings.Contains(host, "%") {
		return "", ErrUnsafeTargetBlocked
	}
	if ip, perr := netip.ParseAddr(host); perr == nil {
		if verr := validateForgeDialIP(ip); verr != nil {
			return "", verr
		}
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	u.Path = strings.TrimRight(u.Path, "/")
	return strings.TrimRight(u.String(), "/"), nil
}

func parseTimeFlexible(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05-0700",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// isValidRepoSegment 校验单级仓库/组织路径段，阻断 "." / ".." 穿越段、控制字符与 URL 元字符注入。
func isValidRepoSegment(seg string) bool {
	if seg == "" || seg == "." || seg == ".." {
		return false
	}
	for _, r := range seg {
		if r <= 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return false
		}
		switch r {
		case '/', '\\', '?', '#', '%':
			return false
		}
	}
	return true
}

func splitTwoPartRepo(full string) (owner, repo string, ok bool) {
	parts := strings.Split(strings.Trim(strings.TrimSpace(full), "/"), "/")
	if len(parts) != 2 || !isValidRepoSegment(parts[0]) || !isValidRepoSegment(parts[1]) {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func cleanMultiSegmentRepoPath(full string) (string, bool) {
	trimmed := strings.Trim(strings.TrimSpace(full), "/")
	if trimmed == "" {
		return "", false
	}
	parts := strings.Split(trimmed, "/")
	if len(parts) < 2 {
		return "", false
	}
	for _, seg := range parts {
		if !isValidRepoSegment(seg) {
			return "", false
		}
	}
	return strings.Join(parts, "/"), true
}

func mapSimpleCheckState(state string) CheckState {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "success", "passed":
		return CheckSuccess
	case "failure", "failed", "error", "canceled", "cancelled":
		return CheckFailure
	case "pending", "running", "created", "waiting_for_resource", "preparing":
		return CheckPending
	default:
		return CheckNone
	}
}

func aggregateCheckState(items []CheckItem) CheckState {
	if len(items) == 0 {
		return CheckNone
	}
	hasPending := false
	for _, it := range items {
		if it.Conclusion == CheckFailure {
			return CheckFailure
		}
		if it.Conclusion == CheckPending {
			hasPending = true
		}
	}
	if hasPending {
		return CheckPending
	}
	return CheckSuccess
}

func statusByteFromWord(word string) byte {
	switch strings.ToLower(strings.TrimSpace(word)) {
	case "added", "new":
		return 'A'
	case "removed", "deleted":
		return 'D'
	case "renamed":
		return 'R'
	default:
		return 'M'
	}
}

func statusWordFromByte(b byte) string {
	switch b {
	case 'A':
		return "added"
	case 'D':
		return "deleted"
	case 'R':
		return "renamed"
	default:
		return "modified"
	}
}

// ParseUnifiedDiff 解析完整 unified diff 文本，并按 300 文件 × 4000 行/文件硬限截断。
func ParseUnifiedDiff(raw string) PRDiff {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(raw, "\n")

	var (
		allFiles []DiffFile
		cur      *DiffFile
		patchBuf []string
		lineCnt  int
	)
	flush := func() {
		if cur == nil {
			return
		}
		cur.Patch = strings.Join(patchBuf, "\n")
		allFiles = append(allFiles, *cur)
		cur = nil
		patchBuf = nil
		lineCnt = 0
	}

	for _, line := range lines {
		if strings.HasPrefix(line, "diff --git ") {
			flush()
			oldP, newP := parseDiffGitHeaderPaths(line)
			cur = &DiffFile{Path: newP, OldPath: oldP, Status: 'M'}
			continue
		}
		if cur == nil {
			continue
		}
		switch {
		case strings.HasPrefix(line, "new file mode "):
			cur.Status = 'A'
		case strings.HasPrefix(line, "deleted file mode "):
			cur.Status = 'D'
		case strings.HasPrefix(line, "rename from "):
			cur.Status = 'R'
			cur.OldPath = strings.TrimSpace(strings.TrimPrefix(line, "rename from "))
		case strings.HasPrefix(line, "rename to "):
			cur.Status = 'R'
			cur.Path = strings.TrimSpace(strings.TrimPrefix(line, "rename to "))
		case strings.HasPrefix(line, "Binary files ") || strings.HasPrefix(line, "GIT binary patch"):
			cur.Binary = true
		case strings.HasPrefix(line, "--- "):
			if cur.OldPath == "" {
				cur.OldPath = cleanPatchHeaderPath(strings.TrimPrefix(line, "--- "))
			}
		case strings.HasPrefix(line, "+++ "):
			if p := cleanPatchHeaderPath(strings.TrimPrefix(line, "+++ ")); p != "" && p != "/dev/null" {
				cur.Path = p
			}
		default:
			if strings.HasPrefix(line, "@@") || len(patchBuf) > 0 {
				if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
					cur.Added++
				} else if strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---") {
					cur.Removed++
				}
				if lineCnt < MaxDiffLinesPerFile {
					patchBuf = append(patchBuf, line)
					lineCnt++
				} else {
					cur.TruncatedLines = true
				}
			}
		}
	}
	flush()
	return CapPRDiff(allFiles)
}

// CapPRDiff 对按文件列表返回的平台 Diff 强制施加 300 文件 × 4000 行/文件硬上限。
func CapPRDiff(files []DiffFile) PRDiff {
	total := len(files)
	truncatedFiles := false
	if len(files) > MaxDiffFiles {
		files = files[:MaxDiffFiles]
		truncatedFiles = true
	}
	out := make([]DiffFile, len(files))
	for i, f := range files {
		if f.Status == 0 {
			f.Status = 'M'
		}
		if f.Path == "" {
			f.Path = f.OldPath
		}
		f.Patch, f.TruncatedLines = capPatchLines(f.Patch, MaxDiffLinesPerFile, f.TruncatedLines)
		if f.Added == 0 && f.Removed == 0 && f.Patch != "" {
			f.Added, f.Removed = countPatchDelta(f.Patch)
		}
		out[i] = f
	}
	return PRDiff{
		Files:          out,
		TotalFiles:     total,
		TruncatedFiles: truncatedFiles,
	}
}

func capPatchLines(patch string, limit int, alreadyTrunc bool) (string, bool) {
	if patch == "" {
		return "", alreadyTrunc
	}
	norm := strings.ReplaceAll(patch, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	if len(lines) <= limit {
		return norm, alreadyTrunc
	}
	return strings.Join(lines[:limit], "\n"), true
}

func countPatchDelta(patch string) (added, removed int) {
	for _, line := range strings.Split(patch, "\n") {
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
			added++
		} else if strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---") {
			removed++
		}
	}
	return added, removed
}

func parseDiffGitHeaderPaths(line string) (oldP, newP string) {
	rest := strings.TrimPrefix(line, "diff --git ")
	parts := strings.SplitN(rest, " b/", 2)
	if len(parts) == 2 {
		return strings.TrimPrefix(strings.Trim(parts[0], `"`), "a/"), strings.Trim(parts[1], `"`)
	}
	fields := strings.Fields(rest)
	if len(fields) >= 2 {
		return cleanPatchHeaderPath(fields[0]), cleanPatchHeaderPath(fields[1])
	}
	return "", ""
}

func cleanPatchHeaderPath(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexByte(s, '\t'); idx >= 0 {
		s = s[:idx]
	}
	s = strings.Trim(s, `"`)
	s = strings.TrimPrefix(s, "a/")
	s = strings.TrimPrefix(s, "b/")
	return s
}

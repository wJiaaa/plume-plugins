// metrics.go 实现每 5 秒一次的远端 CPU/内存/磁盘/网速监控采集与页面隐藏/失焦零发包暂停机制。
package sshcore

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// MetricsInterval 为资源监控默认采集周期（5 秒）。
const MetricsInterval = 5 * time.Second

// MetricsProbeCommand 是单次采样远端 Linux/macOS 主机 CPU/内存/磁盘/网卡累计字节的只读命令。
const MetricsProbeCommand = `sh -c 'if [ "$(uname -s 2>/dev/null)" = "Darwin" ]; then echo __DARWIN__; top -l 1 -n 0 2>/dev/null | grep -E "CPU usage:" | head -n 1; sysctl -n hw.memsize 2>/dev/null; vm_stat 2>/dev/null | head -n 12; echo __DISK__; df -Pk / 2>/dev/null | tail -n 1; echo __NET_DARWIN__; netstat -ibn 2>/dev/null | awk "NR>1 && \$1!=\"lo0\" && \$7 ~ /^[0-9]+$/ && \$10 ~ /^[0-9]+$/ {rx+=\$7; tx+=\$10} END {print rx+0, tx+0}"; else echo __CPU__; head -n 1 /proc/stat 2>/dev/null; echo __MEM__; grep -E "^(MemTotal|MemAvailable|MemFree|Buffers|Cached):" /proc/meminfo 2>/dev/null; echo __DISK__; df -Pk / 2>/dev/null | tail -n 1; echo __NET__; tail -n +3 /proc/net/dev 2>/dev/null; fi'`

// RawMetricsSample 保存上一帧用于计算 CPU 占比与网卡速率差值的原始采样计数。
type RawMetricsSample struct {
	CPUIdle  uint64
	CPUTotal uint64
	NetRx    uint64
	NetTx    uint64
	At       time.Time
}

// MetricsExecutor 抽象远端采样执行器，便于生产接入 *LiveSession、单测注入可控探针实现零 sleep 验证。
type MetricsExecutor interface {
	SessionID() string
	Sample(ctx context.Context, cmd string) (string, error)
}

type liveMetricsTarget struct {
	ls *LiveSession
}

func (t liveMetricsTarget) SessionID() string { return t.ls.ID }
func (t liveMetricsTarget) IsConnected() bool { return t.ls != nil && t.ls.Snapshot().Connected }
func (t liveMetricsTarget) Sample(ctx context.Context, cmd string) (string, error) {
	out := t.ls.Exec(ctx, cmd, 16*1024)
	if out.Err != nil {
		return "", out.Err
	}
	return out.Output, nil
}

// NewLiveMetricsTarget 将活跃 SSH 会话适配为监控采样目标。
func NewLiveMetricsTarget(ls *LiveSession) MetricsExecutor {
	return liveMetricsTarget{ls: ls}
}

// MetricsPoller 按周期轮询当前活跃连接的资源指标；当页面隐藏或窗口失焦时立即暂停零发包。
type MetricsPoller struct {
	interval time.Duration
	active   atomic.Bool
	onUpdate func(connectionID string, snap MetricsSnapshot)

	mu          sync.Mutex
	target      MetricsExecutor
	activeProbe func() bool
	prev        map[string]RawMetricsSample
	failStreak  map[string]int
	unsupported map[string]bool
	cancel      context.CancelFunc
	done        chan struct{}
}

// NewMetricsPoller 创建可按焦点/可见性暂停的资源监控轮询器。
func NewMetricsPoller(interval time.Duration, onUpdate func(connectionID string, snap MetricsSnapshot)) *MetricsPoller {
	if interval <= 0 {
		interval = MetricsInterval
	}
	return &MetricsPoller{
		interval:    interval,
		onUpdate:    onUpdate,
		prev:        map[string]RawMetricsSample{},
		failStreak:  map[string]int{},
		unsupported: map[string]bool{},
	}
}

// SetActive 设置监控轮询是否处于活跃态（false 时暂停并保证零网络发包）。
func (m *MetricsPoller) SetActive(active bool) {
	m.active.Store(active)
}

// SetActiveProbe 注入实时活跃探针回调；每次采样与状态查询时实时评估，返回 false 时零发包暂停。
func (m *MetricsPoller) SetActiveProbe(fn func() bool) {
	m.mu.Lock()
	m.activeProbe = fn
	m.mu.Unlock()
}

// IsActive 返回当前是否允许发送监控采样包。
func (m *MetricsPoller) IsActive() bool {
	if !m.active.Load() {
		return false
	}
	m.mu.Lock()
	probe := m.activeProbe
	m.mu.Unlock()
	if probe != nil && !probe() {
		return false
	}
	return true
}

// Paused 返回当前监控轮询是否处于暂停态（失焦或隐藏）。
func (m *MetricsPoller) Paused() bool {
	return !m.IsActive()
}

// SetTarget 切换当前需要采集的活跃会话目标（传 nil 表示无活跃连接）。
func (m *MetricsPoller) SetTarget(target MetricsExecutor) {
	m.mu.Lock()
	m.target = target
	m.mu.Unlock()
}

// CurrentTargetID 返回当前配置的监控目标会话 ID（无目标时为空）。
func (m *MetricsPoller) CurrentTargetID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.target == nil {
		return ""
	}
	return m.target.SessionID()
}

// ForgetSession 清理已断开或关闭会话的历史采样基线，并在其为当前监控目标时同步清零。
func (m *MetricsPoller) ForgetSession(connectionID string) {
	if connectionID == "" {
		return
	}
	m.mu.Lock()
	delete(m.prev, connectionID)
	delete(m.failStreak, connectionID)
	delete(m.unsupported, connectionID)
	if m.target != nil && m.target.SessionID() == connectionID {
		m.target = nil
	}
	m.mu.Unlock()
}

// Start 启动绑定生命周期 ctx 的后台周期采样协程（幂等）。
func (m *MetricsPoller) Start(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	if m.cancel != nil {
		m.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	m.cancel = cancel
	m.done = done
	m.mu.Unlock()

	go func() {
		defer close(done)
		ticker := time.NewTicker(m.interval)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				m.PollOnce(runCtx)
			}
		}
	}()
}

// Stop 取消后台协程并等待其安全退出。
func (m *MetricsPoller) Stop() {
	m.mu.Lock()
	cancel := m.cancel
	done := m.done
	m.cancel = nil
	m.done = nil
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// PollOnce 执行单次采样；若未聚焦/隐藏（!IsActive）、无目标或目标已断开则零发包直接返回 false。
func (m *MetricsPoller) PollOnce(ctx context.Context) bool {
	if !m.IsActive() {
		return false
	}
	m.mu.Lock()
	target := m.target
	var sid string
	isUnsupported := false
	if target != nil {
		sid = target.SessionID()
		isUnsupported = m.unsupported[sid]
	}
	m.mu.Unlock()
	if target == nil || isUnsupported {
		return false
	}
	if alive, ok := target.(interface{ IsConnected() bool }); ok && !alive.IsConnected() {
		m.ForgetSession(sid)
		return false
	}
	sampleCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	raw, err := target.Sample(sampleCtx, MetricsProbeCommand)
	now := time.Now()
	if err != nil {
		m.mu.Lock()
		m.failStreak[sid]++
		if m.failStreak[sid] >= 3 {
			m.unsupported[sid] = true
		}
		m.mu.Unlock()
		if m.onUpdate != nil {
			m.onUpdate(sid, MetricsSnapshot{UpdatedAt: now.UnixMilli(), Err: err.Error()})
		}
		return true
	}

	m.mu.Lock()
	prev, hasPrev := m.prev[sid]
	snap, nextRaw := ParseMetricsOutput(raw, prev, hasPrev, now)
	if snap.MemTotalBytes == 0 && snap.DiskTotalBytes == 0 && nextRaw.CPUTotal == 0 && snap.CPUPercent == 0 {
		m.failStreak[sid]++
		if m.failStreak[sid] >= 3 {
			m.unsupported[sid] = true
		}
	} else {
		m.failStreak[sid] = 0
	}
	if m.target != nil && m.target.SessionID() == sid {
		m.prev[sid] = nextRaw
	}
	m.mu.Unlock()

	if m.onUpdate != nil {
		m.onUpdate(sid, snap)
	}
	return true
}

// ParseMetricsOutput 解析单次采样脚本输出并结合前帧差值计算 CPU% 与网卡上下行速率（B/s）。
func ParseMetricsOutput(raw string, prev RawMetricsSample, hasPrev bool, now time.Time) (MetricsSnapshot, RawMetricsSample) {
	snap := MetricsSnapshot{UpdatedAt: now.UnixMilli()}
	cur := RawMetricsSample{At: now}

	var section string
	memKB := map[string]uint64{}
	var darwinPageSize uint64 = 4096
	var darwinMemTotal, darwinFreePages, darwinSpecPages uint64
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" {
			continue
		}
		switch trim {
		case "__CPU__", "__MEM__", "__DISK__", "__NET__", "__DARWIN__", "__NET_DARWIN__":
			section = trim
			continue
		}
		switch section {
		case "__DARWIN__":
			switch {
			case strings.HasPrefix(trim, "CPU usage:"):
				if idx := strings.Index(trim, "idle"); idx > 0 {
					fields := strings.Fields(trim[:idx])
					if len(fields) > 0 {
						idleStr := strings.TrimSuffix(fields[len(fields)-1], "%")
						if idlePct, perr := strconv.ParseFloat(idleStr, 64); perr == nil && idlePct >= 0 && idlePct <= 100 {
							snap.CPUPercent = 100.0 - idlePct
						}
					}
				}
			case strings.Contains(trim, "page size of "):
				if p := strings.Split(trim, "page size of "); len(p) == 2 {
					if f := strings.Fields(p[1]); len(f) > 0 {
						if ps, perr := strconv.ParseUint(f[0], 10, 64); perr == nil && ps > 0 {
							darwinPageSize = ps
						}
					}
				}
			case strings.HasPrefix(trim, "Pages free:"):
				darwinFreePages = parseTrailingUint(trim)
			case strings.HasPrefix(trim, "Pages speculative:"):
				darwinSpecPages = parseTrailingUint(trim)
			default:
				if darwinMemTotal == 0 {
					if v, perr := strconv.ParseUint(trim, 10, 64); perr == nil && v > 1024*1024 {
						darwinMemTotal = v
					}
				}
			}
		case "__NET_DARWIN__":
			fields := strings.Fields(trim)
			if len(fields) >= 2 {
				cur.NetRx, _ = strconv.ParseUint(fields[0], 10, 64)
				cur.NetTx, _ = strconv.ParseUint(fields[1], 10, 64)
			}
		case "__CPU__":
			if strings.HasPrefix(trim, "cpu ") {
				fields := strings.Fields(trim)[1:]
				var vals []uint64
				for _, f := range fields {
					v, _ := strconv.ParseUint(f, 10, 64)
					vals = append(vals, v)
					cur.CPUTotal += v
				}
				if len(vals) >= 4 {
					cur.CPUIdle = vals[3]
					if len(vals) >= 5 {
						cur.CPUIdle += vals[4]
					}
				}
			}
		case "__MEM__":
			parts := strings.Fields(trim)
			if len(parts) >= 2 {
				key := strings.TrimSuffix(parts[0], ":")
				v, _ := strconv.ParseUint(parts[1], 10, 64)
				memKB[key] = v
			}
		case "__DISK__":
			parts := strings.Fields(trim)
			if len(parts) >= 4 {
				totKB, _ := strconv.ParseUint(parts[1], 10, 64)
				usedKB, _ := strconv.ParseUint(parts[2], 10, 64)
				snap.DiskTotalBytes = totKB * 1024
				snap.DiskUsedBytes = usedKB * 1024
			}
		case "__NET__":
			colon := strings.IndexByte(trim, ':')
			if colon < 0 {
				continue
			}
			iface := strings.TrimSpace(trim[:colon])
			if iface == "" || iface == "lo" {
				continue
			}
			fields := strings.Fields(trim[colon+1:])
			if len(fields) >= 9 {
				rx, _ := strconv.ParseUint(fields[0], 10, 64)
				tx, _ := strconv.ParseUint(fields[8], 10, 64)
				cur.NetRx += rx
				cur.NetTx += tx
			}
		}
	}

	if darwinMemTotal > 0 {
		snap.MemTotalBytes = darwinMemTotal
		freeBytes := (darwinFreePages + darwinSpecPages) * darwinPageSize
		if darwinMemTotal > freeBytes {
			snap.MemUsedBytes = darwinMemTotal - freeBytes
		}
	} else if total := memKB["MemTotal"]; total > 0 {
		snap.MemTotalBytes = total * 1024
		avail := memKB["MemAvailable"]
		if avail == 0 {
			avail = memKB["MemFree"] + memKB["Buffers"] + memKB["Cached"]
		}
		if total > avail {
			snap.MemUsedBytes = (total - avail) * 1024
		}
	}
	if hasPrev && cur.CPUTotal > prev.CPUTotal {
		dTotal := cur.CPUTotal - prev.CPUTotal
		dIdle := uint64(0)
		if cur.CPUIdle > prev.CPUIdle {
			dIdle = cur.CPUIdle - prev.CPUIdle
		}
		if dTotal > 0 && dTotal >= dIdle {
			snap.CPUPercent = float64(dTotal-dIdle) * 100.0 / float64(dTotal)
		}
	}
	if hasPrev {
		dt := now.Sub(prev.At).Seconds()
		if dt > 0.05 {
			if cur.NetRx >= prev.NetRx {
				snap.NetRxBps = float64(cur.NetRx-prev.NetRx) / dt
			}
			if cur.NetTx >= prev.NetTx {
				snap.NetTxBps = float64(cur.NetTx-prev.NetTx) / dt
			}
		}
	}
	return snap, cur
}

func parseTrailingUint(line string) uint64 {
	fields := strings.Fields(strings.TrimSuffix(line, "."))
	if len(fields) == 0 {
		return 0
	}
	v, _ := strconv.ParseUint(strings.TrimSuffix(fields[len(fields)-1], "."), 10, 64)
	return v
}

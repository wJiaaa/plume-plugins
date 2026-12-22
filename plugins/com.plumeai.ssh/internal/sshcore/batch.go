// batch.go 实现租约感知的批量多机二次身份核验快照冻结与发前核验（身份/指纹变更即中止，结果绝不进 AI 对话）。
package sshcore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	defaultBatchTotalTimeout   = 2 * time.Minute
	defaultBatchPerHostTimeout = 30 * time.Second
)

// BatchTargetSnapshot 冻结单台目标主机在二次确认弹窗时的身份、指纹与待执行命令快照。
type BatchTargetSnapshot struct {
	HostID      string `json:"hostId"`
	Name        string `json:"name"`
	User        string `json:"user"`
	Addr        string `json:"addr"`
	Fingerprint string `json:"fingerprint"`
	Command     string `json:"command"`
}

// BatchSnapshot 描述一次多机批量命令执行前冻结的不可变目标列表与命令快照。
type BatchSnapshot struct {
	ID        string                `json:"id"`
	Command   string                `json:"command"`
	Targets   []BatchTargetSnapshot `json:"targets"`
	CreatedAt int64                 `json:"createdAt"`
}

// BatchResult 描述单台目标主机的批量命令执行结果（纯值返回给弹窗展示，绝不写入 AI 对话）。
type BatchResult struct {
	HostID     string `json:"hostId"`
	Name       string `json:"name"`
	Addr       string `json:"addr"`
	Status     string `json:"status"`
	ExitCode   int    `json:"exitCode"`
	Output     string `json:"output"`
	Err        string `json:"err,omitempty"`
	DurationMS int64  `json:"durationMs"`
}

// PrepareBatchSnapshot 在弹出批量二次确认弹窗前冻结每台目标主机的账号、地址、指纹与完整命令快照。
func (s *Service) PrepareBatchSnapshot(hostIDs []string, command string) (BatchSnapshot, error) {
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return BatchSnapshot{}, fmt.Errorf("%w: batch command required", ErrInvalidArgument)
	}
	if s.store == nil {
		return BatchSnapshot{}, ErrHostNotFound
	}
	seen := map[string]bool{}
	snap := BatchSnapshot{
		ID:        "batch-" + randomShortHex(),
		Command:   cmd,
		CreatedAt: s.now().UnixMilli(),
	}
	for _, rawID := range hostIDs {
		id := strings.TrimSpace(rawID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		pub, ok := s.store.GetPublic(id)
		if !ok {
			return BatchSnapshot{}, fmt.Errorf("%w: %s", ErrHostNotFound, id)
		}
		addr := pub.Endpoint()
		fp := pub.Fingerprint
		if s.pool != nil {
			if ls, found := s.pool.FindByHostID(id); found {
				live := ls.Snapshot()
				addr = live.Addr
				if live.Fingerprint != "" {
					fp = live.Fingerprint
				}
			}
		}
		snap.Targets = append(snap.Targets, BatchTargetSnapshot{
			HostID:      pub.ID,
			Name:        pub.Name,
			User:        pub.User,
			Addr:        addr,
			Fingerprint: fp,
			Command:     cmd,
		})
	}
	if len(snap.Targets) == 0 {
		return BatchSnapshot{}, fmt.Errorf("%w: no target hosts selected", ErrInvalidArgument)
	}
	return snap, nil
}

// ExecuteBatch 依据已二次确认的 BatchSnapshot 并行执行多机命令。
// 任意目标若在确认后发生账号/地址/指纹变更即中止执行（Status="aborted"）；结果绝不写入 AI 会话历史。
func (s *Service) ExecuteBatch(ctx context.Context, snap BatchSnapshot, perHostTimeout time.Duration) ([]BatchResult, error) {
	if perHostTimeout <= 0 {
		perHostTimeout = DefaultExecTimeout
	}
	results := make([]BatchResult, len(snap.Targets))
	var wg sync.WaitGroup
	for i, target := range snap.Targets {
		wg.Add(1)
		go func(idx int, tgt BatchTargetSnapshot) {
			defer wg.Done()
			results[idx] = s.runSingleBatchTarget(ctx, tgt, perHostTimeout)
		}(i, target)
	}
	wg.Wait()
	return results, nil
}

func (s *Service) runSingleBatchTarget(ctx context.Context, tgt BatchTargetSnapshot, timeout time.Duration) BatchResult {
	res := BatchResult{
		HostID: tgt.HostID,
		Name:   tgt.Name,
		Addr:   tgt.Addr,
	}
	if tgt.Fingerprint == "" {
		res.Status = "aborted"
		res.Err = ErrHostKeyUnknown.Error()
		return res
	}
	ls, err := s.verifyBatchTarget(tgt)
	ephemeral := false
	if errors.Is(err, ErrSessionNotFound) && s.pool != nil {
		if verifyBatchStoreOnly(s.store, tgt) != nil {
			res.Status = "aborted"
			res.Err = ErrIdentityChanged.Error()
			return res
		}
		tmp, cerr := s.pool.Connect(ctx, tgt.HostID, ConnectOptions{SkipPTY: true, Ephemeral: true})
		if cerr != nil {
			res.Status = "error"
			res.Err = s.redactText(cerr.Error())
			return res
		}
		tmpSnap := tmp.Snapshot()
		if tmpSnap.User != tgt.User || tmpSnap.Addr != tgt.Addr || tmpSnap.Fingerprint != tgt.Fingerprint {
			_ = tmp.Close()
			res.Status = "aborted"
			res.Err = ErrIdentityChanged.Error()
			return res
		}
		ls = tmp
		ephemeral = true
	} else if err != nil {
		res.Status = "aborted"
		res.Err = s.redactText(err.Error())
		return res
	}
	if ephemeral {
		defer func() { _ = ls.Close() }()
	}

	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out := ls.Exec(execCtx, tgt.Command, DefaultExecOutputLimit)
	res.Output = out.Output
	res.ExitCode = out.ExitCode
	res.DurationMS = out.DurationMS
	switch {
	case out.Unknown:
		res.Status = "unknown"
		if out.Err != nil {
			res.Err = s.redactText(out.Err.Error())
		} else {
			res.Err = out.UnknownWhy
		}
	case out.Err != nil:
		res.Status = "error"
		res.Err = s.redactText(out.Err.Error())
	case out.ExitCode != 0:
		res.Status = "error"
		res.Err = fmt.Sprintf("exit code %d", out.ExitCode)
	default:
		res.Status = "ok"
	}
	return res
}

func (s *Service) verifyBatchTarget(target BatchTargetSnapshot) (*LiveSession, error) {
	if err := verifyBatchStoreOnly(s.store, target); err != nil {
		return nil, err
	}
	if s.pool == nil {
		return nil, ErrSessionNotFound
	}
	ls, found := s.pool.FindByHostID(target.HostID)
	if !found {
		return nil, ErrSessionNotFound
	}
	liveSnap := ls.Snapshot()
	if liveSnap.User != target.User || liveSnap.Addr != target.Addr {
		return nil, fmt.Errorf("%w: live session %s@%s differs from snapshot %s@%s",
			ErrIdentityChanged, liveSnap.User, liveSnap.Addr, target.User, target.Addr)
	}
	if target.Fingerprint != "" && liveSnap.Fingerprint != target.Fingerprint {
		return nil, fmt.Errorf("%w: live fingerprint %s differs from snapshot %s",
			ErrIdentityChanged, liveSnap.Fingerprint, target.Fingerprint)
	}
	return ls, nil
}

func verifyBatchStoreOnly(store *Store, tgt BatchTargetSnapshot) error {
	if store == nil {
		return ErrIdentityChanged
	}
	pub, ok := store.GetPublic(tgt.HostID)
	if !ok {
		return fmt.Errorf("%w: host %s removed", ErrIdentityChanged, tgt.HostID)
	}
	curAddr := pub.Endpoint()
	if pub.User != tgt.User || curAddr != tgt.Addr {
		return fmt.Errorf("%w: %s@%s changed to %s@%s", ErrIdentityChanged, tgt.User, tgt.Addr, pub.User, curAddr)
	}
	if tgt.Fingerprint != "" && pub.Fingerprint != tgt.Fingerprint {
		return fmt.Errorf("%w: fingerprint changed from %s to %s", ErrIdentityChanged, tgt.Fingerprint, pub.Fingerprint)
	}
	return nil
}

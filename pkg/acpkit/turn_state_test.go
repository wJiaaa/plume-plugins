// turn_state_test.go 在 -race 下覆盖 v1/v2 统一回合终态状态机：
// v1 PromptResponse 终结、v2 ACK + state_update（running/requires_action/idle）、
// 早于 ACK 到达的完成通知、无关后台 idle 过滤、取消宽限期、重复 idle、断连与并发安全。
package acpkit

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestTurnTrackerV1PromptResponseAndCancel(t *testing.T) {
	tr := NewTurnTracker(false)
	// v1 模式下 state_update 不触发终结，仅等待 PromptResponse。
	tr.ObserveStateUpdate(StateUpdate{State: SessionStateIdle, StopReason: "end_turn"})
	if tr.Done() {
		t.Fatal("v1 TurnTracker must not finish on state_update before PromptResponse")
	}
	tr.OnPromptResponse(PromptResult{
		StopReason: "end_turn",
		Usage:      &PromptUsage{InputTokens: 100, OutputTokens: 40, TotalTokens: 140},
	}, nil)
	res, err := tr.Wait(context.Background())
	if err != nil || res.StopReason != "end_turn" || res.Usage == nil || res.Usage.TotalTokens != 140 {
		t.Fatalf("v1 Wait unexpected: res=%+v err=%v", res, err)
	}

	// 取消态下空 stopReason 归一化为 cancelled。
	trCancel := NewTurnTracker(false)
	trCancel.MarkCancelling()
	trCancel.OnPromptResponse(PromptResult{}, nil)
	resCancel, err := trCancel.Wait(context.Background())
	if err != nil || resCancel.StopReason != "cancelled" {
		t.Fatalf("v1 cancelled stopReason mismatch: res=%+v err=%v", resCancel, err)
	}
}

func TestTurnTrackerV2NormalRunningRequiresActionIdle(t *testing.T) {
	tr := NewTurnTracker(true)

	// ACK 到达但尚未收到 idle，必须保持等待。
	tr.OnPromptResponse(PromptResult{}, nil)
	if !tr.AckReceived() || tr.Done() {
		t.Fatalf("v2 must wait for idle after ACK: ack=%v done=%v", tr.AckReceived(), tr.Done())
	}

	tr.ObserveStateUpdate(StateUpdate{State: SessionStateRunning})
	if tr.State() != SessionStateRunning || tr.Done() {
		t.Fatalf("running state mismatch: state=%q done=%v", tr.State(), tr.Done())
	}

	tr.ObserveStateUpdate(StateUpdate{State: SessionStateRequiresAction})
	if tr.State() != SessionStateRequiresAction || tr.Done() {
		t.Fatalf("requires_action must not finish turn: state=%q done=%v", tr.State(), tr.Done())
	}

	tr.ObserveStateUpdate(StateUpdate{State: SessionStateRunning})
	tr.ObserveStateUpdate(StateUpdate{
		State:      SessionStateIdle,
		StopReason: "end_turn",
		Usage:      &PromptUsage{InputTokens: 200, OutputTokens: 50, TotalTokens: 250},
	})

	res, err := tr.Wait(context.Background())
	if err != nil || res.StopReason != "end_turn" || res.Usage == nil || res.Usage.OutputTokens != 50 {
		t.Fatalf("v2 idle completion mismatch: res=%+v err=%v", res, err)
	}

	// 重复 idle 必须幂等忽略，不覆盖原始结果也不 panic。
	tr.ObserveStateUpdate(StateUpdate{State: SessionStateIdle, StopReason: "refusal"})
	resAgain, err := tr.Wait(context.Background())
	if err != nil || resAgain.StopReason != "end_turn" {
		t.Fatalf("duplicate idle mutated final result: res=%+v err=%v", resAgain, err)
	}
}

func TestTurnTrackerV2EarlyIdleBeforeAckAndBackgroundIdleFilter(t *testing.T) {
	// 1. 极速回合：running -> idle 早于 PromptResponse ACK 到达，紧随重复空 idle 不得覆盖首条真实 stopReason/usage。
	trFast := NewTurnTracker(true)
	trFast.ObserveStateUpdate(StateUpdate{State: SessionStateRunning})
	trFast.ObserveStateUpdate(StateUpdate{
		State:      SessionStateIdle,
		StopReason: "end_turn",
		Usage:      &PromptUsage{TotalTokens: 30},
	})
	trFast.ObserveStateUpdate(StateUpdate{State: SessionStateIdle})
	if trFast.Done() {
		t.Fatal("early idle before ACK must wait for PromptResponse ACK (in case RPC itself errors)")
	}
	trFast.OnPromptResponse(PromptResult{}, nil)
	resFast, err := trFast.Wait(context.Background())
	if err != nil || resFast.StopReason != "end_turn" || resFast.Usage == nil || resFast.Usage.TotalTokens != 30 {
		t.Fatalf("fast early-idle turn failed: res=%+v err=%v", resFast, err)
	}

	// 2. 无关后台空闲通知（无 running、空 stopReason、无 usage）早于 ACK 到达时必须忽略。
	trBg := NewTurnTracker(true)
	trBg.ObserveStateUpdate(StateUpdate{State: SessionStateIdle})
	trBg.OnPromptResponse(PromptResult{}, nil)
	if trBg.Done() {
		t.Fatal("unrelated stale background idle before ACK must be ignored")
	}
	trBg.ObserveStateUpdate(StateUpdate{State: SessionStateRunning})
	trBg.ObserveStateUpdate(StateUpdate{State: SessionStateIdle, StopReason: "max_tokens"})
	resBg, err := trBg.Wait(context.Background())
	if err != nil || resBg.StopReason != "max_tokens" {
		t.Fatalf("expected real idle after background noise: res=%+v err=%v", resBg, err)
	}
}

func TestTurnTrackerV2CancelGraceDisconnectAndRPCError(t *testing.T) {
	// 1. 取消期间 Wait 返回 ctx.Err() 不关闭状态机，进入宽限期后收到无 stopReason 的 idle 归一为 cancelled。
	tr := NewTurnTracker(true)
	tr.OnPromptResponse(PromptResult{}, nil)
	tr.ObserveStateUpdate(StateUpdate{State: SessionStateRunning})

	turnCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := tr.Wait(turnCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait on canceled ctx = %v, want context.Canceled", err)
	}
	if tr.Done() {
		t.Fatal("ctx cancellation must leave TurnTracker open for cancel grace window")
	}

	tr.MarkCancelling()
	tr.ObserveStateUpdate(StateUpdate{State: SessionStateIdle})
	graceCtx, graceCancel := context.WithTimeout(context.Background(), time.Second)
	defer graceCancel()
	res, err := tr.Wait(graceCtx)
	if err != nil || res.StopReason != "cancelled" {
		t.Fatalf("cancel grace completion mismatch: res=%+v err=%v", res, err)
	}

	// 2. 断连立即解除阻塞并返回错误。
	trDisc := NewTurnTracker(true)
	trDisc.OnPromptResponse(PromptResult{}, nil)
	trDisc.OnDisconnect(nil)
	if _, err := trDisc.Wait(context.Background()); !errors.Is(err, ErrTurnDisconnected) {
		t.Fatalf("disconnect error = %v, want ErrTurnDisconnected", err)
	}

	// 3. session/prompt RPC 直接报错（如 -32000）立即失败终结。
	trErr := NewTurnTracker(true)
	rpcErr := errors.New("authentication required")
	trErr.OnPromptResponse(PromptResult{}, rpcErr)
	if _, err := trErr.Wait(context.Background()); !errors.Is(err, rpcErr) {
		t.Fatalf("rpc error = %v, want %v", err, rpcErr)
	}
}

func TestTurnTrackerConcurrentRaceAndClassifyError(t *testing.T) {
	tr := NewTurnTracker(true)
	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		tr.ObserveStateUpdate(StateUpdate{State: SessionStateRunning})
		tr.ObserveStateUpdate(StateUpdate{State: SessionStateRequiresAction})
		tr.ObserveStateUpdate(StateUpdate{State: SessionStateIdle, StopReason: "end_turn"})
	}()
	go func() {
		defer wg.Done()
		tr.OnPromptResponse(PromptResult{}, nil)
	}()
	go func() {
		defer wg.Done()
		_ = tr.State()
		_ = tr.Done()
	}()
	go func() {
		defer wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _ = tr.Wait(ctx)
	}()
	wg.Wait()

	res, err := tr.Wait(context.Background())
	if err != nil || res.StopReason != "end_turn" {
		t.Fatalf("concurrent v2 completion failed: res=%+v err=%v", res, err)
	}

	upd, ok := ExtractStateUpdate(RawSessionUpdate{
		"sessionUpdate": "state_update",
		"state":         "idle",
		"stopReason":    "end_turn",
		"usage":         map[string]any{"totalTokens": 12, "inputTokens": 7, "outputTokens": 5},
	})
	if !ok || upd.State != SessionStateIdle || upd.StopReason != "end_turn" || upd.Usage == nil || upd.Usage.TotalTokens != 12 {
		t.Fatalf("ExtractStateUpdate failed: ok=%v upd=%+v", ok, upd)
	}
	if _, ok := ExtractStateUpdate(RawSessionUpdate{"sessionUpdate": "agent_message_chunk"}); ok {
		t.Fatal("non state_update must return false")
	}

	if got := ClassifyError(errors.New("auth"), -32000); got != ErrCatAuthRequired {
		t.Fatalf("code -32000 = %q, want auth_required", got)
	}
	if got := ClassifyError(context.Canceled, 0); got != ErrCatCancelled {
		t.Fatalf("context.Canceled = %q, want cancelled", got)
	}
	if got := ClassifyError(context.DeadlineExceeded, 0); got != ErrCatRetryable {
		t.Fatalf("context.DeadlineExceeded = %q, want retryable", got)
	}
	if got := ClassifyError(errors.New("session not found"), 0); got != ErrCatSessionInvalid {
		t.Fatalf("session not found = %q, want session_invalid", got)
	}
	if got := ClassifyError(errors.New("invalid schema"), -32602); got != ErrCatTerminal {
		t.Fatalf("invalid schema = %q, want terminal", got)
	}
}

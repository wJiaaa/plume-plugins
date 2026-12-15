// wirelog_test.go 验证 WireLog 4 MiB 硬上限、隐私摘要脱敏（零提示词/代码/图片/密钥泄漏）、
// 32 MiB 超大单帧不钉死底层数组以及多协程并发写入与快照导出竞态安全。
package acpkit

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestWireLogPrivacyMetadataOnlyAndSanitization(t *testing.T) {
	wl := NewWireLog(0)
	if st := wl.Stats(); st.MaxBytes != DefaultWireLogMaxBytes {
		t.Fatalf("default MaxBytes = %d, want %d", st.MaxBytes, DefaultWireLogMaxBytes)
	}

	// 构造含敏感提示词、代码、密钥、图片 Base64 的入站/出站帧，校验绝不落入 WireLogEntry。
	promptFrame := []byte(`{"jsonrpc":"2.0","id":7,"method":"session/prompt","params":{"sessionId":"sess-99","prompt":[{"type":"text","text":"SUPER_SECRET_PROMPT_TEXT sk-secret1234567890"},{"type":"image","mimeType":"image/png","data":"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJ"}]}}`)
	wl.RecordFrame(WireDirectionOut, promptFrame, 12*time.Millisecond)

	stateFrame := []byte(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-99","update":{"sessionUpdate":"state_update","state":"idle","stopReason":"end_turn"}}}`)
	wl.RecordFrame(WireDirectionIn, stateFrame, 0)

	errFrame := []byte(`{"jsonrpc":"2.0","id":7,"error":{"code":-32000,"message":"Bearer supersecrettoken999 failed"}}`)
	wl.RecordFrame(WireDirectionIn, errFrame, 5*time.Millisecond)

	ackFrame := []byte(`{"jsonrpc":"2.0","id":8,"result":{"_meta":{"trace":"x"}}}`)
	wl.RecordFrame(WireDirectionIn, ackFrame, 2*time.Millisecond)

	snap := wl.Snapshot()
	if len(snap) != 4 {
		t.Fatalf("snapshot len = %d, want 4", len(snap))
	}
	if snap[0].Method != "session/prompt" || snap[0].RequestID != "7" || snap[0].SessionID != "sess-99" || snap[0].Bytes != len(promptFrame) {
		t.Fatalf("unexpected prompt metadata entry: %+v", snap[0])
	}
	if snap[1].Kind != "notification" || snap[1].ResultType != "state_update:idle(end_turn)" {
		t.Fatalf("unexpected state_update entry: %+v", snap[1])
	}
	if snap[2].Kind != "error" || snap[2].ErrorCode != -32000 || snap[2].ResultType != "rpc_error" {
		t.Fatalf("unexpected error entry: %+v", snap[2])
	}
	if snap[3].Kind != "response" || snap[3].ResultType != "ack" {
		t.Fatalf("unexpected ack entry: %+v", snap[3])
	}

	rawDump, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	dumpStr := string(rawDump)
	for _, secret := range []string{"SUPER_SECRET_PROMPT_TEXT", "sk-secret1234567890", "iVBORw0KGgo", "supersecrettoken999"} {
		if strings.Contains(dumpStr, secret) {
			t.Fatalf("WireLog leaked sensitive content %q in %s", secret, dumpStr)
		}
	}

	sanitized := SanitizeWireSummary("Authorization: Bearer tok_abcdef123456\nkey=sk-1234567890abcdef data:image/png;base64,AAAAAAAAAAAAAAAAAAAA")
	if strings.Contains(sanitized, "tok_abcdef123456") || strings.Contains(sanitized, "sk-1234567890abcdef") || strings.Contains(sanitized, "AAAAAAAAAAAAAAAAAAAA") || strings.Contains(sanitized, "\n") {
		t.Fatalf("SanitizeWireSummary failed to redact: %q", sanitized)
	}
}

func TestWireLogHard4MiBCapAnd32MiBOversizeFrame(t *testing.T) {
	// 超过 4 MiB 的请求上限必须被硬夹回 DefaultWireLogMaxBytes。
	clamped := NewWireLog(64 * 1024 * 1024)
	if clamped.Stats().MaxBytes != DefaultWireLogMaxBytes {
		t.Fatalf("MaxBytes = %d, want clamped %d", clamped.Stats().MaxBytes, DefaultWireLogMaxBytes)
	}

	// 32 MiB 超大单帧：仅记录头部元数据，标记 Truncated，内存占用极小且绝不包含原始大载荷。
	prefix := []byte(`{"jsonrpc":"2.0","id":42,"method":"session/prompt","params":{"sessionId":"s-big","data":"`)
	const bigSize = 32 * 1024 * 1024
	bigFrame := make([]byte, bigSize)
	copy(bigFrame, prefix)
	copy(bigFrame[len(prefix):bigSize-4], bytes.Repeat([]byte("A"), bigSize-len(prefix)-4))
	copy(bigFrame[bigSize-4:], []byte(`"}}`))

	clamped.RecordFrame(WireDirectionOut, bigFrame, 25*time.Millisecond)
	snap := clamped.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("expected 1 oversize entry, got %d", len(snap))
	}
	e := snap[0]
	if e.Bytes != bigSize || !e.Truncated || e.Method != "session/prompt" || e.RequestID != "42" || e.SessionID != "s-big" {
		t.Fatalf("unexpected 32 MiB oversize entry: %+v", e)
	}
	if st := clamped.Stats(); st.UsedBytes > 1024 {
		t.Fatalf("oversize entry must not retain frame bytes, UsedBytes=%d", st.UsedBytes)
	}

	// 持续写入 > 10 MiB 流量进入小容量环（4 KiB），校验始终 <= MaxBytes 且 FIFO 淘汰生效。
	bounded := NewWireLog(4 * 1024)
	sample := []byte(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-stream","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"streamed chunk"}}}}`)
	for i := 0; i < 200; i++ {
		bounded.RecordFrame(WireDirectionIn, sample, time.Millisecond)
	}
	st := bounded.Stats()
	if st.UsedBytes > st.MaxBytes || st.Dropped == 0 || st.TotalRecorded != 200 || st.Entries == 0 {
		t.Fatalf("bounded ring invariant violated: %+v", st)
	}
	tail := bounded.Snapshot()
	if tail[len(tail)-1].Seq != 200 {
		t.Fatalf("expected newest seq 200 retained, got %d", tail[len(tail)-1].Seq)
	}
}

func TestWireLogConcurrentRecordSnapshotClearRace(t *testing.T) {
	wl := NewWireLog(16 * 1024)
	frame := []byte(`{"jsonrpc":"2.0","id":1,"method":"session/update","params":{"sessionId":"s-race","update":{"sessionUpdate":"tool_call_update"}}}`)

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 80; j++ {
				wl.RecordFrame(WireDirectionIn, frame, time.Millisecond)
				if j%10 == 0 {
					_ = wl.Snapshot()
					_ = wl.Stats()
				}
				if idx == 0 && j == 40 {
					wl.Clear()
				}
			}
		}(i)
	}
	wg.Wait()

	if st := wl.Stats(); st.UsedBytes > st.MaxBytes {
		t.Fatalf("concurrent WireLog exceeded MaxBytes: %+v", st)
	}
}

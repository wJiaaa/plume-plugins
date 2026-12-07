package translator

import (
	"strings"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestGuardianAutoReviewDenialAndApprovalNotifications(t *testing.T) {
	var events []pluginapi.EngineTurnEvent
	tr := New(Options{
		Emit: func(ev pluginapi.EngineTurnEvent) error {
			events = append(events, ev)
			return nil
		},
	})

	// approved 审查保持静默，不污染时间线。
	if err := tr.HandleNotification("item/autoApprovalReview/completed", map[string]any{
		"reviewId": "rev-ok",
		"review":   map[string]any{"status": "approved", "riskLevel": "low"},
		"action":   map[string]any{"type": "command", "command": "ls -la"},
	}); err != nil {
		t.Fatalf("approved review failed: %v", err)
	}
	if len(events) != 0 || len(tr.Warnings) != 0 {
		t.Fatalf("approved review should be silent, got events=%+v warnings=%+v", events, tr.Warnings)
	}

	// denied 审查必须产出可读工具拦截卡片与告警记录。
	if err := tr.HandleNotification("item/autoApprovalReview/completed", map[string]any{
		"reviewId": "rev-deny-1",
		"review": map[string]any{
			"status":    "denied",
			"riskLevel": "high",
			"rationale": "Attempts to modify ~/.ssh/authorized_keys",
		},
		"action": map[string]any{
			"type":    "command",
			"command": "echo key >> ~/.ssh/authorized_keys",
		},
	}); err != nil {
		t.Fatalf("denied review failed: %v", err)
	}

	var doneEv *pluginapi.EngineTurnEvent
	for i := range events {
		if events[i].Kind == "tool_done" && events[i].ToolName == "guardian_review" {
			doneEv = &events[i]
		}
	}
	if doneEv == nil || !doneEv.IsError {
		t.Fatalf("expected error guardian_review tool_done, got %+v", events)
	}
	if !strings.Contains(doneEv.ToolOutput, "authorized_keys") || !strings.Contains(doneEv.ToolOutput, "high") {
		t.Fatalf("expected action and riskLevel in guardian output, got %q", doneEv.ToolOutput)
	}
	if len(tr.Warnings) != 1 {
		t.Fatalf("expected 1 warning recorded, got %+v", tr.Warnings)
	}
}

func TestMcpProgressFileChangeDeltaAndUnifiedDiff(t *testing.T) {
	var events []pluginapi.EngineTurnEvent
	tr := New(Options{
		Emit: func(ev pluginapi.EngineTurnEvent) error {
			events = append(events, ev)
			return nil
		},
	})

	if err := tr.HandleNotification("item/mcpToolCall/progress", map[string]any{
		"itemId":  "mcp-1",
		"message": "Fetching page 2 of 5",
	}); err != nil {
		t.Fatalf("mcp progress failed: %v", err)
	}
	if err := tr.HandleNotification("item/fileChange/outputDelta", map[string]any{
		"itemId": "fc-1",
		"delta":  "Applying hunk 1\n",
	}); err != nil {
		t.Fatalf("fileChange delta failed: %v", err)
	}
	if err := tr.HandleNotification("item/completed", map[string]any{
		"item": map[string]any{
			"id":     "fc-1",
			"type":   "fileChange",
			"status": "completed",
			"changes": []any{
				map[string]any{
					"path": "main.go",
					"kind": "update",
					"diff": "@@ -1,2 +1,2 @@\n-old()\n+new()",
				},
			},
		},
	}); err != nil {
		t.Fatalf("fileChange completed failed: %v", err)
	}

	var sawMCPDelta, sawFCDelta, sawDiff bool
	for _, ev := range events {
		if ev.Kind == "tool_output_delta" && ev.ToolCallID == "mcp-1" && strings.Contains(ev.ToolOutput, "Fetching page 2") {
			sawMCPDelta = true
		}
		if ev.Kind == "tool_output_delta" && ev.ToolCallID == "fc-1" && strings.Contains(ev.ToolOutput, "Applying hunk 1") {
			sawFCDelta = true
		}
		if ev.Kind == "tool_done" && ev.ToolCallID == "fc-1" &&
			strings.Contains(ev.ToolOutput, "update main.go") &&
			strings.Contains(ev.ToolOutput, "+new()") {
			sawDiff = true
		}
	}
	if !sawMCPDelta || !sawFCDelta || !sawDiff {
		t.Fatalf("missing expected translator events: mcpDelta=%v fcDelta=%v diff=%v events=%+v", sawMCPDelta, sawFCDelta, sawDiff, events)
	}
}

func TestManagedCodexErrorsAndPoisonedDetection(t *testing.T) {
	enc := FormatCodexError(&TurnError{Message: `{"error":{"code":"invalid_encrypted_content","message":"bad ciphertext"}}`})
	if !IsPoisonedThreadError(enc.Message) || enc.Tag != "invalid_encrypted_content" {
		t.Fatalf("expected invalid_encrypted_content classification, got %+v", enc)
	}

	limit := FormatCodexError(&TurnError{Message: "User has reached their Subscription Sharing usage limit"})
	if !limit.IsRateLimitError || limit.Tag != "subscription_sharing_usage_limit_exceeded" {
		t.Fatalf("expected subscription sharing rate limit flag, got %+v", limit)
	}

	ns := FormatCodexError(&TurnError{
		Message:           "subscription_sharing_unsupported_capability",
		AdditionalDetails: "unsupported tool 'namespace'",
	})
	if !strings.Contains(ns.Message, "tool namespace") {
		t.Fatalf("expected tool namespace explanation, got %+v", ns)
	}

	cp := FormatCodexError(&TurnError{Message: "chatpass_v2_scope_not_authorized"})
	if cp.Tag != "chatpass_v2_scope_not_authorized" || !strings.Contains(cp.Message, "授权范围") {
		t.Fatalf("expected chatpass explanation, got %+v", cp)
	}
}

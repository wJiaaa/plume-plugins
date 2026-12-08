// session_mcp_test.go 验证 Plume 双 MCP 拆分（plume + plume_direct）、清理禁用与旧版 omit_tools_from 降级重试。
package engine

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestBuildCodexMCPConfigSplitsPlumeDirectAndDisablesBothOnRemoval(t *testing.T) {
	cfg, fp, names := BuildCodexMCPConfigWithNames([]pluginapi.EngineMCPServer{{
		Name:    "plume",
		URL:     "http://127.0.0.1:43210/mcp/sess-1",
		Headers: map[string]string{"Authorization": "Bearer secret"},
	}})
	if fp == "" {
		t.Fatal("expected non-empty MCP fingerprint")
	}
	if !reflect.DeepEqual(names, []string{"plume", "plume_direct"}) {
		t.Fatalf("expected names [plume plume_direct], got %v", names)
	}
	plumeCfg, _ := cfg["mcp_servers.plume"].(map[string]any)
	directCfg, _ := cfg["mcp_servers.plume_direct"].(map[string]any)
	if plumeCfg == nil || directCfg == nil {
		t.Fatalf("expected both mcp_servers.plume and mcp_servers.plume_direct, got %+v", cfg)
	}
	if !reflect.DeepEqual(plumeCfg["disabled_tools"], plumeDirectTools) {
		t.Fatalf("expected plume disabled_tools=%v, got %+v", plumeDirectTools, plumeCfg["disabled_tools"])
	}
	if !reflect.DeepEqual(directCfg["enabled_tools"], plumeDirectTools) {
		t.Fatalf("expected plume_direct enabled_tools=%v, got %+v", plumeDirectTools, directCfg["enabled_tools"])
	}
	if !reflect.DeepEqual(directCfg["omit_tools_from"], plumeDirectOmitSurfaces) {
		t.Fatalf("expected plume_direct omit_tools_from=%v, got %+v", plumeDirectOmitSurfaces, directCfg["omit_tools_from"])
	}

	// MCP 清空后须同时禁用 plume 与 plume_direct。
	disabled, changed := mergeDisabledMCPConfig(nil, nil, names)
	if !changed {
		t.Fatal("expected mergeDisabledMCPConfig to mark changed")
	}
	for _, key := range []string{"mcp_servers.plume", "mcp_servers.plume_direct"} {
		entry, _ := disabled[key].(map[string]any)
		if entry == nil || entry["enabled"] != false {
			t.Fatalf("expected %s disabled, got %+v", key, disabled)
		}
	}
}

func TestRequestThreadWithConfigFallbackStripsOmitToolsFromBeforeDroppingConfig(t *testing.T) {
	cfg, _, _ := BuildCodexMCPConfigWithNames([]pluginapi.EngineMCPServer{{
		Name: "plume",
		URL:  "http://127.0.0.1:43210/mcp/sess-1",
	}})
	var attempts []map[string]any
	sh := newStubSessionHost()
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		if method != protocol.MethodThreadStart {
			return json.RawMessage(`{}`), nil
		}
		attempts = append(attempts, cloneMapViaJSON(params))
		if len(attempts) == 1 {
			return nil, &protocol.RPCError{Code: -32602, Message: "invalid config: unknown field `omit_tools_from`"}
		}
		return json.RawMessage(`{"thread":{"id":"thr-1"}}`), nil
	}
	coord := NewSessionCoordinator(SessionOptions{Host: sh})
	_, err := coord.requestThreadWithConfigFallback(context.Background(), protocol.MethodThreadStart, map[string]any{
		"cwd":    "/repo",
		"config": cfg,
	}, "0.170.0")
	if err != nil {
		t.Fatalf("expected fallback to succeed after stripping omit_tools_from, got %v", err)
	}
	if len(attempts) != 2 {
		t.Fatalf("expected 2 attempts, got %d", len(attempts))
	}
	secondCfg, _ := attempts[1]["config"].(map[string]any)
	directCfg, _ := secondCfg["mcp_servers.plume_direct"].(map[string]any)
	if directCfg == nil || directCfg["url"] == "" {
		t.Fatalf("expected mcp_servers.plume_direct preserved after stripping omit_tools_from, got %+v", attempts[1]["config"])
	}
	if _, stillHas := directCfg["omit_tools_from"]; stillHas {
		t.Fatalf("expected omit_tools_from stripped on retry, got %+v", directCfg)
	}
}

package bridge

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestMaterializeScriptAndProtocolCodecs(t *testing.T) {
	dir := t.TempDir()
	p1, err := MaterializeScript(dir)
	if err != nil {
		t.Fatalf("MaterializeScript: %v", err)
	}
	p2, err := MaterializeScript(dir)
	if err != nil || p1 != p2 {
		t.Fatalf("expected idempotent path, got p1=%q p2=%q err=%v", p1, p2, err)
	}
	info, err := os.Stat(p1)
	if err != nil || info.Size() == 0 {
		t.Fatalf("materialized script invalid: err=%v info=%v", err, info)
	}

	syncCmd, err := EncodeSyncCommand(SyncPayload{
		ReqID:          "s1",
		ReadOnly:       true,
		PermissionMode: "auto",
		MCPServers: []pluginapi.EngineMCPServer{
			{Name: "plume", URL: "http://127.0.0.1:9999/mcp", Headers: map[string]string{"Authorization": "Bearer secret"}},
		},
	})
	if err != nil || !strings.HasPrefix(syncCmd, "/__plume_sync ") {
		t.Fatalf("EncodeSyncCommand failed: cmd=%q err=%v", syncCmd, err)
	}

	revCmd, err := EncodeRevertCommand(RevertPayload{ReqID: "r1", TargetID: "entry-42"})
	if err != nil || !strings.HasPrefix(revCmd, "/__plume_revert ") {
		t.Fatalf("EncodeRevertCommand failed: cmd=%q err=%v", revCmd, err)
	}

	if !IsInternalCommandName("__plume_sync") || !IsInternalCommandName("/__plume_revert") || IsInternalCommandName("review") {
		t.Fatal("IsInternalCommandName classification mismatch")
	}

	app, ok := ParseApprovalTitle(ApprovalTitlePrefix + `{"toolName":"bash","toolCallId":"c1","input":{"command":"ls"}}`)
	if !ok || app.ToolName != "bash" || app.ToolCallID != "c1" {
		t.Fatalf("ParseApprovalTitle failed: ok=%v app=%+v", ok, app)
	}
	if _, ok := ParseApprovalTitle("normal confirm"); ok {
		t.Fatal("unexpected approval match for normal confirm title")
	}

	fev, ok := ParseFileEvent(StatusEventKey, `{"kind":"file_changed","toolCallId":"c2","diffPath":"/tmp/a.txt","diffOld":"a","diffNew":"b","preImageState":"present"}`)
	if !ok || fev.Kind != "file_changed" || fev.DiffNew != "b" {
		t.Fatalf("ParseFileEvent failed: ok=%v ev=%+v", ok, fev)
	}

	ack, ok := ParseAck(StatusAckKey, `{"op":"revert","reqId":"r1","ok":true,"targetId":"entry-42"}`)
	if !ok || !ack.OK || ack.TargetID != "entry-42" {
		t.Fatalf("ParseAck failed: ok=%v ack=%+v", ok, ack)
	}
}

func TestBridgeScriptExecutesUnderNodeMockAPI(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available in PATH")
	}
	dir := t.TempDir()
	scriptPath, err := MaterializeScript(dir)
	if err != nil {
		t.Fatalf("MaterializeScript: %v", err)
	}
	workFile := filepath.Join(dir, "sample.txt")
	if err := os.WriteFile(workFile, []byte("before\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	syncCmd, _ := EncodeSyncCommand(SyncPayload{
		ReqID:              "sync-1",
		ReadOnly:           false,
		PermissionMode:     "auto",
		CWD:                dir,
		SystemPromptAppend: "Always be concise.",
		MCPServers: []pluginapi.EngineMCPServer{
			{Name: "plume", URL: "http://127.0.0.1:18080/mcp", Headers: map[string]string{"Authorization": "Bearer tok"}},
		},
	})
	syncReadOnlyCmd, _ := EncodeSyncCommand(SyncPayload{
		ReqID:          "sync-ro",
		ReadOnly:       true,
		PermissionMode: "ask",
		CWD:            dir,
		MCPServers: []pluginapi.EngineMCPServer{
			{Name: "plume", URL: "http://127.0.0.1:18080/mcp", Headers: map[string]string{"Authorization": "Bearer tok"}},
		},
	})
	syncResetPromptCmd, _ := EncodeSyncCommand(SyncPayload{
		ReqID:              "sync-reset",
		ReadOnly:           false,
		PermissionMode:     "auto",
		CWD:                dir,
		UpdateSystemPrompt: true,
		SystemPromptAppend: "",
	})
	revCmd, _ := EncodeRevertCommand(RevertPayload{ReqID: "rev-1", TargetID: "node-7"})

	harness := `
import fs from "node:fs";
import { pathToFileURL } from "node:url";
const mod = await import(pathToFileURL(process.env.BRIDGE_PATH).href);
const handlers = new Map();
const commands = new Map();
const registeredMcp = new Map();
const statuses = [];
const confirmCalls = [];
const activeToolsHistory = [];
let activeTools = ["read", "bash", "edit", "write", "third_party_tool", "mcp__plume__task", "mcp__plume__memory_search", "mcp__github__read_file", "mcp__github__create_issue"];
let navigated = "";
let confirmAnswer = true;

const pi = {
  on(name, fn) { handlers.set(name, fn); },
  registerCommand(name, def) { commands.set(name, def); },
  getActiveTools() { return [...activeTools]; },
  getAllTools() {
    return [
      { name: "read" },
      { name: "bash" },
      { name: "edit" },
      { name: "write" },
      { name: "third_party_tool" },
      { name: "mcp__plume__task" },
      { name: "mcp__plume__memory_search", annotations: { readOnlyHint: true } },
      { name: "mcp__github__read_file", annotations: { readOnlyHint: true } },
      { name: "mcp__github__create_issue", annotations: { readOnlyHint: false } },
    ];
  },
  setActiveTools(list) { activeTools = [...list]; activeToolsHistory.push(list); },
  registerMcpServer(name, cfg) { registeredMcp.set(name, cfg); },
  unregisterMcpServer(name) { registeredMcp.delete(name); },
};
mod.default(pi);

const ctx = {
  cwd: process.env.WORK_DIR,
  hasUI: true,
  ui: {
    setStatus(k, v) { statuses.push({ k, v }); },
    async confirm(title) {
      confirmCalls.push(title);
      return confirmAnswer && title.startsWith("__plume_approve__:");
    },
  },
  async waitForIdle() {},
  async navigateTree(targetId) { navigated = targetId; return { cancelled: false }; },
};

const syncArgs = process.env.SYNC_CMD.replace(/^\/__plume_sync\s+/, "");
await commands.get("__plume_sync").handler(syncArgs, ctx);
if (!registeredMcp.has("plume")) throw new Error("mcp server not registered");
if (activeToolsHistory.length !== 0) {
  throw new Error("non-readonly sync should not clobber active third-party tools: " + JSON.stringify(activeToolsHistory));
}

const roArgs = process.env.SYNC_RO_CMD.replace(/^\/__plume_sync\s+/, "");
await commands.get("__plume_sync").handler(roArgs, ctx);
if (
  activeTools.includes("bash") ||
  activeTools.includes("third_party_tool") ||
  activeTools.includes("mcp__plume__task") ||
  activeTools.includes("mcp__github__create_issue")
) {
  throw new Error("readonly sync must exclude non-readOnlyHint tools including mcp__plume__task, got: " + JSON.stringify(activeTools));
}
if (!activeTools.includes("read") || !activeTools.includes("mcp__plume__memory_search") || !activeTools.includes("mcp__github__read_file")) {
  throw new Error("readonly sync should keep built-in read tools and readOnlyHint MCP tools, got: " + JSON.stringify(activeTools));
}
await commands.get("__plume_sync").handler(syncArgs, ctx);
if (!activeTools.includes("third_party_tool")) {
  throw new Error("leaving readonly should restore third_party_tool, got: " + JSON.stringify(activeTools));
}

// v2.3: 所有 tool_call（含 mcp__plume__*、外部 MCP、仿冒前缀）均强制经由 ctx.ui.confirm 上报宿主裁决，无任何 JS 侧豁免。
for (const toolName of ["mcp__plume__task", "mcp__github__create_issue", "mcp__plume_evil__exec"]) {
  const before = confirmCalls.length;
  const res = await handlers.get("tool_call")({
    toolName,
    toolCallId: "tc-" + toolName,
    input: { title: "x" },
  }, ctx);
  if (res && res.block) {
    throw new Error("approved tool should not block: " + toolName);
  }
  if (confirmCalls.length !== before + 1 || !confirmCalls[confirmCalls.length - 1].startsWith("__plume_approve__:")) {
    throw new Error("every tool_call must invoke bridge confirm: " + toolName);
  }
}

// 宿主拒绝审批时必须阻断工具调用。
confirmAnswer = false;
const deniedRes = await handlers.get("tool_call")({
  toolName: "bash",
  toolCallId: "tc-denied",
  input: { command: "rm -rf /tmp/x" },
}, ctx);
if (!deniedRes || !deniedRes.block) {
  throw new Error("denied confirm must block tool_call");
}
confirmAnswer = true;

// 无 UI 通道时必须 fail-closed 阻断工具调用，绝不静默放行。
const noUIRes = await handlers.get("tool_call")({
  toolName: "read",
  toolCallId: "tc-noui",
  input: { path: process.env.WORK_FILE },
}, { cwd: process.env.WORK_DIR, hasUI: false });
if (!noUIRes || !noUIRes.block) {
  throw new Error("missing UI confirm channel must fail-closed block tool_call");
}

const promptPatch = await handlers.get("before_agent_start")({ systemPrompt: "Base prompt" }, ctx);
if (!promptPatch || !promptPatch.systemPrompt.includes("Always be concise.")) {
  throw new Error("before_agent_start did not append system prompt");
}

// Turn 2 不带 updateSystemPrompt 且不传 systemPromptAppend 时，冻结前缀必须保持原样不被清空。
await commands.get("__plume_sync").handler(roArgs, ctx);
const frozenPatch = await handlers.get("before_agent_start")({ systemPrompt: "Base prompt" }, ctx);
if (!frozenPatch || !frozenPatch.systemPrompt.includes("Always be concise.")) {
  throw new Error("Turn 2 sync without updateSystemPrompt must preserve frozen systemPromptAppend");
}
// 显式 updateSystemPrompt=true 且空串时清空冻结前缀。
const resetPromptArgs = process.env.SYNC_RESET_CMD.replace(/^\/__plume_sync\s+/, "");
await commands.get("__plume_sync").handler(resetPromptArgs, ctx);
const clearedPatch = await handlers.get("before_agent_start")({ systemPrompt: "Base prompt" }, ctx);
if (clearedPatch !== undefined) {
  throw new Error("updateSystemPrompt=true with empty string should clear frozen systemPromptAppend");
}
await commands.get("__plume_sync").handler(syncArgs, ctx);

const blockRes = await handlers.get("tool_call")({
  toolName: "edit",
  toolCallId: "tc-1",
  input: { path: process.env.WORK_FILE },
}, ctx);
if (blockRes && blockRes.block) throw new Error("approved edit should not block");

fs.writeFileSync(process.env.WORK_FILE, "after\n", "utf8");
await handlers.get("tool_result")({ toolCallId: "tc-1", isError: false }, ctx);

const revArgs = process.env.REV_CMD.replace(/^\/__plume_revert\s+/, "");
await commands.get("__plume_revert").handler(revArgs, ctx);
if (navigated !== "node-7") throw new Error("navigateTree mismatch: " + navigated);

const hasWillWrite = statuses.some((s) => s.k === "__plume_event" && s.v.includes('"file_will_write"') && s.v.includes('"before\\n"'));
const hasChanged = statuses.some((s) => s.k === "__plume_event" && s.v.includes('"file_changed"') && s.v.includes('"after\\n"'));
const hasRevAck = statuses.some((s) => s.k === "__plume_bridge_ack" && s.v.includes('"op":"revert"') && s.v.includes('"ok":true'));
if (!hasWillWrite || !hasChanged || !hasRevAck) {
  throw new Error("missing bridge events: " + JSON.stringify(statuses));
}
console.log("BRIDGE_OK");
`
	cmd := exec.Command(nodeBin, "--input-type=module", "-e", harness)
	cmd.Env = append(os.Environ(),
		"BRIDGE_PATH="+scriptPath,
		"WORK_DIR="+dir,
		"WORK_FILE="+workFile,
		"SYNC_CMD="+syncCmd,
		"SYNC_RO_CMD="+syncReadOnlyCmd,
		"SYNC_RESET_CMD="+syncResetPromptCmd,
		"REV_CMD="+revCmd,
	)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "BRIDGE_OK") {
		t.Fatalf("node bridge verification failed: err=%v out=%s", err, string(out))
	}
}

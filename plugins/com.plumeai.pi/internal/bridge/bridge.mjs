import fs from "node:fs";
import path from "node:path";

const APPROVAL_PREFIX = "__plume_approve__:";
const STATUS_EVENT_KEY = "__plume_event";
const STATUS_ACK_KEY = "__plume_bridge_ack";
const MAX_DIFF_BYTES = 256 * 1024;

const READONLY_BUILTIN_TOOLS = ["read", "grep", "find", "ls"];
const WRITE_OR_EXEC_TOOLS = new Set(["write", "edit", "bash", "powershell"]);

function isProbablyBinary(buf) {
  const limit = Math.min(buf.length, 4096);
  for (let i = 0; i < limit; i++) {
    if (buf[i] === 0) return true;
  }
  return false;
}

function readSnapshot(absPath) {
  try {
    const st = fs.lstatSync(absPath);
    if (!st.isFile()) {
      return { state: "unavailable", content: "" };
    }
    if (st.size > MAX_DIFF_BYTES) {
      return { state: "skipped_large", content: "" };
    }
    const buf = fs.readFileSync(absPath);
    if (isProbablyBinary(buf)) {
      return { state: "binary", content: "" };
    }
    return { state: "present", content: buf.toString("utf8") };
  } catch (err) {
    if (err && err.code === "ENOENT") {
      return { state: "absent", content: "" };
    }
    return { state: "unavailable", content: "" };
  }
}

function resolveTargetPath(input, cwd) {
  if (!input || typeof input !== "object") return "";
  const raw = input.path ?? input.file_path ?? input.filePath ?? "";
  if (typeof raw !== "string" || !raw.trim()) return "";
  const trimmed = raw.trim();
  if (path.isAbsolute(trimmed)) return trimmed;
  return path.resolve(cwd || process.cwd(), trimmed);
}

function summarizeApproval(toolName, input) {
  if (toolName === "bash" || toolName === "powershell") {
    const cmd = typeof input?.command === "string" ? input.command.trim() : "";
    return cmd ? `${toolName}: ${cmd.slice(0, 200)}` : `Execute ${toolName}`;
  }
  const p = input?.path ?? input?.file_path ?? input?.filePath;
  if (typeof p === "string" && p.trim()) {
    return `${toolName}: ${p.trim()}`;
  }
  return `Execute tool ${toolName}`;
}

function decodeBase64JSON(raw) {
  const trimmed = String(raw || "").trim();
  if (!trimmed) return null;
  const decoded = Buffer.from(trimmed, "base64").toString("utf8");
  return JSON.parse(decoded);
}

export default function plumeBridgeExtension(pi) {
  const state = {
    readOnly: false,
    permissionMode: "ask",
    cwd: "",
    systemPromptAppend: "",
    requireApproval: true,
    restrictedReadOnly: false,
    savedActiveTools: null,
    mcpFingerprints: new Map(),
    pendingWrites: new Map(),
  };

  function captureActiveToolsSnapshot() {
    if (typeof pi.getActiveTools !== "function") return null;
    try {
      const active = pi.getActiveTools();
      if (Array.isArray(active) && active.length > 0) {
        return [...active];
      }
    } catch {
      // Ignore tool discovery failures before session start.
    }
    return null;
  }

  function isHostManagedMCPTool(toolName) {
    if (typeof toolName !== "string" || !toolName.startsWith("mcp__")) return false;
    const rest = toolName.slice("mcp__".length);
    const sep = rest.indexOf("__");
    if (sep <= 0 || sep >= rest.length - 2) return false;
    const serverName = rest.slice(0, sep);
    return state.mcpFingerprints.has(serverName);
  }

  function applyToolAccessPolicy() {
    if (typeof pi.setActiveTools !== "function") return;
    try {
      if (state.readOnly) {
        if (!state.restrictedReadOnly) {
          state.savedActiveTools = captureActiveToolsSnapshot();
        }
        const allow = new Set(READONLY_BUILTIN_TOOLS);
        if (typeof pi.getAllTools === "function") {
          for (const t of pi.getAllTools() || []) {
            if (!t || typeof t.name !== "string") continue;
            // 宿主回环 MCP 桥已按当前回合 readOnly 自行裁剪工具并在后端校验只读，这里直接放行。
            if (isHostManagedMCPTool(t.name) || (t.name.startsWith("mcp__") && t.annotations?.readOnlyHint === true)) {
              allow.add(t.name);
            }
          }
        }
        pi.setActiveTools(Array.from(allow));
        state.restrictedReadOnly = true;
      } else if (state.restrictedReadOnly) {
        // Restore previously active tools (plus any newly added MCP/extension tools) only when leaving readOnly.
        const merged = new Set(Array.isArray(state.savedActiveTools) ? state.savedActiveTools : []);
        if (typeof pi.getActiveTools === "function") {
          for (const name of pi.getActiveTools() || []) {
            if (typeof name === "string" && name) {
              merged.add(name);
            }
          }
        }
        if (merged.size > 0) {
          pi.setActiveTools(Array.from(merged));
        }
        state.restrictedReadOnly = false;
        state.savedActiveTools = null;
      }
    } catch {
      // Tool filtering also enforces readOnly inside tool_call as fail-closed guard.
    }
  }

  function syncMCPServers(servers) {
    const warnings = [];
    const canRegister = typeof pi.registerMcpServer === "function";
    const canUnregister = typeof pi.unregisterMcpServer === "function";
    if (!canRegister) {
      if (Array.isArray(servers) && servers.length > 0) {
        warnings.push("pi.registerMcpServer is unavailable in this Pi version");
      }
      return { supported: false, warnings };
    }

    const nextMap = new Map();
    for (const srv of Array.isArray(servers) ? servers : []) {
      if (!srv || typeof srv.name !== "string" || typeof srv.url !== "string") continue;
      const name = srv.name.trim();
      const url = srv.url.trim();
      if (!name || !url) continue;
      const cfg = { url, exposure: "direct" };
      if (srv.headers && typeof srv.headers === "object" && Object.keys(srv.headers).length > 0) {
        cfg.headers = srv.headers;
      }
      nextMap.set(name, { cfg, fp: JSON.stringify(cfg) });
    }

    if (canUnregister) {
      for (const oldName of Array.from(state.mcpFingerprints.keys())) {
        if (!nextMap.has(oldName)) {
          try {
            pi.unregisterMcpServer(oldName);
          } catch (err) {
            warnings.push(`unregisterMcpServer(${oldName}): ${err?.message || String(err)}`);
          }
          state.mcpFingerprints.delete(oldName);
        }
      }
    }

    for (const [name, entry] of nextMap.entries()) {
      if (state.mcpFingerprints.get(name) === entry.fp) {
        continue;
      }
      try {
        pi.registerMcpServer(name, entry.cfg);
        state.mcpFingerprints.set(name, entry.fp);
      } catch (err) {
        warnings.push(`registerMcpServer(${name}): ${err?.message || String(err)}`);
      }
    }
    return { supported: true, warnings };
  }

  pi.on("session_start", () => {
    applyToolAccessPolicy();
  });

  pi.registerCommand("__plume_sync", {
    description: "Plume internal bridge state synchronization",
    handler: async (args, ctx) => {
      let reqId = "";
      try {
        const payload = decodeBase64JSON(args) || {};
        reqId = typeof payload.reqId === "string" ? payload.reqId : "";
        state.readOnly = Boolean(payload.readOnly);
        state.permissionMode = typeof payload.permissionMode === "string" ? payload.permissionMode : "ask";
        state.cwd = typeof payload.cwd === "string" ? payload.cwd : (ctx?.cwd || "");
        state.systemPromptAppend = typeof payload.systemPromptAppend === "string" ? payload.systemPromptAppend : "";
        if (typeof payload.requireApproval === "boolean") {
          state.requireApproval = payload.requireApproval;
        }
        const mcpRes = syncMCPServers(payload.mcpServers);
        applyToolAccessPolicy();
        ctx.ui.setStatus(
          STATUS_ACK_KEY,
          JSON.stringify({
            op: "sync",
            reqId,
            ok: true,
            mcpSupported: mcpRes.supported,
            warnings: mcpRes.warnings,
          }),
        );
      } catch (err) {
        ctx.ui.setStatus(
          STATUS_ACK_KEY,
          JSON.stringify({
            op: "sync",
            reqId,
            ok: false,
            error: err?.message || String(err),
          }),
        );
      }
    },
  });

  pi.registerCommand("__plume_revert", {
    description: "Plume internal bridge session tree revert",
    handler: async (args, ctx) => {
      let reqId = "";
      try {
        const payload = decodeBase64JSON(args) || {};
        reqId = typeof payload.reqId === "string" ? payload.reqId : "";
        const targetId = typeof payload.targetId === "string" ? payload.targetId.trim() : "";
        if (!targetId) {
          throw new Error("missing targetId for revert");
        }
        if (typeof ctx.waitForIdle === "function") {
          await ctx.waitForIdle();
        }
        if (typeof ctx.navigateTree !== "function") {
          throw new Error("ctx.navigateTree is unavailable in this Pi version");
        }
        const res = await ctx.navigateTree(targetId, { summarize: false });
        if (res && res.cancelled) {
          ctx.ui.setStatus(
            STATUS_ACK_KEY,
            JSON.stringify({ op: "revert", reqId, ok: false, error: "tree navigation cancelled" }),
          );
          return;
        }
        ctx.ui.setStatus(
          STATUS_ACK_KEY,
          JSON.stringify({ op: "revert", reqId, ok: true, targetId }),
        );
      } catch (err) {
        ctx.ui.setStatus(
          STATUS_ACK_KEY,
          JSON.stringify({ op: "revert", reqId, ok: false, error: err?.message || String(err) }),
        );
      }
    },
  });

  pi.on("before_agent_start", async (event) => {
    applyToolAccessPolicy();
    const extra = state.systemPromptAppend.trim();
    if (!extra) return;
    const base = typeof event?.systemPrompt === "string" ? event.systemPrompt : "";
    if (base.includes(extra)) return;
    return {
      systemPrompt: base ? `${base}\n\n${extra}` : extra,
    };
  });

  pi.on("tool_call", async (event, ctx) => {
    const toolName = String(event?.toolName || "");
    const toolCallId = String(event?.toolCallId || "");
    const input = event?.input && typeof event.input === "object" ? event.input : {};
    const effectiveCwd = ctx?.cwd || state.cwd || process.cwd();

    if (state.readOnly && WRITE_OR_EXEC_TOOLS.has(toolName)) {
      return { block: true, reason: `Tool "${toolName}" is blocked in read-only mode.` };
    }

    // 宿主动态注入的 Plume 回环 MCP 桥工具（如 task / stop_subagent / memory_* 等）由 Plume MCP 后端自行执行权限与审批，避免二次弹窗。
    if (isHostManagedMCPTool(toolName)) {
      return;
    }

    if (state.requireApproval && ctx?.hasUI && typeof ctx?.ui?.confirm === "function") {
      const meta = {
        toolName,
        toolCallId,
        cwd: effectiveCwd,
        input,
      };
      const title = APPROVAL_PREFIX + JSON.stringify(meta);
      const ok = await ctx.ui.confirm(title, summarizeApproval(toolName, input));
      if (!ok) {
        return { block: true, reason: "Blocked by Plume permission policy or user denial." };
      }
    }

    if ((toolName === "edit" || toolName === "write") && toolCallId) {
      const absPath = resolveTargetPath(input, effectiveCwd);
      if (absPath) {
        const pre = readSnapshot(absPath);
        state.pendingWrites.set(toolCallId, { absPath, pre });
        if (ctx?.ui && typeof ctx.ui.setStatus === "function") {
          ctx.ui.setStatus(
            STATUS_EVENT_KEY,
            JSON.stringify({
              kind: "file_will_write",
              toolCallId,
              diffPath: absPath,
              diffOld: pre.content,
              preImageState: pre.state,
            }),
          );
        }
      }
    }
  });

  pi.on("tool_result", async (event, ctx) => {
    const toolCallId = String(event?.toolCallId || "");
    if (!toolCallId || !state.pendingWrites.has(toolCallId)) return;
    const rec = state.pendingWrites.get(toolCallId);
    state.pendingWrites.delete(toolCallId);
    if (event?.isError || !rec?.absPath) return;

    const post = readSnapshot(rec.absPath);
    if (post.state === "binary" || post.state === "unavailable") return;
    if (rec.pre.state === "present" && post.state === "present" && rec.pre.content === post.content) {
      return;
    }
    if (ctx?.ui && typeof ctx.ui.setStatus === "function") {
      ctx.ui.setStatus(
        STATUS_EVENT_KEY,
        JSON.stringify({
          kind: "file_changed",
          toolCallId,
          diffPath: rec.absPath,
          diffOld: rec.pre.content,
          diffNew: post.content,
          preImageState: rec.pre.state,
        }),
      );
    }
  });
}

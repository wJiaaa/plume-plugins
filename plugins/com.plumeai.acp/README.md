# ACP CLI Engines (`com.plumeai.acp`)

Plume v2.3 trusted direct-execution external engine plugin (`execution: "direct"`) integrating five fixed Agent Client Protocol (ACP) CLI engines through `pkg/enginekit` and `pkg/acpkit`:

| Engine ID | CLI Binary | Launch Arguments | Key Capabilities |
| :--- | :--- | :--- | :--- |
| `antigravity` | `agy` (`>= 1.5.22`) | `acp --process-per-session --disable-telemetry` | Native tools (all 8 groups), Plan/Auto modes, steer, fork, `/compact`, isolated probe, manual quota meter, `#3501` verification card |
| `gemini` | `gemini` (`>= 0.68.0`) | `--acp --approval-mode default` (`NO_BROWSER=true`) | `@path` `resource_link`, step approvals, `keepsEverySession=true` (synthetic default model hot-replaced on turn 1), `/auth` guidance |
| `opencode` | `opencode` | `acp` (`OPENCODE_CLIENT=acp`, `OPENCODE_ENABLE_QUESTION_TOOL=false`) | Build/Plan modes, `@path` `resource_link`, fork, `/compact`, child session updates, compaction/retry metadata |
| `kiro` | `kiro-cli` | `acp --agent-engine=v3 --auth-method=cli` | `whoami` JSON preflight, explicit `autopilot: off` outside Auto mode, `effortLevel`, `_kiro/session/compact`, subtask routing, real-window context estimates |
| `qwen` | `qwen` | `--acp` | `set_config_option("model")` only, explicit `default` mode on Ask, `user_question` → `AskHuman` with `answers`, `/compress`, `craft/drainMidTurnQueue`, `parentToolCallId` routing |

## Architecture Highlights

- **Direct Execution & Single Process Tree**: Spawns CLI subprocesses directly via `enginekit.SpawnDirectProcess` (no `process.stdio` capability or host sandbox indirection) while sharing Plume's `DirectLauncher` process group for atomic cleanup.
- **Built-in MCP Stdio Bridge**: Passing `--plume-mcp-stdio-bridge` enters `enginekit.RunMCPStdioBridge` so CLIs that do not support HTTP MCP or MCP-over-ACP can still connect to Plume's loopback MCP bridge.
- **Unified Host Approval**: All permission requests flow through `acpkit.BridgePermission` to Plume's native approval cards; Plume exclusively owns `AlwaysAllow` persistence.
- **Per-Engine Isolation**: Process pools, model catalog caches, CLI version caches, and `session_store` bindings are strictly isolated per `engineID`.
- **Session Lifecycle**: Subscribes to `session.deleted` to close/delete active remote sessions when advertised, while `state.sync` only evicts local memory caches.

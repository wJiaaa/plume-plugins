# Antigravity (ACP) (`com.plumeai.antigravity`)

Plume v2.3 external engine plugin integrating Antigravity CLI (`agy >= 1.5.22`) over ACP via the shared `pkg/acpruntime` runtime.

## Highlights

- **Direct Launch & Isolated Probes**: Runs `agy acp --process-per-session --disable-telemetry` with `AGY_CLI_DISABLE_AUTO_UPDATE=true`, version gate `>= 1.5.22`, and isolated `--gemini-dir` probe/oneshot seeding.
- **Full Native Capabilities**: Supports all 8 native tool groups, Plan/Auto modes, in-turn concurrent steering, `session/fork`, `/compact`, subagent timeline relaying, and opt-in SSE stall auto-recovery guarded by turn/transport background-task tracking.
- **#3501 Verification & Quota Telemetry**: Validates Google `#3501` verification URLs against a strict origin/path/query allowlist and provides a sidebar `rail_meter` quota ring with 5-minute cooldown auto-refresh plus instant manual refresh.

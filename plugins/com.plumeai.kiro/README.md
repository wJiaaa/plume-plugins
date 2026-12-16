# Kiro CLI (ACP) (`com.plumeai.kiro`)

Plume v2.3 external engine plugin integrating Kiro CLI (`kiro-cli acp --agent-engine=v3 --auth-method=cli`) via the shared `pkg/acpruntime` runtime.

## Highlights

- **Non-Blocking Auth Gate**: Runs `kiro-cli whoami --format json` (first-line JSON check) before `--list-models` so unauthenticated environments fail fast without popping a browser window.
- **Explicit Autopilot Safety**: Never calls `session/set_mode` (which selects Kiro agents and resets model); instead sets `autopilot: on|off` explicitly according to Plume's permission mode.
- **Native Compaction & Telemetry**: Uses `_kiro/session/compact`, routes `_meta.kiro.agentSubtaskId` tool events into subagent cards, and converts `usagePercentage` only when a real context window is known.

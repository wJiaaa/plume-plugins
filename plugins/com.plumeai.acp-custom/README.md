# Custom ACP (`com.plumeai.acp-custom`)

Plume v2.13 external engine plugin for connecting any standard **Agent Client Protocol (ACP)** CLI agent without waiting for a dedicated plugin.

## Highlights

- **Bring Your Own ACP CLI**: Configure any ACP-speaking binary or absolute path (for example `dsh --profile acp`, `commandcode acp`, or an internal ACP agent) with custom arguments, safe environment variables, and optional `authMethodId`.
- **Shared Pool & Full ACP Lifecycle**: Reuses `acpkit.SharedServerPool` per workspace, supports `session/resume` & `session/load`, native `session/fork`, three-tier MCP negotiation (`HTTP > ACP > Go Stdio Bridge`), step approval cards, and interactive elicitations.
- **Safety Guardrails**: Arguments are tokenized without invoking a shell; dangerous injection environment variables (`DYLD_*`, `LD_*`, `NODE_OPTIONS`, `BASH_ENV`, etc.) are rejected at validation time.
- **Configurable Compaction**: Supports custom compaction slash commands (such as `/compact` or `/compress`) and opt-in pre-turn auto-compaction at a configurable context usage threshold (default 90%).

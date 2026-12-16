# OpenCode (ACP) (`com.plumeai.opencode`)

Plume v2.3 external engine plugin integrating OpenCode CLI (`opencode acp`) via the shared `pkg/acpruntime` runtime.

## Highlights

- **Direct Launch**: Runs `opencode acp` with `OPENCODE_CLIENT=acp` and `OPENCODE_ENABLE_QUESTION_TOOL=false`, advertising `opencode/child-session-updates`.
- **Full ACP Workflows**: Supports Build/Plan mode switching, `/compact`, native `session/fork`, isolated oneshot/auto-title runs, and workspace-bounded `@path` `resource_link` mentions.
- **Child Session & Metadata Translation**: Routes child sessions while stripping duplicate `"${title}: "` prefixes, skips `_meta.isReplay` frames, and surfaces `opencode/compaction` and `opencode/retry` metadata.
- **Clean Probe Hygiene**: Deletes temporary probe sessions after model discovery when advertised.

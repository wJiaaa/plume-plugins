# Gemini CLI (ACP) (`com.plumeai.gemini`)

Plume v2.3 external engine plugin integrating Google Gemini CLI (`gemini >= 0.68.0`) over ACP via the shared `pkg/acpruntime` runtime.

## Highlights

- **Direct Launch**: Runs `gemini --acp --approval-mode default` with `NO_BROWSER=true` and version gate `>= 0.68.0`.
- **Zero Spurious Sessions**: Honors `keepsEverySession=true` by returning a synthetic default model until turn 1 `session/new` hot-replaces the live model list.
- **Safe `@path` Mentions**: Converts validated workspace-bounded `@path` mentions into ACP `resource_link` blocks.
- **Auth & Rate-Limit Diagnostics**: Detects stdout OAuth URL hijacking, 401/permission errors, and 429 rate limits with actionable `/auth` guidance.

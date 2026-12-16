# Qwen Code (ACP) (`com.plumeai.qwen`)

Plume v2.3 external engine plugin integrating Qwen Code CLI (`qwen --acp`) via the shared `pkg/acpruntime` runtime.

## Highlights

- **Config-Option Model Control**: Never invokes legacy `session/set_model` (avoiding side effects on `~/.qwen/settings.json`); always uses `session/set_config_option("model")` and explicitly sends `"default"` mode in Ask permission mode.
- **Interactive Questions**: Translates Qwen `user_question` permission prompts into native Plume `AskHuman` cards and returns structured `answers` alongside `proceed_once`.
- **Clean Event Routing**: Filters empty `_meta.phase == "preparing"` placeholders, routes `_meta.parentToolCallId` tool calls into subagent timelines, supports `/compress`, and handles `craft/drainMidTurnQueue` and `_qwencode/start_turn`.
- **Zero Spurious Sessions**: Honors `keepsEverySession=true` using `--version` and `--list-models` (`>= 1.0.0`, filtering truncated IDs) with turn-1 live hot replacement.

package magpie

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestReadInstructionsBOMAndTruncation(t *testing.T) {
	dir := t.TempDir()
	text, trunc, err := ReadInstructions(dir)
	if err != nil || text != "" || trunc {
		t.Fatalf("missing AGENTS.md should return empty: text=%q trunc=%v err=%v", text, trunc, err)
	}

	if err := os.WriteFile(InstructionsPath(dir), []byte("\xef\xbb\xbf  Shared Rules  \n"), 0o600); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}
	text, trunc, err = ReadInstructions(dir)
	if err != nil || trunc || text != "Shared Rules" {
		t.Fatalf("got text=%q trunc=%v err=%v", text, trunc, err)
	}

	oversize := strings.Repeat("a", MaxInstructionsBytes+128)
	if err := os.WriteFile(InstructionsPath(dir), []byte(oversize), 0o600); err != nil {
		t.Fatalf("write oversize AGENTS.md: %v", err)
	}
	text, trunc, err = ReadInstructions(dir)
	if err != nil || !trunc || len(text) != MaxInstructionsBytes {
		t.Fatalf("expected truncation to %d bytes, got len=%d trunc=%v err=%v", MaxInstructionsBytes, len(text), trunc, err)
	}
}

func decodeContextPatch(t *testing.T, raw json.RawMessage) pluginapi.ModelContextPatch {
	t.Helper()
	var patch pluginapi.ModelContextPatch
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&patch); err != nil {
		t.Fatalf("decode patch %s: %v", raw, err)
	}
	if err := patch.Validate(); err != nil {
		t.Fatalf("invalid patch: %v", err)
	}
	return patch
}

func TestApplyInstructionsPatchUpsertsOwnSection(t *testing.T) {
	resp, err := ApplyInstructionsPatch(json.RawMessage(`{"sessionId":"s1"}`), "Global \x00Magpie Rule")
	if err != nil {
		t.Fatalf("ApplyInstructionsPatch failed: %v", err)
	}
	patch := decodeContextPatch(t, resp.Patch)
	if len(patch.Upsert) != 1 || len(patch.Remove) != 0 {
		t.Fatalf("unexpected patch: %+v", patch)
	}
	got := patch.Upsert[0]
	if got.Key != InstructionsSectionID || got.Lifetime != pluginapi.ContextLifetimeEpoch || !strings.Contains(got.Text, "Global Magpie Rule") {
		t.Fatalf("unexpected contribution: %+v", got)
	}

	// 无指令且无旧段时应返回空补丁（no-op）。
	noop, err := ApplyInstructionsPatch(json.RawMessage(`{}`), "")
	if err != nil || len(noop.Patch) != 0 {
		t.Fatalf("expected empty patch on empty instructions, got patch=%s err=%v", string(noop.Patch), err)
	}
}

func TestApplyInstructionsPatchSplitsLongTextAndRemovesStaleSections(t *testing.T) {
	long := strings.TrimSpace(strings.Repeat("第一条规则：保持简洁。\n", MaxInstructionsBytes/34))
	resp, err := ApplyInstructionsPatch(json.RawMessage(`{"ownSections":[{"key":"instructions","bytes":1},{"key":"instructions.9","bytes":1}]}`), long)
	if err != nil {
		t.Fatalf("ApplyInstructionsPatch long: %v", err)
	}
	patch := decodeContextPatch(t, resp.Patch)
	var joined strings.Builder
	for _, c := range patch.Upsert {
		joined.WriteString(c.Text)
	}
	if len(patch.Upsert) < 4 || !strings.Contains(joined.String(), long) || joined.Len() > 32*1024 {
		t.Fatalf("split lost content or exceeded budget: chunks=%d bytes=%d", len(patch.Upsert), joined.Len())
	}
	if len(patch.Remove) != 1 || patch.Remove[0] != "instructions.9" {
		t.Fatalf("expected stale section removed, got %+v", patch.Remove)
	}

	// 指令清空后移除全部旧段。
	cleared, err := ApplyInstructionsPatch(json.RawMessage(`{"ownSections":[{"key":"instructions","bytes":1}]}`), "")
	if err != nil {
		t.Fatalf("ApplyInstructionsPatch clear: %v", err)
	}
	if got := decodeContextPatch(t, cleared.Patch); len(got.Upsert) != 0 || len(got.Remove) != 1 || got.Remove[0] != InstructionsSectionID {
		t.Fatalf("unexpected clear patch: %+v", got)
	}
}

func TestReadMCPServersTypedParsingAndSanitizedFailures(t *testing.T) {
	dir := t.TempDir()

	// 缺失文件返回空切片 + ok=true（允许清空）。
	specs, ok, warns := ReadMCPServers(dir)
	if !ok || len(specs) != 0 || len(warns) != 0 {
		t.Fatalf("missing mcp.json got specs=%v ok=%v warns=%v", specs, ok, warns)
	}

	// 合法混合 stdio/http/sse 与单条非法隔离。
	mcpJSON := "\xef\xbb\xbf" + `{
  "mcpServers": {
    "local": {
      "command": "node",
      "args": ["server.js"],
      "env": {"FOO": "bar"}
    },
    "remote-http": {
      "type": "streamable-http",
      "url": "https://mcp.example.com/rpc",
      "headers": {"X-Test": "1"},
      "disabled": true
    },
    "remote-sse": {
      "type": "sse",
      "url": "http://127.0.0.1:9000/sse",
      "trustReadOnly": true
    },
    "broken-entry": {
      "type": "http",
      "url": "file:///etc/passwd"
    }
  }
}`
	if err := os.WriteFile(MCPConfigPath(dir), []byte(mcpJSON), 0o600); err != nil {
		t.Fatalf("write mcp.json: %v", err)
	}
	specs, ok, warns = ReadMCPServers(dir)
	if !ok {
		t.Fatalf("expected ok=true, warns=%v", warns)
	}
	if len(specs) != 3 {
		t.Fatalf("expected 3 valid servers (skipping 1 broken), got %d: %+v", len(specs), specs)
	}
	if len(warns) != 1 {
		t.Fatalf("expected 1 warning for broken-entry, got %v", warns)
	}
	if specs[0].Name != "local" || specs[0].Transport != "stdio" || specs[0].Command != "node" {
		t.Fatalf("unexpected stdio spec: %+v", specs[0])
	}
	if specs[1].Name != "remote-http" || specs[1].Transport != "http" || specs[1].Enabled == nil || *specs[1].Enabled {
		t.Fatalf("unexpected http spec: %+v", specs[1])
	}
	if specs[2].Name != "remote-sse" || specs[2].Transport != "sse" || !specs[2].TrustReadOnly {
		t.Fatalf("unexpected sse spec: %+v", specs[2])
	}

	// 损坏 JSON 返回 ok=false 且不得在告警中泄露文件中的敏感值。
	if err := os.WriteFile(MCPConfigPath(dir), []byte(`{"token":"secret-do-not-log",broken`), 0o600); err != nil {
		t.Fatalf("write corrupt mcp.json: %v", err)
	}
	specs, ok, warns = ReadMCPServers(dir)
	if ok || specs != nil || len(warns) == 0 {
		t.Fatalf("expected ok=false for corrupt mcp.json, got ok=%v specs=%v warns=%v", ok, specs, warns)
	}
	for _, w := range warns {
		if strings.Contains(w, "secret-do-not-log") {
			t.Fatalf("warning leaked file contents: %s", w)
		}
	}
}

func TestCountSkillsSupportsSymlinkedSkillDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(SkillsDir(dir), 0o700); err != nil {
		t.Fatalf("mkdir skills: %v", err)
	}
	realSkill := filepath.Join(dir, "real-skill")
	if err := os.MkdirAll(realSkill, 0o700); err != nil {
		t.Fatalf("mkdir real-skill: %v", err)
	}
	if err := os.WriteFile(filepath.Join(realSkill, "SKILL.md"), []byte("# Skill\n"), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
	if err := os.Symlink(realSkill, filepath.Join(SkillsDir(dir), "linked-skill")); err != nil {
		t.Fatalf("symlink skill: %v", err)
	}
	if got := CountSkills(dir); got != 1 {
		t.Fatalf("CountSkills = %d, want 1", got)
	}
}

package magpie

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

func TestApplyInstructionsPatchInsertsBeforeConventions(t *testing.T) {
	inPayload, _ := json.Marshal(modelContextPayload{
		Sections: []promptSection{
			{ID: "identity", Category: "identity", Text: "ID"},
			{ID: "project", Category: "conventions", Text: "Project Rules"},
		},
	})

	resp, err := ApplyInstructionsPatch(inPayload, "Global Magpie Rule")
	if err != nil {
		t.Fatalf("ApplyInstructionsPatch failed: %v", err)
	}
	var patch modelContextPatch
	if err := json.Unmarshal(resp.Patch, &patch); err != nil {
		t.Fatalf("unmarshal patch: %v", err)
	}
	if len(patch.Sections) != 3 {
		t.Fatalf("sections len = %d, want 3", len(patch.Sections))
	}
	if patch.Sections[0].ID != "identity" || patch.Sections[1].ID != InstructionsSectionID || patch.Sections[2].ID != "project" {
		t.Fatalf("unexpected section order: %+v", patch.Sections)
	}
	if patch.Sections[1].Category != "instructions" || !strings.Contains(patch.Sections[1].Text, "Global Magpie Rule") {
		t.Fatalf("unexpected magpie section: %+v", patch.Sections[1])
	}

	// 无指令且无旧段时应返回空补丁（no-op）。
	noop, err := ApplyInstructionsPatch(inPayload, "")
	if err != nil || len(noop.Patch) != 0 {
		t.Fatalf("expected empty patch on empty instructions, got patch=%s err=%v", string(noop.Patch), err)
	}

	// 无项目约定时应追加到末尾。
	noConvPayload, _ := json.Marshal(modelContextPayload{
		Sections: []promptSection{{ID: "identity", Category: "identity", Text: "ID"}},
	})
	tailResp, err := ApplyInstructionsPatch(noConvPayload, "Rule")
	if err != nil {
		t.Fatalf("ApplyInstructionsPatch tail: %v", err)
	}
	var tailPatch modelContextPatch
	if err := json.Unmarshal(tailResp.Patch, &tailPatch); err != nil {
		t.Fatalf("unmarshal tail patch: %v", err)
	}
	if len(tailPatch.Sections) != 2 || tailPatch.Sections[1].ID != InstructionsSectionID {
		t.Fatalf("expected section appended at tail: %+v", tailPatch.Sections)
	}
}

func TestApplyInstructionsPatchUsesDeltaOnTruncatedFallback(t *testing.T) {
	truncPayload, _ := json.Marshal(modelContextPayload{
		InputTruncated: true,
		SectionsMeta: []sectionMeta{
			{ID: "identity", Category: "identity"},
			{ID: InstructionsSectionID, Category: "instructions"},
		},
	})

	resp, err := ApplyInstructionsPatch(truncPayload, "Truncated Safe Rule")
	if err != nil {
		t.Fatalf("ApplyInstructionsPatch truncated failed: %v", err)
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(resp.Patch, &rawMap); err != nil {
		t.Fatalf("unmarshal raw patch: %v", err)
	}
	if _, hasFullSections := rawMap["sections"]; hasFullSections {
		t.Fatalf("truncated fallback must NEVER emit top-level sections replacement: %s", string(resp.Patch))
	}
	var delta modelContextDeltaPatch
	if err := json.Unmarshal(resp.Patch, &delta); err != nil {
		t.Fatalf("unmarshal delta patch: %v", err)
	}
	if len(delta.RemoveSections) != 1 || delta.RemoveSections[0] != InstructionsSectionID ||
		len(delta.AddSections) != 1 || delta.AddSections[0].ID != InstructionsSectionID ||
		!strings.Contains(delta.AddSections[0].Text, "Truncated Safe Rule") {
		t.Fatalf("unexpected truncated delta patch: %+v", delta)
	}

	// 空指令且 sectionsMeta 含有旧段时仅移除旧段、不覆盖宿主段。
	clearResp, err := ApplyInstructionsPatch(truncPayload, "")
	if err != nil {
		t.Fatalf("ApplyInstructionsPatch truncated clear failed: %v", err)
	}
	var clearDelta modelContextDeltaPatch
	if err := json.Unmarshal(clearResp.Patch, &clearDelta); err != nil {
		t.Fatalf("unmarshal clear delta: %v", err)
	}
	if len(clearDelta.RemoveSections) != 1 || clearDelta.RemoveSections[0] != InstructionsSectionID || len(clearDelta.AddSections) != 0 {
		t.Fatalf("unexpected truncated clear delta: %+v", clearDelta)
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

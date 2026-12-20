package magpie

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestAgentFilesUsesLibrarySchemaAndTildePaths(t *testing.T) {
	home := filepath.Join(string(filepath.Separator), "home", "tester")
	dataDir := filepath.Join(home, ".plume-mygo", "plugin-data", PluginID)

	files, err := AgentFiles(dataDir, home)
	if err != nil {
		t.Fatalf("AgentFiles failed: %v", err)
	}

	script := files["plume.agent.js"]
	for _, want := range []string{
		`"id": "plume"`,
		`"name": "Plume"`,
		`"dir": "~/.plume-mygo/plugin-data/com.plumeai.magpie"`,
		`"config": "~/.plume-mygo/plugin-data/com.plumeai.magpie/credentials.json"`,
		`"model": "defaultModel"`,
		`"prefix": "magpie/"`,
		`"instructions": "~/.plume-mygo/plugin-data/com.plumeai.magpie/AGENTS.md"`,
		`"mcp": "~/.plume-mygo/plugin-data/com.plumeai.magpie/mcp.json"`,
		`"mcpFormat": "claude"`,
		`"skills": "~/.plume-mygo/plugin-data/com.plumeai.magpie/skills"`,
		`"magpie.baseUrl": gateway.url`,
		`"magpie.apiKey": gateway.key`,
		`"magpie.models": models`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("plume.agent.js missing %s:\n%s", want, script)
		}
	}

	var pkg struct {
		Name   string            `json:"name"`
		Magpie map[string]string `json:"magpie"`
	}
	if err := json.Unmarshal([]byte(files["package.json"]), &pkg); err != nil {
		t.Fatalf("parse agent package.json: %v", err)
	}
	if pkg.Name != "@magpie-community/agent-plume" || pkg.Magpie["agent"] != "./plume.agent.js" {
		t.Fatalf("unexpected agent package.json: %+v", pkg)
	}

	// 非家目录路径保持原绝对路径不误写 ~。
	outside := filepath.Join(string(filepath.Separator), "srv", "plume-data", PluginID)
	outFiles, err := AgentFiles(outside, home)
	if err != nil {
		t.Fatalf("AgentFiles outside home: %v", err)
	}
	if !strings.Contains(outFiles["plume.agent.js"], `"dir": "/srv/plume-data/com.plumeai.magpie"`) {
		t.Fatalf("expected absolute path outside home, got:\n%s", outFiles["plume.agent.js"])
	}
}

func TestSetupAgentIdempotentAndEnforces0600Credentials(t *testing.T) {
	dir := t.TempDir()
	agentDir, err := SetupAgent(dir, dir)
	if err != nil {
		t.Fatalf("SetupAgent failed: %v", err)
	}
	if agentDir != AgentDir(dir) {
		t.Fatalf("agentDir = %q, want %q", agentDir, AgentDir(dir))
	}

	if st, err := os.Stat(SkillsDir(dir)); err != nil || !st.IsDir() {
		t.Fatalf("expected skills dir to be created: err=%v", err)
	}

	credPath := CredentialsPath(dir)
	if runtime.GOOS != "windows" {
		info, err := os.Stat(credPath)
		if err != nil {
			t.Fatalf("stat credentials.json: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("credentials.json perm = %o, want 0600", perm)
		}
		// 人为放宽权限后再次 SetupAgent 应收紧为 0600。
		if err := os.Chmod(credPath, 0o644); err != nil {
			t.Fatalf("chmod 0644: %v", err)
		}
	}

	scriptPath := filepath.Join(agentDir, "plume.agent.js")
	beforeInfo, err := os.Stat(scriptPath)
	if err != nil {
		t.Fatalf("stat plume.agent.js: %v", err)
	}
	time.Sleep(20 * time.Millisecond)

	if _, err := SetupAgent(dir, dir); err != nil {
		t.Fatalf("second SetupAgent failed: %v", err)
	}
	afterInfo, err := os.Stat(scriptPath)
	if err != nil {
		t.Fatalf("stat plume.agent.js after: %v", err)
	}
	if !afterInfo.ModTime().Equal(beforeInfo.ModTime()) {
		t.Fatalf("unchanged plume.agent.js should not be rewritten")
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(credPath)
		if err != nil {
			t.Fatalf("stat credentials.json after: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("credentials.json perm after second SetupAgent = %o, want 0600", perm)
		}
	}
}

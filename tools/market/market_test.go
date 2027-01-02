package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestSignManifestV2AndVerify(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("keygen: %v", err)
	}
	raw := []byte(`{"manifestVersion":2,"id":"com.example.demo"}` + "\n")
	sigRaw, err := signManifestV2(raw, "plume-official-v2", priv)
	if err != nil {
		t.Fatalf("signManifestV2: %v", err)
	}
	var sf signatureFile
	if err := json.Unmarshal(sigRaw, &sf); err != nil {
		t.Fatalf("unmarshal sig: %v", err)
	}
	if sf.Alg != "Ed25519" || sf.KeyID != "plume-official-v2" {
		t.Fatalf("unexpected sig header: %+v", sf)
	}
	sigBytes, err := base64.StdEncoding.DecodeString(sf.Sig)
	if err != nil {
		t.Fatalf("decode sig: %v", err)
	}
	msg := append([]byte(pluginapi.ManifestSignatureDomainV2), raw...)
	if !ed25519.Verify(pub, msg, sigBytes) {
		t.Fatal("Ed25519 signature did not verify with ManifestSignatureDomainV2")
	}
}

func TestDeterministicPackAndFingerprintIgnoresManifestSig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"id":"a"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	arc1 := filepath.Join(t.TempDir(), "a1.tgz")
	b1, err := packStageDir(dir, arc1, "packages/a/1.0.0/any.tgz")
	if err != nil {
		t.Fatal(err)
	}
	arc2 := filepath.Join(t.TempDir(), "a2.tgz")
	b2, err := packStageDir(dir, arc2, "packages/a/1.0.0/any.tgz")
	if err != nil {
		t.Fatal(err)
	}
	if b1.SHA256 != b2.SHA256 || b1.Size != b2.Size || b1.Fingerprint != b2.Fingerprint {
		t.Fatalf("packing not deterministic: b1=%+v b2=%+v", b1, b2)
	}

	// 添加 manifest.sig 后归档 sha256 改变，但内容指纹必须保持一致以支持未签 PR 预检。
	if err := os.WriteFile(filepath.Join(dir, "manifest.sig"), []byte(`{"alg":"Ed25519","keyId":"k","sig":"x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	arc3 := filepath.Join(t.TempDir(), "a3.tgz")
	b3, err := packStageDir(dir, arc3, "packages/a/1.0.0/any.tgz")
	if err != nil {
		t.Fatal(err)
	}
	if b3.Fingerprint != b1.Fingerprint {
		t.Fatalf("fingerprint should ignore manifest.sig: got %s want %s", b3.Fingerprint, b1.Fingerprint)
	}
	if b3.SHA256 == b1.SHA256 {
		t.Fatal("archive sha256 should change when manifest.sig is added")
	}
}

func TestCheckNoLocalReplace(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.mod")
	if err := os.WriteFile(good, []byte("module example.com/p\n\ngo 1.22.0\n\nrequire github.com/wJiaaa/plume/pkg v1.0.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkNoLocalReplace(good); err != nil {
		t.Fatalf("valid go.mod rejected: %v", err)
	}

	bad := filepath.Join(dir, "bad.mod")
	if err := os.WriteFile(bad, []byte("module example.com/p\n\ngo 1.22.0\n\nreplace github.com/wJiaaa/plume/pkg => ../../pkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkNoLocalReplace(bad); err == nil || !strings.Contains(err.Error(), "replace") {
		t.Fatalf("expected local replace error, got %v", err)
	}
}

func TestCheckImmutability(t *testing.T) {
	live := &RegistryV2{
		RegistryVersion: 2,
		Entries: []RegistryV2Entry{{
			ID:      "com.plumeai.antigravity",
			Version: "0.1.0",
			Builds: map[string]RegistryV2Build{
				"darwin-arm64": {Fingerprint: "aaa"},
			},
		}},
	}
	same := RegistryV2Entry{
		ID:      "com.plumeai.antigravity",
		Version: "0.1.0",
		Builds: map[string]RegistryV2Build{
			"darwin-arm64": {Fingerprint: "aaa"},
		},
	}
	if errs := checkImmutability(live, same); len(errs) != 0 {
		t.Fatalf("unchanged fingerprint should pass: %v", errs)
	}
	changed := RegistryV2Entry{
		ID:      "com.plumeai.antigravity",
		Version: "0.1.0",
		Builds: map[string]RegistryV2Build{
			"darwin-arm64": {Fingerprint: "bbb"},
		},
	}
	if errs := checkImmutability(live, changed); len(errs) != 1 {
		t.Fatalf("changed fingerprint at same version must fail: %v", errs)
	}
	bumped := RegistryV2Entry{
		ID:      "com.plumeai.antigravity",
		Version: "0.1.1",
		Builds: map[string]RegistryV2Build{
			"darwin-arm64": {Fingerprint: "bbb"},
		},
	}
	if errs := checkImmutability(live, bumped); len(errs) != 0 {
		t.Fatalf("bumped version should pass: %v", errs)
	}
}

func TestCheckPluginI18n(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "messages.go"), []byte("package p\nvar msg = \"允许词表中文\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package p\n// 注释中文没关系\nvar ok = \"hello\"\nvar bad = \"硬编码中文\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	vs, err := checkPluginI18n(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 1 || vs[0].File != "main.go" || vs[0].Line != 4 {
		t.Fatalf("unexpected i18n violations: %+v", vs)
	}
}

func TestValidateV22ManifestAndPkgModule(t *testing.T) {
	root := t.TempDir()
	sha := strings.Repeat("a", 64)
	catRaw := `{
  "registryVersion": 2,
  "name": "test-market",
  "description": "test",
  "owner": {"name": "test", "url": "https://example.com"},
  "entries": [
    {"id": "com.example.eng22", "kind": "plugin", "source": "./plugins/com.example.eng22"}
  ]
}`
	if err := os.WriteFile(filepath.Join(root, "catalog.json"), []byte(catRaw), 0o644); err != nil {
		t.Fatal(err)
	}

	plugDir := filepath.Join(root, "plugins", "com.example.eng22")
	if err := os.MkdirAll(plugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	v22Manifest := `{
  "manifestVersion": 2,
  "id": "com.example.eng22",
  "version": "1.0.0",
  "displayName": "Engine v2.2",
  "description": "v2.2 engine test",
  "api": {"major": 2, "minMinor": 15, "maxMinor": 15},
  "runtime": "native-bin",
  "artifacts": {
    "darwin-arm64": {"path": "bin/darwin-arm64/plugin", "sha256": "` + sha + `"}
  },
  "engines": [
    {
      "id": "ext-eng",
      "displayName": "External Engine",
      "description": "v2.2 capabilities",
      "icon": "terminal",
      "modelMode": "own_models",
      "capabilities": {
        "compact": true,
        "autoTitle": true,
        "oneshotText": true,
        "revert": true,
        "fork": true,
        "steer": true,
        "cwdCommands": true,
        "mcpBridge": true,
        "nativeSubagents": true,
        "contextEstimate": true,
        "approvalGranularity": "step"
      },
      "nativeTools": ["fs", "shell", "search"]
    }
  ],
  "capabilities": [
    {
      "name": "process.stdio",
      "binaries": ["demo-cli"],
      "searchHints": [
        {"root": "HOME", "subpath": ".demo/bin"},
        {"root": "PATH"}
      ]
    }
  ]
}`
	if err := os.WriteFile(filepath.Join(plugDir, "manifest.json"), []byte(v22Manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugDir, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugDir, "go.mod"), []byte("module example.com/eng22\n\ngo 1.22.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	pkgDir := filepath.Join(root, "pkg")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "go.mod"), []byte("module github.com/wJiaaa/plume-plugins/pkg\n\ngo 1.22.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	problems, _, count, err := validateRepository(root, false)
	if err != nil {
		t.Fatalf("validateRepository err: %v", err)
	}
	if len(problems) != 0 || count != 1 {
		t.Fatalf("expected clean v2.2 repo, got count=%d problems=%v", count, problems)
	}

	// 验证 collectTestTargets 自动覆盖 pkg 模块。
	cat, err := loadSourceCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	targets := collectTestTargets(root, cat)
	var names []string
	for _, tgt := range targets {
		names = append(names, tgt.name)
	}
	if len(names) != 3 || names[0] != "tools/market" || names[1] != "pkg" || names[2] != "plugins/com.example.eng22" {
		t.Fatalf("unexpected test targets: %v", names)
	}

	// pkg/go.mod 包含本地 replace 时必须被校验拦截。
	badPkgMod := "module github.com/wJiaaa/plume-plugins/pkg\n\ngo 1.22.0\n\nreplace github.com/wJiaaa/plume/pkg => ../../plume/pkg\n"
	if err := os.WriteFile(filepath.Join(pkgDir, "go.mod"), []byte(badPkgMod), 0o644); err != nil {
		t.Fatal(err)
	}
	problems, _, _, err = validateRepository(root, false)
	if err != nil {
		t.Fatalf("validateRepository err: %v", err)
	}
	if len(problems) == 0 || !strings.Contains(strings.Join(problems, "\n"), "replace") {
		t.Fatalf("expected pkg local replace rejected, got %v", problems)
	}

	// 恢复 pkg/go.mod 并验证非法 v2.2 SearchHints 被拦截。
	if err := os.WriteFile(filepath.Join(pkgDir, "go.mod"), []byte("module github.com/wJiaaa/plume-plugins/pkg\n\ngo 1.22.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	badHintManifest := strings.Replace(v22Manifest, `".demo/bin"`, `"../etc"`, 1)
	if err := os.WriteFile(filepath.Join(plugDir, "manifest.json"), []byte(badHintManifest), 0o644); err != nil {
		t.Fatal(err)
	}
	problems, _, _, err = validateRepository(root, false)
	if err != nil {
		t.Fatalf("validateRepository err: %v", err)
	}
	if len(problems) == 0 {
		t.Fatal("expected invalid v2.2 searchHints traversal rejected")
	}

	// 验证仓库真实的 pkg/ 目录完全通过 i18n 与零本地 replace 校验。
	realPkgDir := filepath.Join("..", "..", "pkg")
	if _, statErr := os.Stat(filepath.Join(realPkgDir, "go.mod")); statErr == nil {
		if vio, ierr := checkPluginI18n(realPkgDir); ierr != nil || len(vio) > 0 {
			t.Fatalf("real pkg/ failed i18n check: err=%v violations=%+v", ierr, vio)
		}
		if err := checkNoLocalReplace(filepath.Join(realPkgDir, "go.mod")); err != nil {
			t.Fatalf("real pkg/go.mod failed replace check: %v", err)
		}
	}
}

func TestWriteBuildMetaUsesPerManifestAPIVersion(t *testing.T) {
	cases := []struct {
		name string
		api  pluginapi.VersionRange
		want string
	}{
		{name: "v2.0", api: pluginapi.VersionRange{Major: 2, MinMinor: 0, MaxMinor: 0}, want: "2.0.0"},
		{name: "v2.1", api: pluginapi.VersionRange{Major: 2, MinMinor: 1, MaxMinor: 1}, want: "2.1.0"},
		{name: "v2.2", api: pluginapi.VersionRange{Major: 2, MinMinor: 0, MaxMinor: 2}, want: "2.2.0"},
		{name: "v2.3", api: pluginapi.VersionRange{Major: 2, MinMinor: 3, MaxMinor: 3}, want: "2.3.0"},
		{name: "v2.11", api: pluginapi.VersionRange{Major: 2, MinMinor: 11, MaxMinor: 11}, want: "2.11.0"},
		{name: "v2.15", api: pluginapi.V2_15Range, want: "2.15.0"},
		{name: "fallback", api: pluginapi.VersionRange{}, want: defaultSDKVersion},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			m := pluginapi.Manifest{
				API:     tc.api,
				Runtime: pluginapi.RuntimeNativeBin,
			}
			if err := writeBuildMeta(dir, m); err != nil {
				t.Fatalf("writeBuildMeta: %v", err)
			}
			raw, err := os.ReadFile(filepath.Join(dir, "dist", "build.json"))
			if err != nil {
				t.Fatalf("read build.json: %v", err)
			}
			var meta buildMetaFile
			if err := json.Unmarshal(raw, &meta); err != nil {
				t.Fatalf("unmarshal build.json: %v", err)
			}
			if meta.SDKVersion != tc.want || meta.Runtime != string(pluginapi.RuntimeNativeBin) {
				t.Fatalf("unexpected build meta: got %+v want sdkVersion=%q", meta, tc.want)
			}
		})
	}
}

func TestCheckGoPluginIdentityVersion(t *testing.T) {
	writeFile := func(t *testing.T, path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("literal mismatch fails", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "internal", "p", "plugin.go"), `package p
import "github.com/wJiaaa/plume/pkg/pluginapi"
func initSrv() any { return pluginapi.Identity{ID: "com.example.p", Version: "0.1.0"} }
`)
		if err := checkGoPluginIdentityVersion(dir, "0.1.1"); err == nil || !strings.Contains(err.Error(), "0.1.0") {
			t.Fatalf("expected version mismatch error, got %v", err)
		}
	})

	t.Run("const match passes and mismatch fails", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "internal", "p", "plugin.go"), `package p
import "github.com/wJiaaa/plume/pkg/pluginapi"
const PluginVersion = "0.2.0"
func initSrv() any { return pluginapi.Identity{ID: "com.example.p", Version: PluginVersion} }
`)
		if err := checkGoPluginIdentityVersion(dir, "0.2.0"); err != nil {
			t.Fatalf("expected matching const version to pass, got %v", err)
		}
		if err := checkGoPluginIdentityVersion(dir, "0.2.1"); err == nil || !strings.Contains(err.Error(), "0.2.0") {
			t.Fatalf("expected const version mismatch error, got %v", err)
		}
	})

	t.Run("test files ignored", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "internal", "p", "plugin.go"), `package p
import "github.com/wJiaaa/plume/pkg/pluginapi"
func initSrv() any { return pluginapi.Identity{ID: "com.example.p", Version: "1.0.0"} }
`)
		writeFile(t, filepath.Join(dir, "internal", "p", "plugin_test.go"), `package p
import "github.com/wJiaaa/plume/pkg/pluginapi"
func fixture() any { return pluginapi.Identity{ID: "com.example.p", Version: "9.9.9"} }
`)
		if err := checkGoPluginIdentityVersion(dir, "1.0.0"); err != nil {
			t.Fatalf("expected _test.go fixtures to be ignored, got %v", err)
		}
	})
}

func TestValidateV23EngineManifest(t *testing.T) {
	root := t.TempDir()
	sha := strings.Repeat("b", 64)
	catRaw := `{
  "registryVersion": 2,
  "name": "test-market",
  "description": "test",
  "owner": {"name": "test", "url": "https://example.com"},
  "entries": [
    {"id": "com.example.engine23", "kind": "plugin", "source": "./plugins/com.example.engine23"}
  ]
}`
	if err := os.WriteFile(filepath.Join(root, "catalog.json"), []byte(catRaw), 0o644); err != nil {
		t.Fatal(err)
	}
	plugDir := filepath.Join(root, "plugins", "com.example.engine23")
	if err := os.MkdirAll(plugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	v23Manifest := `{
  "manifestVersion": 2,
  "id": "com.example.engine23",
  "version": "0.1.0",
  "displayName": "Engine v2.3",
  "description": "v2.3 external engine test",
  "api": {"major": 2, "minMinor": 15, "maxMinor": 15},
  "runtime": "native-bin",
  "artifacts": {
    "darwin-arm64": {"path": "bin/darwin-arm64/plugin", "sha256": "` + sha + `"}
  },
  "engines": [
    {
      "id": "eng-23",
      "displayName": "Engine 2.3",
      "description": "external engine under unified launcher",
      "icon": "terminal",
      "modelMode": "own_models",
      "capabilities": {
        "mcpBridge": true,
        "approvalGranularity": "step"
      },
      "nativeTools": ["fs", "shell"]
    }
  ]
}`
	if err := os.WriteFile(filepath.Join(plugDir, "manifest.json"), []byte(v23Manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugDir, "README.md"), []byte("# engine23\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugDir, "go.mod"), []byte("module example.com/engine23\n\ngo 1.22.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	problems, _, count, err := validateRepository(root, false)
	if err != nil {
		t.Fatalf("validateRepository err: %v", err)
	}
	if len(problems) != 0 || count != 1 {
		t.Fatalf("expected clean v2.3 engine repo, got count=%d problems=%v", count, problems)
	}

	// 验证构建写回 manifest.json 时无损往返且不写出废弃 execution 字段。
	m, err := readPluginManifest(plugDir)
	if err != nil {
		t.Fatalf("readPluginManifest: %v", err)
	}
	encoded, err := marshalUpdatedManifest(m)
	if err != nil {
		t.Fatalf("marshalUpdatedManifest: %v", err)
	}
	if strings.Contains(string(encoded), `"execution"`) {
		t.Fatalf("manifest roundtrip must not emit legacy execution field: %s", string(encoded))
	}
	if _, err := pluginapi.ParseManifest(encoded); err != nil {
		t.Fatalf("roundtrip ParseManifest failed: err=%v", err)
	}
}

func TestValidateTSXSecurityAndUIAssetsGuard(t *testing.T) {
	writeTSXPluginRepo := func(t *testing.T, files map[string]string, manifestAssets []pluginapi.AssetDigest, slotsJSON string) string {
		t.Helper()
		root := t.TempDir()
		sha := strings.Repeat("c", 64)
		catRaw := `{
  "registryVersion": 2,
  "name": "test-market",
  "description": "test",
  "owner": {"name": "test", "url": "https://example.com"},
  "entries": [
    {"id": "com.example.tsxguard", "kind": "plugin", "source": "./plugins/com.example.tsxguard"}
  ]
}`
		if err := os.WriteFile(filepath.Join(root, "catalog.json"), []byte(catRaw), 0o644); err != nil {
			t.Fatal(err)
		}
		plugDir := filepath.Join(root, "plugins", "com.example.tsxguard")
		if err := os.MkdirAll(filepath.Join(plugDir, "ui"), 0o755); err != nil {
			t.Fatal(err)
		}
		for rel, content := range files {
			full := filepath.Join(plugDir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if manifestAssets == nil {
			var err error
			manifestAssets, err = scanUIAssets(plugDir)
			if err != nil {
				t.Fatal(err)
			}
		}
		assetsJSON, err := json.Marshal(manifestAssets)
		if err != nil {
			t.Fatal(err)
		}
		manifestRaw := `{
  "manifestVersion": 2,
  "id": "com.example.tsxguard",
  "version": "0.1.0",
  "displayName": "TSX Guard Demo",
  "description": "tsx security validation test",
  "api": {"major": 2, "minMinor": 15, "maxMinor": 15},
  "runtime": "native-bin",
  "artifacts": {
    "darwin-arm64": {"path": "bin/darwin-arm64/plugin", "sha256": "` + sha + `", "size": 1}
  },
  "uiSlots": ` + slotsJSON + `,
  "uiAssets": ` + string(assetsJSON) + `
}`
		if err := os.WriteFile(filepath.Join(plugDir, "manifest.json"), []byte(manifestRaw), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(plugDir, "README.md"), []byte("# demo\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(plugDir, "go.mod"), []byte("module example.com/tsxguard\n\ngo 1.22.0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return root
	}

	defaultSlots := `[{"kind":"panel","id":"main","title":"Main","presentation":"tsx","entry":"ui/Panel.tsx"}]`

	t.Run("valid tsx import graph passes", func(t *testing.T) {
		root := writeTSXPluginRepo(t, map[string]string{
			"ui/Panel.tsx": `import { Column, Text } from "mygo/ui"
import { PlumeHost } from "mygo/go"
import { Card } from "./Card"
import type { Copy } from "./i18n"
export default function Panel() { void PlumeHost; return <Column><Card /><Text>ok</Text></Column> }
`,
			"ui/Card.tsx": `import { Text } from "mygo/ui"
import { copyForLocale } from "./i18n"
export function Card() { return <Text>{copyForLocale("en").title}</Text> }
`,
			"ui/i18n.ts": `export interface Copy { title: string }
export function copyForLocale(_: string): Copy { return { title: "Hi" } }
`,
		}, nil, defaultSlots)
		problems, _, _, err := validateRepository(root, false)
		if err != nil {
			t.Fatalf("validateRepository err: %v", err)
		}
		if len(problems) != 0 {
			t.Fatalf("expected valid TSX plugin to pass, got problems=%v", problems)
		}
	})

	t.Run("forbidden mygo/ui imports rejected", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
			want string
		}{
			{
				name: "clipboard",
				src:  `import { Column, clipboard } from "mygo/ui"` + "\nexport default function P() { clipboard.write(\"x\"); return <Column /> }\n",
				want: `"clipboard"`,
			},
			{
				name: "onShortcut",
				src:  `import { Column, onShortcut } from "mygo/ui"` + "\nexport default function P() { onShortcut(\"Left\", () => {}); return <Column /> }\n",
				want: `"onShortcut"`,
			},
			{
				name: "namespace import",
				src:  `import * as UI from "mygo/ui"` + "\nexport default function P() { return <UI.Column /> }\n",
				want: "namespace import",
			},
			{
				name: "mygo/app import",
				src:  `import { quit } from "mygo/app"` + "\nexport default function P() { return null }\n",
				want: `"mygo/app"`,
			},
			{
				name: "internal global",
				src:  `export default function P() { return (__mygo_ui as any) }\n`,
				want: "internal mygo-tsx global",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				root := writeTSXPluginRepo(t, map[string]string{"ui/Panel.tsx": tc.src}, nil, defaultSlots)
				problems, _, _, err := validateRepository(root, false)
				if err != nil {
					t.Fatalf("validateRepository err: %v", err)
				}
				joined := strings.Join(problems, "\n")
				if !strings.Contains(joined, tc.want) {
					t.Fatalf("expected error containing %q, got %v", tc.want, problems)
				}
			})
		}
	})

	t.Run("forbidden JSX tags rejected", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			src  string
			want string
		}{
			{
				name: "iframe",
				src:  `import { Column } from "mygo/ui"` + "\nexport default function P() { return <Column><iframe src=\"https://example.com\" /></Column> }\n",
				want: "<iframe>",
			},
			{
				name: "anchor",
				src:  `import { Column } from "mygo/ui"` + "\nexport default function P() { return <Column><a href=\"https://example.com\">go</a></Column> }\n",
				want: "<a>",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				root := writeTSXPluginRepo(t, map[string]string{"ui/Panel.tsx": tc.src}, nil, defaultSlots)
				problems, _, _, err := validateRepository(root, false)
				if err != nil {
					t.Fatalf("validateRepository err: %v", err)
				}
				joined := strings.Join(problems, "\n")
				if !strings.Contains(joined, tc.want) {
					t.Fatalf("expected error containing %q, got %v", tc.want, problems)
				}
			})
		}
	})

	t.Run("uiAssets sha256 mismatch rejected", func(t *testing.T) {
		src := `import { Text } from "mygo/ui"` + "\nexport default function P() { return <Text>ok</Text> }\n"
		root := writeTSXPluginRepo(t, map[string]string{"ui/Panel.tsx": src}, []pluginapi.AssetDigest{
			{Path: "ui/Panel.tsx", SHA256: strings.Repeat("0", 64), Size: int64(len(src))},
		}, defaultSlots)
		problems, _, _, err := validateRepository(root, false)
		if err != nil {
			t.Fatalf("validateRepository err: %v", err)
		}
		joined := strings.Join(problems, "\n")
		if !strings.Contains(joined, "摘要或大小与磁盘不一致") {
			t.Fatalf("expected digest mismatch error, got %v", problems)
		}
	})

	t.Run("orphan dead TSX asset rejected", func(t *testing.T) {
		root := writeTSXPluginRepo(t, map[string]string{
			"ui/Panel.tsx": `import { Text } from "mygo/ui"` + "\nexport default function P() { return <Text>ok</Text> }\n",
			"ui/Dead.tsx":  `import { Text } from "mygo/ui"` + "\nexport function Dead() { return <Text>unused</Text> }\n",
		}, nil, defaultSlots)
		problems, _, _, err := validateRepository(root, false)
		if err != nil {
			t.Fatalf("validateRepository err: %v", err)
		}
		joined := strings.Join(problems, "\n")
		if !strings.Contains(joined, "ui/Dead.tsx") || !strings.Contains(joined, "孤立死资产") {
			t.Fatalf("expected orphan dead asset error for ui/Dead.tsx, got %v", problems)
		}
	})

	t.Run("undeclared ui source file rejected", func(t *testing.T) {
		panelSrc := `import { Text } from "mygo/ui"` + "\nexport default function P() { return <Text>ok</Text> }\n"
		root := writeTSXPluginRepo(t, map[string]string{
			"ui/Panel.tsx": panelSrc,
			"ui/Extra.ts":  `export const x = 1` + "\n",
		}, []pluginapi.AssetDigest{
			{Path: "ui/Panel.tsx", SHA256: sha256HexBytes([]byte(panelSrc)), Size: int64(len(panelSrc))},
		}, defaultSlots)
		problems, _, _, err := validateRepository(root, false)
		if err != nil {
			t.Fatalf("validateRepository err: %v", err)
		}
		joined := strings.Join(problems, "\n")
		if !strings.Contains(joined, "ui/Extra.ts") || !strings.Contains(joined, "未在 manifest.uiAssets 中声明") {
			t.Fatalf("expected undeclared ui file error, got %v", problems)
		}
	})

	t.Run("removed PlumeChatPane scopeKey prop rejected", func(t *testing.T) {
		panelSrc := `import { PlumeChatPane } from "mygo/go"` + "\nexport default function P() { return <PlumeChatPane scopeKey=\"ops\" /> }\n"
		root := writeTSXPluginRepo(t, map[string]string{
			"ui/Panel.tsx": panelSrc,
		}, []pluginapi.AssetDigest{
			{Path: "ui/Panel.tsx", SHA256: sha256HexBytes([]byte(panelSrc)), Size: int64(len(panelSrc))},
		}, defaultSlots)
		problems, _, _, err := validateRepository(root, false)
		if err != nil {
			t.Fatalf("validateRepository err: %v", err)
		}
		joined := strings.Join(problems, "\n")
		if !strings.Contains(joined, "scopeKey") {
			t.Fatalf("expected removed scopeKey error, got %v", problems)
		}
	})

	t.Run("invalid tool_line targetExpr with logical OR rejected", func(t *testing.T) {
		panelSrc := `import { Text } from "mygo/ui"` + "\nexport default function P() { return <Text>ok</Text> }\n"
		badSlots := `[
    {"kind": "panel", "id": "main", "presentation": "tsx", "entry": "ui/Panel.tsx", "title": "Panel"},
    {"kind": "tool_line", "id": "demo-line", "title": "Demo", "tools": ["demo"], "toolLine": {"tool": "demo", "verb": "Run demo", "targetExpr": "args.a || args.b"}}
  ]`
		root := writeTSXPluginRepo(t, map[string]string{
			"ui/Panel.tsx": panelSrc,
		}, []pluginapi.AssetDigest{
			{Path: "ui/Panel.tsx", SHA256: sha256HexBytes([]byte(panelSrc)), Size: int64(len(panelSrc))},
		}, badSlots)
		problems, _, _, err := validateRepository(root, false)
		if err != nil {
			t.Fatalf("validateRepository err: %v", err)
		}
		joined := strings.Join(problems, "\n")
		if !strings.Contains(joined, "demo-line") || !strings.Contains(joined, "unsafe segment") {
			t.Fatalf("expected invalid tool_line targetExpr error, got %v", problems)
		}
	})
}

func sha256HexBytes(b []byte) string {
	dir, err := os.MkdirTemp("", "sha-helper-*")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	p := filepath.Join(dir, "f")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		panic(err)
	}
	sha, _, err := fileSHA256AndSize(p)
	if err != nil {
		panic(err)
	}
	return sha
}

func TestValidateV212CallbacksObserveDraftsAndVersionGate(t *testing.T) {
	writeRepo := func(t *testing.T, manifestJSON string) string {
		t.Helper()
		root := t.TempDir()
		catRaw := `{
  "registryVersion": 2,
  "name": "test-market",
  "description": "test",
  "owner": {"name": "test", "url": "https://example.com"},
  "entries": [
    {"id": "com.example.v212", "kind": "plugin", "source": "./plugins/com.example.v212"}
  ]
}`
		if err := os.WriteFile(filepath.Join(root, "catalog.json"), []byte(catRaw), 0o644); err != nil {
			t.Fatal(err)
		}
		plugDir := filepath.Join(root, "plugins", "com.example.v212")
		if err := os.MkdirAll(plugDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(plugDir, "manifest.json"), []byte(manifestJSON), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(plugDir, "README.md"), []byte("# v212\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(plugDir, "go.mod"), []byte("module example.com/v212\n\ngo 1.22.0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return root
	}

	sha := strings.Repeat("d", 64)
	validV215 := `{
  "manifestVersion": 2,
  "id": "com.example.v212",
  "version": "0.1.0",
  "displayName": "V212 Demo",
  "description": "v2.15 callbacks and observeDrafts test",
  "api": {"major": 2, "minMinor": 15, "maxMinor": 15},
  "runtime": "native-bin",
  "artifacts": {
    "darwin-arm64": {"path": "bin/darwin-arm64/plugin", "sha256": "` + sha + `"}
  },
  "observe": "all",
  "observeDrafts": true,
  "capabilities": [
    {"name": "session.observe.all"},
    {"name": "sessions.read"},
    {"name": "alarms.manage"}
  ],
  "callbacks": ["alarm.fired", "app.quitting"],
  "events": ["turn.started", "turn.finished"],
  "interceptors": [
    {"hook": "tool.approve", "phase": "before"},
    {"hook": "tool.approve", "phase": "prompt"}
  ]
}`
	problems, _, count, err := validateRepository(writeRepo(t, validV215), false)
	if err != nil {
		t.Fatalf("validateRepository err: %v", err)
	}
	if len(problems) != 0 || count != 1 {
		t.Fatalf("expected clean v2.15 manifest, got count=%d problems=%v", count, problems)
	}

	badCases := []struct {
		name     string
		manifest string
	}{
		{
			name:     "reject_pre_v212_api",
			manifest: strings.Replace(validV215, `"minMinor": 15, "maxMinor": 15`, `"minMinor": 14, "maxMinor": 14`, 1),
		},
		{
			name:     "reject_retired_callback_in_events",
			manifest: strings.Replace(validV215, `"events": ["turn.started", "turn.finished"]`, `"events": ["alarm.fired"]`, 1),
		},
		{
			name:     "reject_missing_callback_capability",
			manifest: strings.Replace(validV215, ",\n    {\"name\": \"alarms.manage\"}", "", 1),
		},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			ps, _, _, err := validateRepository(writeRepo(t, tc.manifest), false)
			if err != nil {
				t.Fatalf("validateRepository err: %v", err)
			}
			if len(ps) == 0 {
				t.Fatalf("expected validation failure for %s", tc.name)
			}
		})
	}
}

func TestValidateToolLineRulesRejectsUnsupportedExpr(t *testing.T) {
	manifestWith := func(expr string) pluginapi.Manifest {
		return pluginapi.Manifest{UISlots: []pluginapi.UISlotDecl{{
			Kind:     pluginapi.UISlotToolLine,
			ID:       "demo-line",
			ToolLine: json.RawMessage(`{"tool":"demo","verb":"Demo","targetExpr":"` + expr + `"}`),
		}}}
	}
	if errs := validateToolLineRules(manifestWith("args.symbol")); len(errs) != 0 {
		t.Fatalf("合规规则不应报错：%v", errs)
	}
	errs := validateToolLineRules(manifestWith("args.symbol || args.path"))
	if len(errs) != 1 || !strings.Contains(errs[0], "demo-line") {
		t.Fatalf("不支持的 || 写法应被拦下，实际：%v", errs)
	}
}

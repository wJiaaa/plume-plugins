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
			ID:      "com.plumeai.acp",
			Version: "0.1.0",
			Builds: map[string]RegistryV2Build{
				"darwin-arm64": {Fingerprint: "aaa"},
			},
		}},
	}
	same := RegistryV2Entry{
		ID:      "com.plumeai.acp",
		Version: "0.1.0",
		Builds: map[string]RegistryV2Build{
			"darwin-arm64": {Fingerprint: "aaa"},
		},
	}
	if errs := checkImmutability(live, same); len(errs) != 0 {
		t.Fatalf("unchanged fingerprint should pass: %v", errs)
	}
	changed := RegistryV2Entry{
		ID:      "com.plumeai.acp",
		Version: "0.1.0",
		Builds: map[string]RegistryV2Build{
			"darwin-arm64": {Fingerprint: "bbb"},
		},
	}
	if errs := checkImmutability(live, changed); len(errs) != 1 {
		t.Fatalf("changed fingerprint at same version must fail: %v", errs)
	}
	bumped := RegistryV2Entry{
		ID:      "com.plumeai.acp",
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

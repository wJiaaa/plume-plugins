// sshcore_test.go 验证主机库逐字段加密落盘、损坏挪旁、脱敏、SSH Config Include 防环、XLSX 安全导入、批量中止与指标暂停。
package sshcore

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeSealer struct{}

func (fakeSealer) Seal(_ context.Context, plain string) (string, error) {
	return "sealed:" + base64.StdEncoding.EncodeToString([]byte(plain)), nil
}

func (fakeSealer) Unseal(_ context.Context, sealed string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(sealed, "sealed:"))
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func TestStoreSealsSecretsAndNeverWritesPlaintext(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	// 无 Sealer 时保存密码必须 fail-closed 拒绝。
	noSeal, err := OpenStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := noSeal.Upsert(ctx, HostInput{
		Name: "prod", Address: "198.51.100.1", User: "root", AuthType: AuthTypePassword, Password: "super-secret-password",
	}); !errors.Is(err, ErrSealerUnavailable) {
		t.Fatalf("expected ErrSealerUnavailable, got %v", err)
	}

	st, err := OpenStore(dir, fakeSealer{})
	if err != nil {
		t.Fatal(err)
	}
	pub, err := st.Upsert(ctx, HostInput{
		Name: "prod", Group: "prod", Address: "198.51.100.1", Port: 2222, User: "ops",
		AuthType: AuthTypePassword, Password: "super-secret-password", Passphrase: "key-passphrase-value",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !pub.HasPassword || !pub.HasPassphrase {
		t.Fatalf("expected HasPassword and HasPassphrase true, got %+v", pub)
	}

	raw, err := os.ReadFile(filepath.Join(dir, hostsStoreFilename))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "super-secret-password") || strings.Contains(string(raw), "key-passphrase-value") {
		t.Fatalf("hosts.json leaked plaintext secret: %s", raw)
	}

	redacted := st.RedactHostSecrets("echo super-secret-password && echo key-passphrase-value")
	if strings.Contains(redacted, "super-secret-password") || strings.Contains(redacted, "key-passphrase-value") {
		t.Fatalf("RedactHostSecrets missed secret: %q", redacted)
	}

	// 损坏 JSON 文件应被挪旁并给出不含绝对路径的 basename 提示。
	if err := os.WriteFile(filepath.Join(dir, hostsStoreFilename), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	recovered, err := OpenStore(dir, fakeSealer{})
	if err != nil {
		t.Fatal(err)
	}
	notice := recovered.RecoveredNotice()
	if !strings.HasPrefix(notice, hostsStoreFilename+".bad-") || strings.Contains(notice, dir) {
		t.Fatalf("unexpected RecoveredNotice: %q", notice)
	}
}

func TestParseSSHConfigIncludeCycleAndXLSXFormulaBlock(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "config")
	b := filepath.Join(dir, "sub.conf")
	_ = os.WriteFile(b, []byte("Include "+a+"\nHost nas\n  HostName 192.0.2.10\n  User admin\n  Port 2202\n"), 0o600)
	_ = os.WriteFile(a, []byte("Include "+b+"\nHost web\n  HostName 192.0.2.20\n"), 0o600)

	hosts, err := ParseSSHConfigFile(a, "deploy")
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 2 || hosts[0].Alias != "nas" || hosts[0].Port != 2202 || hosts[1].User != "deploy" {
		t.Fatalf("unexpected parsed ssh config: %+v", hosts)
	}

	xlsxPath := filepath.Join(dir, "hosts.xlsx")
	data, err := BuildXLSXBytes([][]string{
		{"名称", "主机地址", "端口", "用户名", "密码", "分组", "标签", "备注"},
		{"safe", "198.51.100.5", "22", "root", "pw123", "g1", "a", ""},
		{"=CMD()", "198.51.100.6", "22", "root", "pw123", "g1", "", ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(xlsxPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	st, _ := OpenStore("", fakeSealer{})
	prev, err := ParseImportXLSX(xlsxPath, st)
	if err != nil {
		t.Fatal(err)
	}
	if prev.ValidCount != 1 || prev.FormulaCount != 1 {
		t.Fatalf("unexpected xlsx preview counts: valid=%d formula=%d", prev.ValidCount, prev.FormulaCount)
	}
	res, err := CommitImport(context.Background(), st, prev)
	if err != nil || res.Imported != 1 || res.Skipped != 1 {
		t.Fatalf("unexpected commit result: res=%+v err=%v", res, err)
	}
}

type countProbe struct {
	id    string
	calls int
}

func (c *countProbe) SessionID() string { return c.id }
func (c *countProbe) Sample(_ context.Context, _ string) (string, error) {
	c.calls++
	return "__CPU__\ncpu 10 0 10 80 0 0 0 0\n__MEM__\nMemTotal: 1000 kB\nMemAvailable: 500 kB\n", nil
}

func TestMetricsPauseAndBatchIdentityAbort(t *testing.T) {
	p := &countProbe{id: "s1"}
	poller := NewMetricsPoller(time.Second, nil)
	poller.SetTarget(p)
	poller.SetActive(false)
	if poller.PollOnce(context.Background()) || p.calls != 0 {
		t.Fatalf("paused poller must make zero calls, got %d", p.calls)
	}
	poller.SetActive(true)
	if !poller.PollOnce(context.Background()) || p.calls != 1 {
		t.Fatalf("active poller must sample once, got %d", p.calls)
	}

	svc, err := NewService(ServiceOptions{Sealer: fakeSealer{}})
	if err != nil {
		t.Fatal(err)
	}
	h, err := svc.Store().Upsert(context.Background(), HostInput{Name: "h1", Address: "198.51.100.9", User: "root", AuthType: AuthTypeKey, KeyPath: "/tmp/k"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Store().TrustHostKey(h.Endpoint(), "ssh-ed25519", "SHA256:oldfp"); err != nil {
		t.Fatal(err)
	}
	snap, err := svc.PrepareBatchSnapshot([]string{h.ID}, "uptime")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Store().TrustHostKey(h.Endpoint(), "ssh-ed25519", "SHA256:newfp"); err != nil {
		t.Fatal(err)
	}
	results, err := svc.ExecuteBatch(context.Background(), snap, time.Second)
	if err != nil || len(results) != 1 || results[0].Status != "aborted" {
		t.Fatalf("expected batch aborted on fingerprint change, got results=%+v err=%v", results, err)
	}
}

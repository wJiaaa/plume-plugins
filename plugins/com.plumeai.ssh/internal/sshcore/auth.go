// auth.go 构造完整的跨平台 SSH 认证链（ssh-agent、私钥文件+口令、默认私钥自动探测、密码与 PAM 键盘交互）。
package sshcore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

const (
	// AuthTypeAuto 自动按「指定私钥/Agent/默认私钥 → 密码/PAM」顺序协商认证。
	AuthTypeAuto = "auto"
	// AuthTypePassword 仅使用密码与键盘交互认证。
	AuthTypePassword = "password"
	// AuthTypeKey 使用私钥文件认证（可选口令）。
	AuthTypeKey = "key"
	// AuthTypeAgent 使用本机 ssh-agent 认证（macOS/Linux SSH_AUTH_SOCK 与 Windows Named Pipe）。
	AuthTypeAgent = "agent"
)

// NormalizeAuthType 规范化主机认证方式枚举，空或未知值回落为 auto。
func NormalizeAuthType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case AuthTypePassword:
		return AuthTypePassword
	case AuthTypeKey:
		return AuthTypeKey
	case AuthTypeAgent:
		return AuthTypeAgent
	default:
		return AuthTypeAuto
	}
}

// buildAuthMethods 按主机认证配置构造 ssh.AuthMethod 列表及连接结束后需释放的清理闭包（如 ssh-agent 连接）。
func buildAuthMethods(h Host) ([]ssh.AuthMethod, func(), error) {
	mode := NormalizeAuthType(h.AuthType)
	var methods []ssh.AuthMethod
	var cleanups []func()
	cleanupAll := func() {
		for i := len(cleanups) - 1; i >= 0; i-- {
			cleanups[i]()
		}
	}

	addAgent := func(required bool) error {
		conn, err := dialSSHAgent()
		if err != nil {
			if required {
				return fmt.Errorf("ssh: ssh-agent unavailable: %w", err)
			}
			return nil
		}
		ag := agent.NewClient(conn)
		signers, err := ag.Signers()
		if err != nil || len(signers) == 0 {
			_ = conn.Close()
			if required {
				if err != nil {
					return fmt.Errorf("ssh: ssh-agent signers failed: %w", err)
				}
				return errors.New("ssh: ssh-agent has no loaded keys")
			}
			return nil
		}
		cleanups = append(cleanups, func() { _ = conn.Close() })
		methods = append(methods, ssh.PublicKeys(signers...))
		return nil
	}

	addKeyFile := func(rawPath, passphrase string, required bool) error {
		resolved := expandSSHLocalPath(rawPath)
		if resolved == "" {
			if required {
				return fmt.Errorf("%w: keyPath required", ErrInvalidHost)
			}
			return nil
		}
		signer, err := loadPrivateKeySigner(resolved, passphrase)
		if err != nil {
			if required {
				return err
			}
			return nil
		}
		methods = append(methods, ssh.PublicKeys(signer))
		return nil
	}

	addDefaultKeys := func(passphrase string) {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return
		}
		var signers []ssh.Signer
		for _, name := range []string{"id_ed25519", "id_ecdsa", "id_rsa"} {
			p := filepath.Join(home, ".ssh", name)
			if s, lerr := loadPrivateKeySigner(p, passphrase); lerr == nil {
				signers = append(signers, s)
			}
		}
		if len(signers) > 0 {
			methods = append(methods, ssh.PublicKeys(signers...))
		}
	}

	addPassword := func(pwd string) {
		if pwd == "" {
			return
		}
		kbdUsed := false
		methods = append(methods,
			ssh.Password(pwd),
			ssh.KeyboardInteractive(func(_, _ string, questions []string, echos []bool) ([]string, error) {
				if len(questions) == 0 {
					return []string{}, nil
				}
				// 仅回复非回显单轮密码提问，既兼容 PAM 密码挑战，又阻止伪造回显或无限套取。
				if kbdUsed || len(questions) != len(echos) {
					return nil, errors.New("ssh: keyboard-interactive challenge rejected")
				}
				answers := make([]string, len(questions))
				for i := range questions {
					if echos[i] {
						return nil, errors.New("ssh: keyboard-interactive echo challenge rejected")
					}
					answers[i] = pwd
				}
				kbdUsed = true
				return answers, nil
			}),
		)
	}

	switch mode {
	case AuthTypePassword:
		if h.Password == "" {
			return nil, nil, fmt.Errorf("%w: password required", ErrInvalidHost)
		}
		addPassword(h.Password)
	case AuthTypeKey:
		if strings.TrimSpace(h.KeyPath) != "" {
			if err := addKeyFile(h.KeyPath, h.Passphrase, true); err != nil {
				cleanupAll()
				return nil, nil, err
			}
		} else {
			addDefaultKeys(h.Passphrase)
		}
		if len(methods) == 0 {
			cleanupAll()
			return nil, nil, errors.New("ssh: no usable SSH private key found")
		}
	case AuthTypeAgent:
		if err := addAgent(true); err != nil {
			cleanupAll()
			return nil, nil, err
		}
	default: // AuthTypeAuto
		if strings.TrimSpace(h.KeyPath) != "" {
			if err := addKeyFile(h.KeyPath, h.Passphrase, h.Password == ""); err != nil {
				// 若用户未配密码且指定了密钥，则密钥加载失败直接显式报错，避免静默落空。
				cleanupAll()
				return nil, nil, err
			}
		}
		_ = addAgent(false)
		if strings.TrimSpace(h.KeyPath) == "" {
			addDefaultKeys(h.Passphrase)
		}
		addPassword(h.Password)
	}

	if len(methods) == 0 {
		cleanupAll()
		return nil, nil, errors.New("ssh: no authentication method available (configure password, private key, or ssh-agent)")
	}
	return methods, cleanupAll, nil
}

func loadPrivateKeySigner(absPath, passphrase string) (ssh.Signer, error) {
	raw, err := os.ReadFile(absPath)
	if err != nil {
		return nil, fmt.Errorf("ssh: read private key %s: %w", filepath.Base(absPath), err)
	}
	if strings.TrimSpace(passphrase) != "" {
		signer, perr := ssh.ParsePrivateKeyWithPassphrase(raw, []byte(passphrase))
		if perr != nil {
			return nil, fmt.Errorf("ssh: decrypt private key %s failed: %w", filepath.Base(absPath), perr)
		}
		return signer, nil
	}
	signer, err := ssh.ParsePrivateKey(raw)
	if err != nil {
		var passErr *ssh.PassphraseMissingError
		if errors.As(err, &passErr) {
			return nil, fmt.Errorf("ssh: private key %s requires a passphrase", filepath.Base(absPath))
		}
		return nil, fmt.Errorf("ssh: parse private key %s: %w", filepath.Base(absPath), err)
	}
	return signer, nil
}

// expandSSHLocalPath 展开本机路径中的 ~、$HOME、%USERPROFILE% 与 $env:USERPROFILE 前缀。
func expandSSHLocalPath(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return ""
	}
	if len(p) >= 2 && ((p[0] == '"' && p[len(p)-1] == '"') || (p[0] == '\'' && p[len(p)-1] == '\'')) {
		p = strings.TrimSpace(p[1 : len(p)-1])
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return filepath.Clean(p)
	}
	low := strings.ToLower(p)
	switch {
	case p == "~":
		return filepath.Clean(home)
	case strings.HasPrefix(p, "~/"), strings.HasPrefix(p, `~\`):
		return filepath.Join(home, filepath.FromSlash(strings.ReplaceAll(p[2:], `\`, "/")))
	case strings.HasPrefix(p, "$HOME/"), strings.HasPrefix(p, `$HOME\`):
		return filepath.Join(home, filepath.FromSlash(strings.ReplaceAll(p[6:], `\`, "/")))
	case strings.HasPrefix(low, "%userprofile%/"), strings.HasPrefix(low, `%userprofile%\`):
		return filepath.Join(home, filepath.FromSlash(strings.ReplaceAll(p[len("%userprofile%")+1:], `\`, "/")))
	case strings.HasPrefix(low, "$env:userprofile/"), strings.HasPrefix(low, `$env:userprofile\`):
		return filepath.Join(home, filepath.FromSlash(strings.ReplaceAll(p[len("$env:userprofile")+1:], `\`, "/")))
	default:
		return filepath.Clean(p)
	}
}

// tools/market 是 Plume v2 插件市场（plume-plugins）的纯 Go 零外部工具链依赖管理 CLI：
// 覆盖目录校验、插件并发测试、6 平台交叉构建、Ed25519 签名、确定性打包、registry-v2.json 生成与本地安装。
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "FAIL: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		printUsage()
		return errors.New("缺少子命令")
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "validate":
		return cmdValidate(rest)
	case "test":
		return cmdTest(rest)
	case "build":
		return cmdBuild(rest)
	case "dist":
		return cmdDist(rest)
	case "install":
		return cmdInstall(rest)
	case "keygen":
		return cmdKeygen(rest)
	case "-h", "--help", "help":
		printUsage()
		return nil
	default:
		printUsage()
		return fmt.Errorf("未知子命令：%s", sub)
	}
}

func printUsage() {
	fmt.Print(`Plume v2 市场管理工具 (tools/market)

用法：
  market validate [--root <dir>]
  market test     [--root <dir>] [--race]
  market build    [--root <dir>] [--targets <csv>] [--all] [<plugin-id> ...]
  market dist     [--root <dir>] [--out <dir>] [--targets <csv>] [--published <url>]
                  [--sign-key <path|env>] [--sign-key-id <id>] [--require-sign]
  market install  [--root <dir>] [--data-dir <dir>] [<plugin-id> ...]
  market keygen   --out <prefix>
`)
}

func resolveRepoRoot(flagRoot string) (string, error) {
	if r := strings.TrimSpace(flagRoot); r != "" {
		return filepath.Abs(r)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	dir := cwd
	for {
		if _, err := os.Stat(filepath.Join(dir, "catalog.json")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("未在 %s 及其祖先目录找到 catalog.json，请传 --root", cwd)
		}
		dir = parent
	}
}

func cmdKeygen(args []string) error {
	fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
	outPrefix := fs.String("out", "", "输出密钥文件前缀（生成 <prefix>.priv 与 <prefix>.pub）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	prefix := strings.TrimSpace(*outPrefix)
	if prefix == "" {
		return errors.New("必须指定 --out <prefix>")
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(prefix), 0o700); err != nil {
		return err
	}
	privPath := prefix + ".priv"
	pubPath := prefix + ".pub"
	if err := writeExclusiveFile(privPath, []byte(base64.StdEncoding.EncodeToString(priv)+"\n"), 0o600); err != nil {
		return fmt.Errorf("写入私钥失败：%w", err)
	}
	if err := writeExclusiveFile(pubPath, []byte(base64.StdEncoding.EncodeToString(pub)+"\n"), 0o644); err != nil {
		_ = os.Remove(privPath)
		return fmt.Errorf("写入公钥失败：%w", err)
	}
	fmt.Printf("已生成 Ed25519 密钥对：%s / %s\n", privPath, pubPath)
	return nil
}

func writeExclusiveFile(path string, data []byte, perm os.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil {
		_ = os.Remove(path)
		return werr
	}
	return cerr
}

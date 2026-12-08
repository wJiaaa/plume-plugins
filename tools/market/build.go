// build.go 负责并发测试、6 平台零 cgo 确定性交叉构建、manifest.json/dist/build.json 写入与本地安装。
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type buildMetaFile struct {
	SDKVersion string `json:"sdkVersion"`
	Runtime    string `json:"runtime"`
}

type testTarget struct {
	name string
	dir  string
}

func collectTestTargets(root string, cat SourceCatalog) []testTarget {
	targets := []testTarget{{name: "tools/market", dir: filepath.Join(root, "tools", "market")}}
	pkgDir := filepath.Join(root, "pkg")
	if fileExists(filepath.Join(pkgDir, "go.mod")) {
		targets = append(targets, testTarget{name: "pkg", dir: pkgDir})
	}
	for _, e := range cat.Entries {
		if e.Kind != "plugin" {
			continue
		}
		dir := filepath.Join(root, "plugins", e.ID)
		if fileExists(filepath.Join(dir, "go.mod")) {
			targets = append(targets, testTarget{name: "plugins/" + e.ID, dir: dir})
		}
	}
	return targets
}

func cmdTest(args []string) error {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	rootFlag := fs.String("root", "", "市场仓库根目录")
	race := fs.Bool("race", false, "启用 -race 竞态检测")
	if err := fs.Parse(args); err != nil {
		return err
	}
	root, err := resolveRepoRoot(*rootFlag)
	if err != nil {
		return err
	}
	cat, err := loadSourceCatalog(root)
	if err != nil {
		return err
	}

	targets := collectTestTargets(root, cat)

	type testResult struct {
		name string
		out  string
		err  error
	}
	results := make([]testResult, len(targets))
	var wg sync.WaitGroup
	for i, tgt := range targets {
		wg.Add(1)
		go func(idx int, t testTarget) {
			defer wg.Done()
			var buf bytes.Buffer
			if err := runGoCmd(t.dir, []string{"CGO_ENABLED=0"}, &buf, "vet", "./..."); err != nil {
				results[idx] = testResult{name: t.name, out: buf.String(), err: fmt.Errorf("go vet 失败：%w", err)}
				return
			}
			testArgs := []string{"test", "-count=1"}
			env := []string{}
			if *race {
				testArgs = append(testArgs, "-race")
			} else {
				env = append(env, "CGO_ENABLED=0")
			}
			testArgs = append(testArgs, "./...")
			if err := runGoCmd(t.dir, env, &buf, testArgs...); err != nil {
				results[idx] = testResult{name: t.name, out: buf.String(), err: fmt.Errorf("go test 失败：%w", err)}
				return
			}
			results[idx] = testResult{name: t.name, out: buf.String()}
		}(i, tgt)
	}
	wg.Wait()

	var failed []string
	for _, r := range results {
		if r.err != nil {
			fmt.Fprintf(os.Stderr, "FAIL [%s]: %v\n%s\n", r.name, r.err, r.out)
			failed = append(failed, r.name)
		} else {
			fmt.Printf("OK  %s (vet + test)\n", r.name)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("以下模块测试失败：%s", strings.Join(failed, ", "))
	}
	return nil
}

func cmdBuild(args []string) error {
	fs := flag.NewFlagSet("build", flag.ContinueOnError)
	rootFlag := fs.String("root", "", "市场仓库根目录")
	targetsFlag := fs.String("targets", "", "逗号分隔的目标平台，默认当前平台")
	allFlag := fs.Bool("all", false, "交叉构建全部 6 大平台")
	if err := fs.Parse(args); err != nil {
		return err
	}
	root, err := resolveRepoRoot(*rootFlag)
	if err != nil {
		return err
	}
	targets, err := resolveTargets(*targetsFlag, *allFlag, false)
	if err != nil {
		return err
	}
	plugins, err := selectPluginEntries(root, fs.Args())
	if err != nil {
		return err
	}
	for _, e := range plugins {
		dir := filepath.Join(root, "plugins", e.ID)
		m, err := readPluginManifest(dir)
		if err != nil {
			return fmt.Errorf("%s: %w", e.ID, err)
		}
		if m.Runtime != pluginapi.RuntimeNativeBin {
			fmt.Printf("SKIP %s (runtime=%s)\n", e.ID, m.Runtime)
			continue
		}
		built, err := buildGoPluginTargets(dir, dir, m, targets)
		if err != nil {
			return fmt.Errorf("%s: %w", e.ID, err)
		}
		rawMan, err := marshalUpdatedManifest(built)
		if err != nil {
			return err
		}
		if err := writeFileAtomic(filepath.Join(dir, "manifest.json"), rawMan, 0o644); err != nil {
			return err
		}
		if err := writeBuildMeta(dir, built); err != nil {
			return err
		}
		fmt.Printf("OK  built %s (%s)\n", e.ID, strings.Join(targets, ", "))
	}
	return nil
}

func cmdInstall(args []string) error {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	rootFlag := fs.String("root", "", "市场仓库根目录")
	dataDirFlag := fs.String("data-dir", "", "Plume 数据目录（默认 $PLUME_MYGO_HOME 或 ~/.plume-mygo）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	root, err := resolveRepoRoot(*rootFlag)
	if err != nil {
		return err
	}
	dataDir := strings.TrimSpace(*dataDirFlag)
	if dataDir == "" {
		dataDir = defaultPlumeDataDir()
	}
	plugins, err := selectPluginEntries(root, fs.Args())
	if err != nil {
		return err
	}
	curTarget := runtime.GOOS + "-" + runtime.GOARCH
	localRoot := filepath.Join(filepath.Clean(dataDir), "local-plugins")
	if err := os.MkdirAll(localRoot, 0o700); err != nil {
		return err
	}

	for _, e := range plugins {
		srcDir := filepath.Join(root, "plugins", e.ID)
		m, err := readPluginManifest(srcDir)
		if err != nil {
			return fmt.Errorf("%s: %w", e.ID, err)
		}
		staging, err := os.MkdirTemp(localRoot, ".stage-"+e.ID+"-*")
		if err != nil {
			return err
		}
		cleanupStaging := func() { _ = os.RemoveAll(staging) }

		if m.Runtime == pluginapi.RuntimeNativeBin {
			built, err := buildGoPluginTargets(srcDir, staging, m, []string{curTarget})
			if err != nil {
				cleanupStaging()
				return fmt.Errorf("%s: %w", e.ID, err)
			}
			rawMan, err := marshalUpdatedManifest(built)
			if err != nil {
				cleanupStaging()
				return err
			}
			if err := writeFileAtomic(filepath.Join(staging, "manifest.json"), rawMan, 0o600); err != nil {
				cleanupStaging()
				return err
			}
			if err := writeBuildMeta(staging, built); err != nil {
				cleanupStaging()
				return err
			}
			if err := copyOptionalPluginAssets(srcDir, staging); err != nil {
				cleanupStaging()
				return err
			}
		} else {
			if err := copyNodePluginPayload(srcDir, staging, m); err != nil {
				cleanupStaging()
				return err
			}
		}

		dest := filepath.Join(localRoot, e.ID)
		if err := atomicReplaceDir(staging, dest); err != nil {
			cleanupStaging()
			return fmt.Errorf("安装 %s 失败：%w", e.ID, err)
		}
		fmt.Printf("OK  installed %s -> %s\n", e.ID, dest)
	}
	return nil
}

// buildGoPluginTargets 在不污染源目录的前提下将指定目标二进制编译到 outDir/bin/<target>/plugin[.exe]，
// 并返回已更新 Artifacts（仅保留本次构建的目标）与 UIAssets 的清单副本。
func buildGoPluginTargets(srcDir, outDir string, base pluginapi.Manifest, targets []string) (pluginapi.Manifest, error) {
	uiAssets, err := scanUIAssets(srcDir)
	if err != nil {
		return pluginapi.Manifest{}, err
	}
	artifacts := make(map[string]pluginapi.Artifact, len(targets))
	type buildRes struct {
		target string
		art    pluginapi.Artifact
		err    error
	}
	results := make([]buildRes, len(targets))
	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Add(1)
		go func(idx int, tgt string) {
			defer wg.Done()
			parts := strings.SplitN(tgt, "-", 2)
			if len(parts) != 2 {
				results[idx] = buildRes{target: tgt, err: fmt.Errorf("非法平台目标 %q", tgt)}
				return
			}
			goos, goarch := parts[0], parts[1]
			relPath := "bin/" + tgt + "/plugin"
			if goos == "windows" {
				relPath += ".exe"
			}
			outBin := filepath.Join(outDir, filepath.FromSlash(relPath))
			if err := os.MkdirAll(filepath.Dir(outBin), 0o755); err != nil {
				results[idx] = buildRes{target: tgt, err: err}
				return
			}
			var buf bytes.Buffer
			env := []string{
				"CGO_ENABLED=0",
				"GOOS=" + goos,
				"GOARCH=" + goarch,
			}
			err := runGoCmd(srcDir, env, &buf, "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w -buildid=", "-o", outBin, ".")
			if err != nil {
				results[idx] = buildRes{target: tgt, err: fmt.Errorf("编译 %s 失败：%w\n%s", tgt, err, buf.String())}
				return
			}
			sha, size, err := fileSHA256AndSize(outBin)
			if err != nil {
				results[idx] = buildRes{target: tgt, err: err}
				return
			}
			results[idx] = buildRes{
				target: tgt,
				art:    pluginapi.Artifact{Path: relPath, SHA256: sha, Size: size},
			}
		}(i, target)
	}
	wg.Wait()

	for _, r := range results {
		if r.err != nil {
			return pluginapi.Manifest{}, r.err
		}
		artifacts[r.target] = r.art
	}
	updated := base
	updated.Artifacts = artifacts
	updated.UIAssets = uiAssets
	if err := updated.Validate(); err != nil {
		return pluginapi.Manifest{}, fmt.Errorf("更新后的 manifest 校验失败：%w", err)
	}
	return updated, nil
}

func readPluginManifest(dir string) (pluginapi.Manifest, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return pluginapi.Manifest{}, err
	}
	return pluginapi.ParseManifest(raw)
}

func marshalUpdatedManifest(m pluginapi.Manifest) ([]byte, error) {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	raw = append(raw, '\n')
	if _, err := pluginapi.ParseManifest(raw); err != nil {
		return nil, fmt.Errorf("序列化后的 manifest.json 未通过校验：%w", err)
	}
	return raw, nil
}

// sdkVersionForManifest 按各插件 manifest.API（major / maxMinor）推导 dist/build.json 的 sdkVersion，
// 避免全局默认值升级意外改变未改动历史版本插件的打包内容指纹。
func sdkVersionForManifest(m pluginapi.Manifest) string {
	if m.API.Major > 0 {
		return fmt.Sprintf("%d.%d.0", m.API.Major, m.API.MaxMinor)
	}
	return defaultSDKVersion
}

func writeBuildMeta(dir string, m pluginapi.Manifest) error {
	raw, err := json.MarshalIndent(buildMetaFile{
		SDKVersion: sdkVersionForManifest(m),
		Runtime:    string(m.Runtime),
	}, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := os.MkdirAll(filepath.Join(dir, "dist"), 0o755); err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, "dist", "build.json"), raw, 0o644)
}

func scanUIAssets(dir string) ([]pluginapi.AssetDigest, error) {
	uiRoot := filepath.Join(dir, "ui")
	if !dirExists(uiRoot) {
		return nil, nil
	}
	var assets []pluginapi.AssetDigest
	err := filepath.WalkDir(uiRoot, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("ui 目录禁止符号链接：%s", path)
		}
		if d.IsDir() || d.Name() == ".DS_Store" {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		sha, size, err := fileSHA256AndSize(path)
		if err != nil {
			return err
		}
		assets = append(assets, pluginapi.AssetDigest{
			Path:   filepath.ToSlash(rel),
			SHA256: sha,
			Size:   size,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(assets, func(i, j int) bool { return assets[i].Path < assets[j].Path })
	return assets, nil
}

func selectPluginEntries(root string, wanted []string) ([]SourceEntry, error) {
	cat, err := loadSourceCatalog(root)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]SourceEntry)
	var all []SourceEntry
	for _, e := range cat.Entries {
		if e.Kind == "plugin" {
			byID[e.ID] = e
			all = append(all, e)
		}
	}
	if len(wanted) == 0 {
		return all, nil
	}
	out := make([]SourceEntry, 0, len(wanted))
	for _, id := range wanted {
		e, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("catalog.json 中不存在插件 %q", id)
		}
		out = append(out, e)
	}
	return out, nil
}

func resolveTargets(flagVal string, allFlag bool, defaultAll bool) ([]string, error) {
	if strings.TrimSpace(flagVal) != "" {
		parts := strings.Split(flagVal, ",")
		out := make([]string, 0, len(parts))
		seen := map[string]bool{}
		for _, p := range parts {
			t := strings.TrimSpace(p)
			if t == "" || seen[t] {
				continue
			}
			if !isAllowedTarget(t) {
				return nil, fmt.Errorf("不支持的目标平台 %q（允许：%s）", t, strings.Join(allNativeTargets, ", "))
			}
			seen[t] = true
			out = append(out, t)
		}
		if len(out) == 0 {
			return nil, errors.New("--targets 为空")
		}
		return out, nil
	}
	if allFlag || defaultAll {
		return append([]string(nil), allNativeTargets...), nil
	}
	return []string{runtime.GOOS + "-" + runtime.GOARCH}, nil
}

func isAllowedTarget(t string) bool {
	for _, ok := range allNativeTargets {
		if t == ok {
			return true
		}
	}
	return false
}

func runGoCmd(dir string, extraEnv []string, out io.Writer, args ...string) error {
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	env := append(os.Environ(), "GOWORK=off")
	env = append(env, extraEnv...)
	cmd.Env = env
	cmd.Stdout = out
	cmd.Stderr = out
	return cmd.Run()
}

func fileSHA256AndSize(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func defaultPlumeDataDir() string {
	if v := strings.TrimSpace(os.Getenv("PLUME_MYGO_HOME")); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".plume-mygo"
	}
	return filepath.Join(home, ".plume-mygo")
}

func atomicReplaceDir(staging, dest string) error {
	backup := filepath.Join(filepath.Dir(dest), ".bak-"+filepath.Base(dest))
	_ = os.RemoveAll(backup)
	hasOld := false
	if _, err := os.Stat(dest); err == nil {
		if err := os.Rename(dest, backup); err != nil {
			return err
		}
		hasOld = true
	}
	if err := os.Rename(staging, dest); err != nil {
		if hasOld {
			_ = os.Rename(backup, dest)
		}
		return err
	}
	if hasOld {
		_ = os.RemoveAll(backup)
	}
	return nil
}

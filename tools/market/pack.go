// pack.go 实现纯 Go 确定性 tar.gz 打包、Ed25519 v2 签名、dist/registry-v2.json 生成与线上版本不可变校验。
package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type signatureFile struct {
	Alg   string `json:"alg"`
	KeyID string `json:"keyId"`
	Sig   string `json:"sig"`
}

type signerConfig struct {
	keyID string
	priv  ed25519.PrivateKey
}

func cmdDist(args []string) error {
	fs := flag.NewFlagSet("dist", flag.ContinueOnError)
	rootFlag := fs.String("root", "", "市场仓库根目录")
	outFlag := fs.String("out", "", "输出目录（默认 <root>/dist）")
	targetsFlag := fs.String("targets", "", "逗号分隔的原生插件平台，默认全部 6 平台")
	publishedFlag := fs.String("published", "", "线上 registry-v2.json 地址（用于校验已发版本内容不可变）")
	signKeyFlag := fs.String("sign-key", "", "Ed25519 私钥文件路径或 base64 原文（默认读取环境变量 PLUME_SIGN_KEY）")
	signKeyIDFlag := fs.String("sign-key-id", "", "签名 keyId（默认读取 PLUME_SIGN_KEY_ID 或 plume-official-v2）")
	requireSign := fs.Bool("require-sign", false, "要求必须配置签名私钥，缺失时失败退出")
	if err := fs.Parse(args); err != nil {
		return err
	}
	root, err := resolveRepoRoot(*rootFlag)
	if err != nil {
		return err
	}
	outDir := strings.TrimSpace(*outFlag)
	if outDir == "" {
		outDir = filepath.Join(root, "dist")
	}
	outDir, err = filepath.Abs(outDir)
	if err != nil {
		return err
	}
	targets, err := resolveTargets(*targetsFlag, false, true)
	if err != nil {
		return err
	}
	signer, err := loadSigner(*signKeyFlag, *signKeyIDFlag, *requireSign)
	if err != nil {
		return err
	}
	return buildDist(distOptions{
		Root:         root,
		OutDir:       outDir,
		Targets:      targets,
		PublishedURL: strings.TrimSpace(*publishedFlag),
		Signer:       signer,
	})
}

type distOptions struct {
	Root         string
	OutDir       string
	Targets      []string
	PublishedURL string
	Signer       *signerConfig
}

func buildDist(opts distOptions) error {
	problems, _, _, err := validateRepository(opts.Root, false)
	if err != nil {
		return err
	}
	if len(problems) > 0 {
		return fmt.Errorf("市场校验未通过，请先修复以下问题：\n  - %s", strings.Join(problems, "\n  - "))
	}
	cat, err := loadSourceCatalog(opts.Root)
	if err != nil {
		return err
	}

	var live *RegistryV2
	if opts.PublishedURL != "" {
		live = fetchPublishedRegistry(opts.PublishedURL)
	}

	workDir, err := os.MkdirTemp("", "plume-market-dist-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(workDir)

	if err := os.RemoveAll(opts.OutDir); err != nil {
		return err
	}
	if err := os.MkdirAll(opts.OutDir, 0o755); err != nil {
		return err
	}

	entries := make([]RegistryV2Entry, 0, len(cat.Entries))
	var immutabilityErrors []string

	for _, se := range cat.Entries {
		var regEntry RegistryV2Entry
		switch se.Kind {
		case "plugin":
			regEntry, err = packPluginForDist(opts, workDir, se)
		case "skill":
			regEntry, err = packSkillForDist(opts, workDir, se)
		case "connector":
			regEntry, err = packConnectorForDist(opts, workDir, se)
		default:
			err = fmt.Errorf("不支持的条目类型 %q", se.Kind)
		}
		if err != nil {
			return fmt.Errorf("%s/%s: %w", kindToGroup[se.Kind], se.ID, err)
		}
		if live != nil {
			immutabilityErrors = append(immutabilityErrors, checkImmutability(live, regEntry)...)
		}
		entries = append(entries, regEntry)
		fmt.Printf("OK  %s (%s %s)\n", regEntry.ID, regEntry.Kind, regEntry.Version)
	}

	if len(immutabilityErrors) > 0 {
		return fmt.Errorf("检测到已发布版本内容变更但未升版本号：\n  - %s", strings.Join(immutabilityErrors, "\n  - "))
	}

	owner := cat.Owner
	doc := RegistryV2{
		RegistryVersion: registryVersionV2,
		Name:            cat.Name,
		Description:     cat.Description,
		Owner:           &owner,
		Entries:         entries,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := writeFileAtomic(filepath.Join(opts.OutDir, "registry-v2.json"), raw, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(opts.OutDir, ".nojekyll"), nil, 0o644); err != nil {
		return err
	}
	signedLabel := "unsigned"
	if opts.Signer != nil {
		signedLabel = "signed:" + opts.Signer.keyID
	}
	fmt.Printf("OK  生成 %s（%d 个条目，%s）\n", filepath.Join(opts.OutDir, "registry-v2.json"), len(entries), signedLabel)
	return nil
}

func packPluginForDist(opts distOptions, workDir string, se SourceEntry) (RegistryV2Entry, error) {
	srcDir := filepath.Join(opts.Root, "plugins", se.ID)
	m, err := readPluginManifest(srcDir)
	if err != nil {
		return RegistryV2Entry{}, err
	}
	iconRel, readmeRel, err := copyMarketAssets(srcDir, opts.OutDir, se.ID)
	if err != nil {
		return RegistryV2Entry{}, err
	}

	builds := make(map[string]RegistryV2Build)
	stageBase := filepath.Join(workDir, "plugin-"+se.ID)
	if err := os.MkdirAll(stageBase, 0o755); err != nil {
		return RegistryV2Entry{}, err
	}

	switch m.Runtime {
	case pluginapi.RuntimeNativeBin:
		built, err := buildGoPluginTargets(srcDir, stageBase, m, opts.Targets)
		if err != nil {
			return RegistryV2Entry{}, err
		}
		rawMan, err := marshalUpdatedManifest(built)
		if err != nil {
			return RegistryV2Entry{}, err
		}
		var sigBytes []byte
		if opts.Signer != nil {
			sigBytes, err = signManifestV2(rawMan, opts.Signer.keyID, opts.Signer.priv)
			if err != nil {
				return RegistryV2Entry{}, err
			}
		}
		for _, target := range opts.Targets {
			art := built.Artifacts[target]
			tgtStage := filepath.Join(workDir, "pkg-"+se.ID+"-"+target)
			if err := os.MkdirAll(tgtStage, 0o755); err != nil {
				return RegistryV2Entry{}, err
			}
			if err := writeFileAtomic(filepath.Join(tgtStage, "manifest.json"), rawMan, 0o644); err != nil {
				return RegistryV2Entry{}, err
			}
			if len(sigBytes) > 0 {
				if err := writeFileAtomic(filepath.Join(tgtStage, "manifest.sig"), sigBytes, 0o644); err != nil {
					return RegistryV2Entry{}, err
				}
			}
			if err := writeBuildMeta(tgtStage, string(built.Runtime)); err != nil {
				return RegistryV2Entry{}, err
			}
			if err := copyOptionalPluginAssets(srcDir, tgtStage); err != nil {
				return RegistryV2Entry{}, err
			}
			srcBin := filepath.Join(stageBase, filepath.FromSlash(art.Path))
			dstBin := filepath.Join(tgtStage, filepath.FromSlash(art.Path))
			if err := copyRegularFile(srcBin, dstBin, 0o755); err != nil {
				return RegistryV2Entry{}, err
			}
			relArchive := fmt.Sprintf("packages/%s/%s/%s.tgz", se.ID, built.Version, target)
			b, err := packStageDir(tgtStage, filepath.Join(opts.OutDir, filepath.FromSlash(relArchive)), relArchive)
			if err != nil {
				return RegistryV2Entry{}, err
			}
			builds[target] = b
		}
		m = built

	case pluginapi.RuntimeNode:
		tgtStage := filepath.Join(workDir, "pkg-"+se.ID+"-any")
		if err := copyNodePluginPayload(srcDir, tgtStage, m); err != nil {
			return RegistryV2Entry{}, err
		}
		rawMan, err := os.ReadFile(filepath.Join(tgtStage, "manifest.json"))
		if err != nil {
			return RegistryV2Entry{}, err
		}
		if opts.Signer != nil {
			sigBytes, err := signManifestV2(rawMan, opts.Signer.keyID, opts.Signer.priv)
			if err != nil {
				return RegistryV2Entry{}, err
			}
			if err := writeFileAtomic(filepath.Join(tgtStage, "manifest.sig"), sigBytes, 0o644); err != nil {
				return RegistryV2Entry{}, err
			}
		}
		relArchive := fmt.Sprintf("packages/%s/%s/any.tgz", se.ID, m.Version)
		b, err := packStageDir(tgtStage, filepath.Join(opts.OutDir, filepath.FromSlash(relArchive)), relArchive)
		if err != nil {
			return RegistryV2Entry{}, err
		}
		builds["any"] = b

	default:
		return RegistryV2Entry{}, fmt.Errorf("不支持的插件 runtime %q", m.Runtime)
	}

	perms := collectManifestPermissions(m)
	return RegistryV2Entry{
		ID:              m.ID,
		Kind:            "plugin",
		Name:            m.DisplayName,
		DisplayName:     m.DisplayName,
		Description:     m.Description,
		Version:         m.Version,
		Author:          strings.TrimSpace(se.Author),
		Category:        strings.TrimSpace(se.Category),
		Keywords:        firstNonEmptySlice(se.Keywords),
		Homepage:        strings.TrimSpace(se.Homepage),
		License:         strings.TrimSpace(se.License),
		Prompts:         firstNonEmptySlice(se.Prompts),
		Runtime:         string(m.Runtime),
		ProtocolVersion: protocolVersionV2,
		Permissions:     perms,
		Icon:            iconRel,
		Readme:          readmeRel,
		Builds:          builds,
	}, nil
}

func packSkillForDist(opts distOptions, workDir string, se SourceEntry) (RegistryV2Entry, error) {
	srcDir := filepath.Join(opts.Root, "skills", se.ID)
	meta, _, err := loadContentMeta(srcDir)
	if err != nil {
		return RegistryV2Entry{}, err
	}
	iconRel, readmeRel, err := copyMarketAssets(srcDir, opts.OutDir, se.ID)
	if err != nil {
		return RegistryV2Entry{}, err
	}
	stage := filepath.Join(workDir, "skill-"+se.ID)
	if err := os.MkdirAll(stage, 0o755); err != nil {
		return RegistryV2Entry{}, err
	}
	if err := copyDirTreeNoSymlinks(filepath.Join(srcDir, "skills"), filepath.Join(stage, "skills")); err != nil {
		return RegistryV2Entry{}, err
	}
	for _, name := range []string{"README.md", "icon.png", "LICENSE"} {
		if fileExists(filepath.Join(srcDir, name)) {
			if err := copyRegularFile(filepath.Join(srcDir, name), filepath.Join(stage, name), 0o644); err != nil {
				return RegistryV2Entry{}, err
			}
		}
	}
	if dirExists(filepath.Join(srcDir, "images")) {
		if err := copyDirTreeNoSymlinks(filepath.Join(srcDir, "images"), filepath.Join(stage, "images")); err != nil {
			return RegistryV2Entry{}, err
		}
	}
	relArchive := fmt.Sprintf("packages/%s/%s/any.tgz", se.ID, meta.Version)
	b, err := packStageDir(stage, filepath.Join(opts.OutDir, filepath.FromSlash(relArchive)), relArchive)
	if err != nil {
		return RegistryV2Entry{}, err
	}
	display := firstNonEmpty(meta.Plume.DisplayName, se.ID)
	return RegistryV2Entry{
		ID:          se.ID,
		Kind:        "skill",
		Name:        display,
		DisplayName: display,
		Description: strings.TrimSpace(meta.Description),
		Version:     strings.TrimSpace(meta.Version),
		Author:      firstNonEmpty(se.Author, meta.Author),
		Category:    firstNonEmpty(se.Category, meta.Plume.Category),
		Keywords:    firstNonEmptySlice(se.Keywords, meta.Keywords),
		Homepage:    firstNonEmpty(se.Homepage, meta.Homepage),
		License:     firstNonEmpty(se.License, meta.License),
		Prompts:     firstNonEmptySlice(se.Prompts, meta.Plume.Prompts, meta.Plume.DefaultPrompt),
		SkillsCount: countSkillDirs(srcDir),
		Icon:        iconRel,
		Readme:      readmeRel,
		Builds:      map[string]RegistryV2Build{"any": b},
	}, nil
}

func packConnectorForDist(opts distOptions, workDir string, se SourceEntry) (RegistryV2Entry, error) {
	srcDir := filepath.Join(opts.Root, "connectors", se.ID)
	meta, _, err := loadContentMeta(srcDir)
	if err != nil {
		return RegistryV2Entry{}, err
	}
	iconRel, readmeRel, err := copyMarketAssets(srcDir, opts.OutDir, se.ID)
	if err != nil {
		return RegistryV2Entry{}, err
	}
	stage := filepath.Join(workDir, "connector-"+se.ID)
	if err := os.MkdirAll(stage, 0o755); err != nil {
		return RegistryV2Entry{}, err
	}
	for _, name := range []string{".mcp.json", "README.md", "icon.png", "LICENSE"} {
		if fileExists(filepath.Join(srcDir, name)) {
			if err := copyRegularFile(filepath.Join(srcDir, name), filepath.Join(stage, name), 0o644); err != nil {
				return RegistryV2Entry{}, err
			}
		}
	}
	if dirExists(filepath.Join(srcDir, "images")) {
		if err := copyDirTreeNoSymlinks(filepath.Join(srcDir, "images"), filepath.Join(stage, "images")); err != nil {
			return RegistryV2Entry{}, err
		}
	}
	relArchive := fmt.Sprintf("packages/%s/%s/any.tgz", se.ID, meta.Version)
	b, err := packStageDir(stage, filepath.Join(opts.OutDir, filepath.FromSlash(relArchive)), relArchive)
	if err != nil {
		return RegistryV2Entry{}, err
	}
	display := firstNonEmpty(meta.Plume.DisplayName, se.ID)
	return RegistryV2Entry{
		ID:          se.ID,
		Kind:        "connector",
		Name:        display,
		DisplayName: display,
		Description: strings.TrimSpace(meta.Description),
		Version:     strings.TrimSpace(meta.Version),
		Author:      firstNonEmpty(se.Author, meta.Author),
		Category:    firstNonEmpty(se.Category, meta.Plume.Category),
		Keywords:    firstNonEmptySlice(se.Keywords, meta.Keywords),
		Homepage:    firstNonEmpty(se.Homepage, meta.Homepage),
		License:     firstNonEmpty(se.License, meta.License),
		Prompts:     firstNonEmptySlice(se.Prompts, meta.Plume.Prompts, meta.Plume.DefaultPrompt),
		Icon:        iconRel,
		Readme:      readmeRel,
		Builds:      map[string]RegistryV2Build{"any": b},
	}, nil
}

func collectManifestPermissions(m pluginapi.Manifest) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, c := range m.Capabilities {
		add(string(c.Name))
	}
	if m.Observe == "all" {
		add("observe:all")
	}
	if m.Manage == "sessions" {
		add("manage:sessions")
	}
	return out
}

func copyMarketAssets(srcDir, outDir, id string) (iconRel, readmeRel string, err error) {
	assetsDir := filepath.Join(outDir, "assets", id)
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		return "", "", err
	}
	if fileExists(filepath.Join(srcDir, "icon.png")) {
		if err := copyRegularFile(filepath.Join(srcDir, "icon.png"), filepath.Join(assetsDir, "icon.png"), 0o644); err != nil {
			return "", "", err
		}
		iconRel = fmt.Sprintf("assets/%s/icon.png", id)
	}
	if fileExists(filepath.Join(srcDir, "README.md")) {
		if err := copyRegularFile(filepath.Join(srcDir, "README.md"), filepath.Join(assetsDir, "README.md"), 0o644); err != nil {
			return "", "", err
		}
		readmeRel = fmt.Sprintf("assets/%s/README.md", id)
	}
	if dirExists(filepath.Join(srcDir, "images")) {
		if err := copyDirTreeNoSymlinks(filepath.Join(srcDir, "images"), filepath.Join(assetsDir, "images")); err != nil {
			return "", "", err
		}
	}
	return iconRel, readmeRel, nil
}

func copyOptionalPluginAssets(srcDir, dstDir string) error {
	for _, name := range []string{"README.md", "icon.png", ".mcp.json", "LICENSE"} {
		if fileExists(filepath.Join(srcDir, name)) {
			if err := copyRegularFile(filepath.Join(srcDir, name), filepath.Join(dstDir, name), 0o644); err != nil {
				return err
			}
		}
	}
	for _, sub := range []string{"ui", "skills", "images"} {
		if dirExists(filepath.Join(srcDir, sub)) {
			if err := copyDirTreeNoSymlinks(filepath.Join(srcDir, sub), filepath.Join(dstDir, sub)); err != nil {
				return err
			}
		}
	}
	return nil
}

func copyNodePluginPayload(srcDir, dstDir string, m pluginapi.Manifest) error {
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	art, ok := m.Artifacts["any"]
	if !ok {
		return errors.New("node 插件 manifest.artifacts 缺少 \"any\" 条目")
	}
	if err := copyRegularFile(filepath.Join(srcDir, "manifest.json"), filepath.Join(dstDir, "manifest.json"), 0o644); err != nil {
		return err
	}
	if err := copyRegularFile(filepath.Join(srcDir, filepath.FromSlash(art.Path)), filepath.Join(dstDir, filepath.FromSlash(art.Path)), 0o644); err != nil {
		return err
	}
	if fileExists(filepath.Join(srcDir, "dist", "build.json")) {
		if err := copyRegularFile(filepath.Join(srcDir, "dist", "build.json"), filepath.Join(dstDir, "dist", "build.json"), 0o644); err != nil {
			return err
		}
	} else if err := writeBuildMeta(dstDir, string(m.Runtime)); err != nil {
		return err
	}
	return copyOptionalPluginAssets(srcDir, dstDir)
}

func packStageDir(stageDir, archivePath, relArchive string) (RegistryV2Build, error) {
	files, err := collectRegularFilesSorted(stageDir)
	if err != nil {
		return RegistryV2Build{}, err
	}
	if len(files) == 0 {
		return RegistryV2Build{}, errors.New("打包目录为空")
	}
	fp, err := computeDirFingerprint(stageDir, files)
	if err != nil {
		return RegistryV2Build{}, err
	}
	size, sha, err := writeDeterministicTarGz(stageDir, files, archivePath)
	if err != nil {
		return RegistryV2Build{}, err
	}
	return RegistryV2Build{
		Path:        relArchive,
		SHA256:      sha,
		Size:        size,
		Fingerprint: fp,
	}, nil
}

func collectRegularFilesSorted(root string) ([]string, error) {
	var rels []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("归档禁止符号链接：%s", path)
		}
		if d.IsDir() || d.Name() == ".DS_Store" {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		slash := filepath.ToSlash(rel)
		if !pluginapi.IsSafeRelativePath(slash) {
			return fmt.Errorf("非法归档路径：%s", slash)
		}
		rels = append(rels, slash)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(rels)
	return rels, nil
}

// computeDirFingerprint 计算不含 manifest.sig 的确定性内容指纹，确保未签名 PR 预检与已签名发版结果一致。
func computeDirFingerprint(root string, sortedFiles []string) (string, error) {
	h := sha256.New()
	for _, rel := range sortedFiles {
		if rel == "manifest.sig" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return "", err
		}
		_, _ = h.Write([]byte(rel))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(raw)
		_, _ = h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func writeDeterministicTarGz(stageDir string, files []string, outPath string) (int64, string, error) {
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return 0, "", err
	}
	tmp := outPath + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, "", err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()

	hasher := sha256.New()
	cw := &countingWriter{w: io.MultiWriter(f, hasher)}
	gz := gzip.NewWriter(cw)
	gz.Header.ModTime = time.Unix(0, 0).UTC()
	gz.Header.Name = ""
	gz.Header.OS = 255
	tw := tar.NewWriter(gz)
	epoch := time.Unix(0, 0).UTC()

	for _, rel := range files {
		full := filepath.Join(stageDir, filepath.FromSlash(rel))
		info, err := os.Lstat(full)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			_ = tw.Close()
			_ = gz.Close()
			_ = f.Close()
			return 0, "", fmt.Errorf("拒绝打包非法文件：%s", rel)
		}
		mode := int64(0o644)
		if info.Mode()&0o111 != 0 {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{
			Name:     rel,
			Typeflag: tar.TypeReg,
			Mode:     mode,
			Size:     info.Size(),
			ModTime:  epoch,
		}); err != nil {
			_ = tw.Close()
			_ = gz.Close()
			_ = f.Close()
			return 0, "", err
		}
		in, err := os.Open(full)
		if err != nil {
			_ = tw.Close()
			_ = gz.Close()
			_ = f.Close()
			return 0, "", err
		}
		_, copyErr := io.Copy(tw, in)
		_ = in.Close()
		if copyErr != nil {
			_ = tw.Close()
			_ = gz.Close()
			_ = f.Close()
			return 0, "", copyErr
		}
	}
	if err := tw.Close(); err != nil {
		_ = gz.Close()
		_ = f.Close()
		return 0, "", err
	}
	if err := gz.Close(); err != nil {
		_ = f.Close()
		return 0, "", err
	}
	if err := f.Close(); err != nil {
		return 0, "", err
	}
	if err := os.Rename(tmp, outPath); err != nil {
		return 0, "", err
	}
	ok = true
	return cw.n, hex.EncodeToString(hasher.Sum(nil)), nil
}

func loadSigner(keyFlag, keyIDFlag string, required bool) (*signerConfig, error) {
	rawSpec := strings.TrimSpace(keyFlag)
	if rawSpec == "" {
		rawSpec = strings.TrimSpace(os.Getenv("PLUME_SIGN_KEY"))
	}
	if rawSpec == "" {
		if required {
			return nil, errors.New("已启用 --require-sign 但未提供 --sign-key 或环境变量 PLUME_SIGN_KEY")
		}
		return nil, nil
	}
	keyText := rawSpec
	if fileExists(rawSpec) {
		b, err := os.ReadFile(rawSpec)
		if err != nil {
			return nil, fmt.Errorf("读取签名私钥文件失败：%w", err)
		}
		keyText = strings.TrimSpace(string(b))
	}
	privBytes, err := base64.StdEncoding.DecodeString(keyText)
	if err != nil || len(privBytes) != ed25519.PrivateKeySize {
		return nil, errors.New("签名私钥格式非法：需要 base64 编码的 64 字节 Ed25519 私钥")
	}
	keyID := strings.TrimSpace(keyIDFlag)
	if keyID == "" {
		keyID = strings.TrimSpace(os.Getenv("PLUME_SIGN_KEY_ID"))
	}
	if keyID == "" {
		keyID = "plume-official-v2"
	}
	return &signerConfig{keyID: keyID, priv: ed25519.PrivateKey(privBytes)}, nil
}

func signManifestV2(rawManifest []byte, keyID string, priv ed25519.PrivateKey) ([]byte, error) {
	if strings.TrimSpace(keyID) == "" || len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("无效的签名 keyId 或 Ed25519 私钥")
	}
	msg := make([]byte, len(pluginapi.ManifestSignatureDomainV2)+len(rawManifest))
	copy(msg, pluginapi.ManifestSignatureDomainV2)
	copy(msg[len(pluginapi.ManifestSignatureDomainV2):], rawManifest)
	sig := ed25519.Sign(priv, msg)
	raw, err := json.Marshal(signatureFile{
		Alg:   "Ed25519",
		KeyID: keyID,
		Sig:   base64.StdEncoding.EncodeToString(sig),
	})
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func fetchPublishedRegistry(rawURL string) *RegistryV2 {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "提示：无法解析线上地址 %s（%v），跳过版本不可变比对\n", rawURL, err)
		return nil
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "提示：未拉取到线上 registry-v2.json（%v），跳过版本不可变比对\n", err)
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "提示：线上 registry-v2.json 返回 HTTP %d，跳过版本不可变比对\n", resp.StatusCode)
		return nil
	}
	var doc RegistryV2
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8*1024*1024)).Decode(&doc); err != nil {
		fmt.Fprintf(os.Stderr, "提示：线上 registry-v2.json 解析失败（%v），跳过版本不可变比对\n", err)
		return nil
	}
	if doc.RegistryVersion != registryVersionV2 {
		return nil
	}
	return &doc
}

func checkImmutability(live *RegistryV2, current RegistryV2Entry) []string {
	var errs []string
	for _, prev := range live.Entries {
		if prev.ID != current.ID || prev.Version != current.Version {
			continue
		}
		for target, curBuild := range current.Builds {
			prevBuild, ok := prev.Builds[target]
			if !ok || prevBuild.Fingerprint == "" {
				continue
			}
			if prevBuild.Fingerprint != curBuild.Fingerprint {
				errs = append(errs, fmt.Sprintf("%s (%s) 版本仍为 %s 但内容指纹已变，请先升版本号", current.ID, target, current.Version))
			}
		}
	}
	return errs
}

func copyRegularFile(src, dst string, mode os.FileMode) error {
	info, err := os.Lstat(src)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("拒绝复制非普通或软链文件：%s", src)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func copyDirTreeNoSymlinks(srcRoot, dstRoot string) error {
	return filepath.WalkDir(srcRoot, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("拒绝包含符号链接：%s", path)
		}
		rel, err := filepath.Rel(srcRoot, path)
		if err != nil || rel == "." {
			return err
		}
		if d.Name() == ".DS_Store" {
			return nil
		}
		dst := filepath.Join(dstRoot, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		mode := os.FileMode(0o644)
		if info, err := d.Info(); err == nil && info.Mode()&0o111 != 0 {
			mode = 0o755
		}
		return copyRegularFile(path, dst, mode)
	})
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

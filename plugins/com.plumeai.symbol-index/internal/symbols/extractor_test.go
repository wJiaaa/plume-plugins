package symbols

import (
	"os"
	"path/filepath"
	"testing"
)

func hasSymbol(syms []Symbol, name string, kind SymbolKind, container string) bool {
	for _, s := range syms {
		if s.Name == name && s.Kind == kind && (container == "" || s.Container == container) {
			return true
		}
	}
	return false
}

func TestExtractSymbolsAcrossLanguages(t *testing.T) {
	cases := []struct {
		name     string
		file     string
		src      string
		wantName string
		wantKind SymbolKind
		wantCont string
	}{
		{
			name:     "go_method_and_struct",
			file:     "pkg/worker.go",
			src:      "package pkg\ntype Worker struct{}\nfunc (w *Worker) RunJob(id string) error { return nil }\n",
			wantName: "RunJob",
			wantKind: KindMethod,
			wantCont: "Worker",
		},
		{
			name:     "typescript_interface_and_arrow",
			file:     "src/api.ts",
			src:      "export interface SessionInfo { id: string }\nexport const fetchSession = async (id: string) => id\n",
			wantName: "fetchSession",
			wantKind: KindFunc,
		},
		{
			name:     "vue_sfc_script_block",
			file:     "src/App.vue",
			src:      "<template><div/></template>\n<script setup lang=\"ts\">\nexport function loadProfile() { return 1 }\n</script>\n",
			wantName: "loadProfile",
			wantKind: KindFunc,
		},
		{
			name:     "python_class_method",
			file:     "app/service.py",
			src:      "class IndexService:\n    async def rebuild_index(self):\n        pass\n",
			wantName: "rebuild_index",
			wantKind: KindMethod,
			wantCont: "IndexService",
		},
		{
			name:     "rust_trait_and_fn",
			file:     "src/lib.rs",
			src:      "pub trait Indexer {}\npub async fn scan_workspace() -> usize { 0 }\n",
			wantName: "scan_workspace",
			wantKind: KindFunc,
		},
		{
			name:     "sql_table",
			file:     "schema.sql",
			src:      "CREATE TABLE IF NOT EXISTS public.symbol_entries (id BIGINT PRIMARY KEY);\n",
			wantName: "symbol_entries",
			wantKind: KindTable,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if LanguageForFile(tc.file) == "" {
				t.Fatalf("language not detected for %q", tc.file)
			}
			syms, truncated := ExtractFileSymbols(tc.file, []byte(tc.src), MaxSymbols)
			if truncated {
				t.Fatalf("unexpected truncation for %q", tc.file)
			}
			if !hasSymbol(syms, tc.wantName, tc.wantKind, tc.wantCont) {
				t.Fatalf("expected symbol (%s, %s, %q) not found in %+v", tc.wantName, tc.wantKind, tc.wantCont, syms)
			}
		})
	}
}

func TestExtractIgnoresCommentsAndDetectsBinary(t *testing.T) {
	src := "package main\n// func FakeCommented() {}\n/*\nfunc FakeBlock() {}\n*/\nfunc RealEntry() {}\n"
	syms, _ := ExtractFileSymbols("main.go", []byte(src), MaxSymbols)
	if hasSymbol(syms, "FakeCommented", KindFunc, "") || hasSymbol(syms, "FakeBlock", KindFunc, "") {
		t.Fatalf("commented functions must not be extracted: %+v", syms)
	}
	if !hasSymbol(syms, "RealEntry", KindFunc, "") {
		t.Fatalf("expected RealEntry to be extracted: %+v", syms)
	}
	if !IsBinaryContent([]byte{'a', 'b', 0, 'c'}) {
		t.Fatal("NUL byte content must be classified as binary")
	}
	if IsBinaryContent([]byte("plain utf8 text\n")) {
		t.Fatal("plain text must not be classified as binary")
	}
}

func TestGitignoreMatcherHierarchy(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("*.gen.go\nbuild/\n!build/keep.go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, ".gitignore"), []byte("local.go\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	rootMatcher := newIgnoreMatcher(root)
	subMatcher := rootMatcher.withDir(sub, "sub")

	if !rootMatcher.isIgnored("foo.gen.go", false) {
		t.Fatal("expected foo.gen.go ignored")
	}
	if !rootMatcher.isIgnored("build", true) {
		t.Fatal("expected build/ dir ignored")
	}
	if rootMatcher.isIgnored("build/keep.go", false) {
		t.Fatal("expected negated build/keep.go not ignored")
	}
	if !subMatcher.isIgnored("sub/local.go", false) {
		t.Fatal("expected sub/local.go ignored by sub/.gitignore")
	}
	if rootMatcher.isIgnored("local.go", false) {
		t.Fatal("root local.go must not be affected by sub/.gitignore")
	}
}

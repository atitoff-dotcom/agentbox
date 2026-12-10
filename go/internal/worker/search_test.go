package worker

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGrepSkipsBinaryAndOversizedFilesInDir(t *testing.T) {
	dir := t.TempDir()

	// 1. Normal source file -> should match
	goodFile := filepath.Join(dir, "app.go")
	if err := os.WriteFile(goodFile, []byte("package main\n// needle_token_123\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// 2. Binary file disguised as .txt (contains NUL byte) -> should skip
	nulFile := filepath.Join(dir, "disguised.txt")
	if err := os.WriteFile(nulFile, []byte("header\x00needle_token_123\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// 3. Known binary extension -> should skip
	binFile := filepath.Join(dir, "payload.bin")
	if err := os.WriteFile(binFile, []byte("needle_token_123\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// 4. Oversized (> 2MB) text file -> skipped in directory walk, matched on direct file path
	hugeFile := filepath.Join(dir, "huge.log")
	hugeData := strings.Repeat("a", maxDirSearchFileSize+1024) + "\nneedle_token_123\n"
	if err := os.WriteFile(hugeFile, []byte(hugeData), 0644); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	code := CmdGrep(&out, &errOut, "needle_token_123", dir, 20, true, false)
	if code != 0 {
		t.Fatalf("CmdGrep failed: %s", errOut.String())
	}
	got := out.String()
	if !strings.Contains(got, "app.go:2") {
		t.Fatalf("expected match in app.go, got:\n%s", got)
	}
	if strings.Contains(got, "disguised.txt") || strings.Contains(got, "payload.bin") || strings.Contains(got, "huge.log") {
		t.Fatalf("unexpected match in skipped file, got:\n%s", got)
	}

	// Direct search on huge.log must still work via streaming
	out.Reset()
	errOut.Reset()
	code = CmdGrep(&out, &errOut, "needle_token_123", hugeFile, 20, true, false)
	if code != 0 {
		t.Fatalf("direct CmdGrep on hugeFile failed: %s", errOut.String())
	}
	if !strings.Contains(out.String(), "huge.log:2") {
		t.Fatalf("expected match on direct hugeFile search, got:\n%s", out.String())
	}
}

func TestGrepHandlesMinifiedLongLines(t *testing.T) {
	dir := t.TempDir()
	minFile := filepath.Join(dir, "bundle.min.js")
	// Line 1 > 64KB, Line 2 has target symbol
	line1 := strings.Repeat("x", maxScanLineBytes+5000)
	line2 := "function targetHandler() { return 42; }"
	if err := os.WriteFile(minFile, []byte(line1+"\n"+line2+"\n"), 0644); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	code := CmdGrep(&out, &errOut, "targetHandler", dir, 10, true, false)
	if code != 0 {
		t.Fatalf("CmdGrep failed: %s", errOut.String())
	}
	if !strings.Contains(out.String(), "bundle.min.js:2") {
		t.Fatalf("expected match on line 2 after oversized line, got:\n%s", out.String())
	}
}

func TestGrepMultiplePatternsAndViteFailureDiagnostics(t *testing.T) {
	dir := t.TempDir()
	f1 := filepath.Join(dir, "a.ts")
	_ = os.WriteFile(f1, []byte("const a = \"alpha\"quote\";\nconst b = 'beta|pipe';\n"), 0644)

	var out, errOut bytes.Buffer
	code := CmdGrep(&out, &errOut, `alpha"quote`, dir, 10, true, false, `beta|pipe`)
	if code != 0 {
		t.Fatalf("CmdGrep multi-pattern failed: %s", errOut.String())
	}
	got := out.String()
	if !strings.Contains(got, "a.ts:1") || !strings.Contains(got, "a.ts:2") {
		t.Fatalf("expected matches on lines 1 and 2, got:\n%s", got)
	}

	viteLines := []string{
		"vite v6.0.0 building for production...",
		"transforming...",
		"✓ 42 modules transformed.",
		"✗ Build failed in 1.12s",
		"error during build:",
		"src/App.tsx:18:12: ERROR: Expected \";\" but found \"const\"",
		"    at failureErrorWithLog (node_modules/esbuild/lib/main.js:1472:15)",
	}
	hs := extractHighSignalFailure(viteLines, 40)
	joined := strings.Join(hs, "\n")
	if !strings.Contains(joined, "✗ Build failed") || !strings.Contains(joined, "src/App.tsx:18:12:") {
		t.Fatalf("expected Vite/esbuild failure diagnostics, got:\n%s", joined)
	}
}

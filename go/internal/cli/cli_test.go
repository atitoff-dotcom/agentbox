package cli_test

import (
	"bytes"
	"strconv"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentbox/internal/cli"
)

func runCmd(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var outB, errB bytes.Buffer
	code := cli.RunCLI(args, &outB, &errB)
	return outB.String(), errB.String(), code
}

func TestLocalFileWorkflow(t *testing.T) {
	tmp := t.TempDir()
	samplePy := filepath.Join(tmp, "sample.py")

	// 1. Write file
	src := "def greet(name: str) -> str:\n    return f'Hello, {name}'\n"
	if err := os.WriteFile(samplePy, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}

	// 2. View
	out, errOut, code := runCmd(t, "-t", "local", "view", samplePy)
	if code != 0 || !strings.Contains(out, "def greet") {
		t.Fatalf("view failed (code %d): out=%q err=%q", code, out, errOut)
	}

	// 3. Outline (Python AST)
	out, errOut, code = runCmd(t, "-t", "local", "outline", samplePy)
	if code != 0 || !strings.Contains(out, "greet") {
		t.Fatalf("outline failed (code %d): out=%q err=%q", code, out, errOut)
	}

	// 4. Get-fn
	out, errOut, code = runCmd(t, "-t", "local", "get-fn", samplePy, "greet")
	if code != 0 || !strings.Contains(out, "Hello, {name}") {
		t.Fatalf("get-fn failed (code %d): out=%q err=%q", code, out, errOut)
	}

	// 5. Grep
	out, errOut, code = runCmd(t, "-t", "local", "grep", "greet", tmp)
	if code != 0 || !strings.Contains(out, "sample.py") {
		t.Fatalf("grep failed (code %d): out=%q err=%q", code, out, errOut)
	}

	// 6. Py eval
	out, errOut, code = runCmd(t, "-t", "local", "py", "print(2 + 2)")
	if code != 0 || !strings.Contains(out, "4") {
		t.Fatalf("py failed (code %d): out=%q err=%q", code, out, errOut)
	}
}

func TestImprovementsBatch(t *testing.T) {
	tmp := t.TempDir()

	// 1. Grep ignores graphify-out/
	graphDir := filepath.Join(tmp, "app", "graphify-out", "cache")
	if err := os.MkdirAll(graphDir, 0755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(graphDir, "ast.json"), []byte(`{"symbol": "local_vars"}`), 0644)
	_ = os.WriteFile(filepath.Join(tmp, "app", "main.go"), []byte("package app\nvar local_vars = 1\n"), 0644)

	out, errOut, code := runCmd(t, "-t", "local", "grep", "local_vars", filepath.Join(tmp, "app"))
	if code != 0 || strings.Contains(out, "graphify-out") || !strings.Contains(out, "main.go") {
		t.Fatalf("grep graphify-out filter failed (code %d): out=%q err=%q", code, out, errOut)
	}

	// 2. Native mv and rm with Cyrillic + spaces
	srcFile := filepath.Join(tmp, "исходный файл.txt")
	_ = os.WriteFile(srcFile, []byte("привет"), 0644)
	dstFile := filepath.Join(tmp, "новая папка", "итоговый файл.txt")

	out, errOut, code = runCmd(t, "-t", "local", "mv", srcFile, dstFile)
	if code != 0 {
		t.Fatalf("mv failed (code %d): out=%q err=%q", code, out, errOut)
	}
	if _, err := os.Stat(dstFile); err != nil {
		t.Fatalf("moved file missing: %v", err)
	}

	// Directory rm without -r must fail
	subDir := filepath.Join(tmp, "новая папка")
	_, errOut, code = runCmd(t, "-t", "local", "rm", subDir)
	if code == 0 || !strings.Contains(errOut, "-r") {
		t.Fatalf("expected error removing dir without -r, got code=%d err=%q", code, errOut)
	}

	// Directory rm with -r succeeds
	out, errOut, code = runCmd(t, "-t", "local", "rm", "-r", subDir)
	if code != 0 {
		t.Fatalf("rm -r failed (code %d): out=%q err=%q", code, out, errOut)
	}

	// 3. Read-only target blocks rm and mv
	cfgPath := filepath.Join(tmp, ".agentbox.json")
	_ = os.WriteFile(cfgPath, []byte(`{"targets":{"ro":{"host":"","cwd":` + strconv.Quote(tmp) + `,"readonly":true}}}`), 0644)
	_ = os.WriteFile(filepath.Join(tmp, "keep.txt"), []byte("keep"), 0644)
	_, errOut, code = runCmd(t, "-C", tmp, "-t", "ro", "rm", filepath.Join(tmp, "keep.txt"))
	if code == 0 || !strings.Contains(errOut, "READ-ONLY") {
		t.Fatalf("expected READ-ONLY block on rm, got code=%d err=%q", code, errOut)
	}
	_, errOut, code = runCmd(t, "-C", tmp, "-t", "ro", "mv", filepath.Join(tmp, "keep.txt"), filepath.Join(tmp, "moved.txt"))
	if code == 0 || !strings.Contains(errOut, "READ-ONLY") {
		t.Fatalf("expected READ-ONLY block on mv, got code=%d err=%q", code, errOut)
	}
}

func TestGrepMultiFlagCLI(t *testing.T) {
	tmp := t.TempDir()
	_ = os.WriteFile(filepath.Join(tmp, "sample.txt"), []byte("first_token\nsecond|quoted\"token\n"), 0644)
	out, errOut, code := runCmd(t, "-t", "local", "grep", "-F", "-e", "first_token", "-e", `second|quoted"token`, tmp)
	if code != 0 || !strings.Contains(out, "sample.txt:1") || !strings.Contains(out, "sample.txt:2") {
		t.Fatalf("grep -e failed (code %d): out=%q err=%q", code, out, errOut)
	}
}

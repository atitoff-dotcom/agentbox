package cli_test

import (
	"bytes"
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

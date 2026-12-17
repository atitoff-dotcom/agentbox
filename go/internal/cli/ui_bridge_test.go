package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentbox/internal/config"
)

func TestBridgePatchAndHeredoc(t *testing.T) {
	tmp := t.TempDir()
	f1 := filepath.Join(tmp, "a.go")
	f2 := filepath.Join(tmp, "b.go")
	_ = os.WriteFile(f1, []byte("package demo\nfunc A() int { return 1 }\n"), 0644)
	_ = os.WriteFile(f2, []byte("package demo\nfunc B() int { return 2 }\n"), 0644)

	badMsg := "```\n# PATCH:\n<<< FILE: " + f1 + "\n<<< SEARCH\nreturn 1\n===\nreturn 10\n>>>\n<<< FILE: " + f2 + "\n<<< SEARCH\nreturn 2\n===\nreturn 20 {{{ broken syntax\n>>>\n```"
	pl := extractBridgePayload(badMsg)
	if pl == nil || pl.kind != "patch" || len(pl.patches) != 2 {
		t.Fatalf("expected 2 patch blocks, got %+v", pl)
	}
	var out, errOut bytes.Buffer
	cfg := config.LoadConfig(tmp)
	if code := runPatchBatch(cfg, "", pl.patches, &out, &errOut); code == 0 {
		t.Fatalf("expected batch patch to fail on syntax error")
	}
	raw1, _ := os.ReadFile(f1)
	if !strings.Contains(string(raw1), "return 1 }") {
		t.Fatalf("expected f1 to be rolled back atomically, got: %s", string(raw1))
	}

	okMsg := "```\n# PATCH:\n<<< FILE: " + f1 + "\n<<< SEARCH\nreturn 1\n===\nreturn 10\n>>>\n<<< FILE: " + f2 + "\n<<< SEARCH\nreturn 2\n===\nreturn 20\n>>>\n```"
	pl2 := extractBridgePayload(okMsg)
	out.Reset()
	errOut.Reset()
	if code := runPatchBatch(cfg, "", pl2.patches, &out, &errOut); code != 0 {
		t.Fatalf("expected batch patch to succeed, err=%s", errOut.String())
	}
	raw1, _ = os.ReadFile(f1)
	raw2, _ := os.ReadFile(f2)
	if !strings.Contains(string(raw1), "return 10") || !strings.Contains(string(raw2), "return 20") {
		t.Fatalf("unexpected file contents after patch: %s | %s", string(raw1), string(raw2))
	}

	hdMsg := "```bash\nagentbox write " + filepath.Join(tmp, "note.txt") + " << 'EOF'\nline 1\nline \"2\"\nEOF\n```"
	pl3 := extractBridgePayload(hdMsg)
	if pl3 == nil || pl3.kind != "commands" || len(pl3.commands) != 1 || !strings.Contains(pl3.commands[0].stdin, "line \"2\"") {
		t.Fatalf("heredoc parsing failed: %+v", pl3)
	}

	pyDashHd := "```bash\nagentbox py - << 'EOF'\nprint(123)\nEOF\n```"
	pl4 := extractBridgePayload(pyDashHd)
	if pl4 == nil || pl4.kind != "commands" || len(pl4.commands) != 1 || pl4.commands[0].line != "agentbox py -" || pl4.commands[0].stdin != "print(123)" {
		t.Fatalf("heredoc with '-' flag should not append duplicate --stdin: %+v", pl4)
	}
}

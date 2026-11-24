package worker

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGoAndRustSyntaxValidation(t *testing.T) {
	if errMsg := validateSyntax("main.go", "", "package main\nfunc main() {\n"); errMsg == "" {
		t.Fatal("expected Go syntax error for unclosed brace")
	}
	if errMsg := validateSyntax("main.go", "", "package main\nfunc main() {}\n"); errMsg != "" {
		t.Fatalf("unexpected Go syntax error: %s", errMsg)
	}

	validRust := `
fn main() {
    let raw = r#"unclosed { inside raw string"#;
    /* nested /* block comment { */ */
    let ch = '{';
    println!("{}", raw);
}
`
	if errMsg := validateSyntax("lib.rs", "", validRust); errMsg != "" {
		t.Fatalf("unexpected Rust syntax error: %s", errMsg)
	}
	if errMsg := validateSyntax("lib.rs", "", "fn broken() {\n    let x = [1, 2;\n}\n"); errMsg == "" {
		t.Fatal("expected Rust syntax error for mismatched bracket")
	}
}

func TestGoAndRustOutlineAndGetFn(t *testing.T) {
	tmp := t.TempDir()

	goFile := filepath.Join(tmp, "service.go")
	goSrc := `package svc

type Store interface {
	Get(id string) error
}

type Server struct {
	addr string
}

func (s *Server) Start() error {
	return nil
}
`
	if err := os.WriteFile(goFile, []byte(goSrc), 0644); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	if code := CmdOutline(&out, &errOut, []string{goFile}); code != 0 {
		t.Fatalf("CmdOutline go failed: %s", errOut.String())
	}
	gotGo := out.String()
	for _, want := range []string{"type Store interface", "Store.Get(...)", "type Server struct", "func (*Server) Start(...)"} {
		if !strings.Contains(gotGo, want) {
			t.Fatalf("expected %q in Go outline, got:\n%s", want, gotGo)
		}
	}

	out.Reset()
	if code := CmdGetFn(&out, &errOut, goFile, "Server.Start"); code != 0 {
		t.Fatalf("CmdGetFn go failed: %s", errOut.String())
	}
	if !strings.Contains(out.String(), "func (s *Server) Start() error") {
		t.Fatalf("unexpected get-fn output: %s", out.String())
	}

	rsFile := filepath.Join(tmp, "engine.rs")
	rsSrc := `pub struct Engine {
    workers: usize,
}

pub trait Runnable {
    fn run(&self);
}

impl Runnable for Engine {
    fn run(&self) {
        println!("running");
    }
}

impl Engine {
    pub async fn start(&mut self) -> Result<(), ()> {
        Ok(())
    }
}
`
	if err := os.WriteFile(rsFile, []byte(rsSrc), 0644); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	if code := CmdOutline(&out, &errOut, []string{rsFile}); code != 0 {
		t.Fatalf("CmdOutline rust failed: %s", errOut.String())
	}
	gotRs := out.String()
	for _, want := range []string{"pub struct Engine", "pub trait Runnable", "impl Runnable for Engine", "Engine::run", "Engine::start"} {
		if !strings.Contains(gotRs, want) {
			t.Fatalf("expected %q in Rust outline, got:\n%s", want, gotRs)
		}
	}

	out.Reset()
	if code := CmdGetFn(&out, &errOut, rsFile, "Engine::start"); code != 0 {
		t.Fatalf("CmdGetFn rust Engine::start failed: %s", errOut.String())
	}
	if !strings.Contains(out.String(), "pub async fn start") {
		t.Fatalf("unexpected Rust get-fn output: %s", out.String())
	}
}

func TestHighSignalFailureExtractionGoAndRust(t *testing.T) {
	rustLogs := []string{
		"   Compiling demo v0.1.0 (/tmp/demo)",
		"error[E0308]: mismatched types",
		"  --> src/main.rs:14:21",
		"   |",
		"14 |     let x: u32 = \"hello\";",
		"   |            ---   ^^^^^^^ expected `u32`, found `&str`",
		"   |",
		"For more information about this error, try `rustc --explain E0308`.",
		"error: could not compile `demo` (bin \"demo\") due to 1 previous error",
	}
	hsRust := extractHighSignalFailure(rustLogs, 20)
	joinedRust := strings.Join(hsRust, "\n")
	if !strings.Contains(joinedRust, "error[E0308]: mismatched types") || !strings.Contains(joinedRust, "--> src/main.rs:14:21") {
		t.Fatalf("expected Rust diagnostic lines, got:\n%s", joinedRust)
	}

	goLogs := []string{
		"=== RUN   TestCompute",
		"    calc_test.go:28: expected 42, got 0",
		"--- FAIL: TestCompute (0.00s)",
		"FAIL",
		"FAIL\t" + "pkg/calc\t0.012s",
	}
	hsGo := extractHighSignalFailure(goLogs, 20)
	joinedGo := strings.Join(hsGo, "\n")
	if !strings.Contains(joinedGo, "--- FAIL: TestCompute") || !strings.Contains(joinedGo, "FAIL\t" + "pkg/calc") {
		t.Fatalf("expected Go failure lines, got:\n%s", joinedGo)
	}
}

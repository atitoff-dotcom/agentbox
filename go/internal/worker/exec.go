package worker

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

func getLogDir() string {
	dir := filepath.Join(os.TempDir(), "agent_logs")
	_ = os.MkdirAll(dir, 0755)
	pruneOldLogs(dir, 48*time.Hour)
	return dir
}

func pruneOldLogs(dir string, maxAge time.Duration) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		if info, err := ent.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, ent.Name()))
		}
	}
}

func isVenvDir(p string) bool {
	if runtime.GOOS == "windows" {
		_, err := os.Stat(filepath.Join(p, "Scripts", "python.exe"))
		return err == nil
	}
	_, err := os.Stat(filepath.Join(p, "bin", "python"))
	return err == nil
}

func getVenvBinDir(venvPath string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(venvPath, "Scripts")
	}
	return filepath.Join(venvPath, "bin")
}

func getVenvPython(venvPath string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(venvPath, "Scripts", "python.exe")
	}
	p3 := filepath.Join(venvPath, "bin", "python3")
	if _, err := os.Stat(p3); err == nil {
		return p3
	}
	return filepath.Join(venvPath, "bin", "python")
}

func findVirtualenv(workDir, explicitVenv string) string {
	if explicitVenv != "" {
		cand := explicitVenv
		if !filepath.IsAbs(cand) {
			cand = filepath.Join(workDir, cand)
		}
		if isVenvDir(cand) {
			return cand
		}
	}
	curr := workDir
	for {
		for _, name := range []string{".venv", "venv", ".agentbox/venv"} {
			cand := filepath.Join(curr, filepath.FromSlash(name))
			if isVenvDir(cand) {
				return cand
			}
		}
		if _, err := os.Stat(filepath.Join(curr, ".git")); err == nil {
			break
		}
		parent := filepath.Dir(curr)
		if parent == curr {
			break
		}
		curr = parent
	}
	return ""
}

func venvLabel(workDir, venvDir string) string {
	if venvDir == "" {
		return ""
	}
	if rel, err := filepath.Rel(workDir, venvDir); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return filepath.Base(venvDir)
}

func prepareEnvForCmd(workDir, explicitVenv string) ([]string, string) {
	venvDir := findVirtualenv(workDir, explicitVenv)
	env := os.Environ()
	var updated []string
	binDir := ""
	if venvDir != "" {
		binDir = getVenvBinDir(venvDir)
	}
	pathSet := false
	for _, kv := range env {
		upper := strings.ToUpper(kv)
		if binDir != "" && strings.HasPrefix(upper, "PATH=") {
			parts := strings.SplitN(kv, "=", 2)
			updated = append(updated, parts[0]+"="+binDir+string(os.PathListSeparator)+parts[len(parts)-1])
			pathSet = true
		} else if strings.HasPrefix(upper, "VIRTUAL_ENV=") || strings.HasPrefix(upper, "PYTHONUTF8=") || strings.HasPrefix(upper, "PYTHONIOENCODING=") {
			continue
		} else {
			updated = append(updated, kv)
		}
	}
	if binDir != "" {
		if !pathSet {
			updated = append(updated, "PATH="+binDir)
		}
		updated = append(updated, "VIRTUAL_ENV="+venvDir)
	}
	updated = append(updated, "PYTHONUTF8=1", "PYTHONIOENCODING=utf-8")
	return updated, venvDir
}

func formatDuration(d time.Duration) string {
	sec := d.Seconds()
	if sec < 60 {
		return fmt.Sprintf("%.2fs", sec)
	}
	m := int(sec) / 60
	s := int(sec) % 60
	return fmt.Sprintf("%dm %ds", m, s)
}

func resolveWorkDir(cwd string) string {
	if cwd == "" {
		wd, _ := os.Getwd()
		return wd
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return cwd
	}
	return abs
}

// CmdRun executes a shell command silently and returns compact sliced output.
var (
	goErrLocRx   = regexp.MustCompile(`^[^\s:]+\.go:\d+(?::\d+)?:`)
	rustErrRx    = regexp.MustCompile(`^(?:error(?:\[E\d+\])?:|thread '[^']+' panicked at)`)
	rustArrowRx  = regexp.MustCompile(`^\s*-->\s+[^\s:]+\.rs:\d+:\d+`)
	jsErrLocRx   = regexp.MustCompile(`^(?:file:///)?[^\s:()]+\.(?:js|jsx|ts|tsx|mjs|cjs|vue|svelte)(?::\d+(?::\d+)?|\(\d+,\d+\)):`)
	viteErrRx    = regexp.MustCompile(`^(?:\[vite\]|✗ Build failed|RollupError:|RolldownError:|BuildError:|✘ \[ERROR\]|ERROR in )`)
	nodeErrRx    = regexp.MustCompile(`^(?:SyntaxError|ReferenceError|TypeError|RangeError|Error):\s+`)
)

func extractHighSignalFailure(lines []string, maxLines int) []string {
	if maxLines <= 0 {
		maxLines = 40
	}
	seen := make(map[int]bool)
	var out []string
	addRange := func(from, to int) {
		if from < 0 {
			from = 0
		}
		if to >= len(lines) {
			to = len(lines) - 1
		}
		for i := from; i <= to; i++ {
			if !seen[i] {
				seen[i] = true
				out = append(out, lines[i])
			}
		}
	}

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		// Go compiler / go vet / go test failures
		if goErrLocRx.MatchString(trimmed) ||
			strings.HasPrefix(trimmed, "--- FAIL:") ||
			strings.HasPrefix(trimmed, "FAIL\t") ||
			strings.HasPrefix(trimmed, "panic:") {
			addRange(i, i+4)
			continue
		}
		// Rust cargo / rustc / cargo test failures
		if rustErrRx.MatchString(trimmed) ||
			rustArrowRx.MatchString(line) ||
			(strings.HasPrefix(trimmed, "---- ") && strings.HasSuffix(trimmed, " stdout ----")) {
			addRange(i, i+4)
			continue
		}
		// Python pytest / traceback failures
		if strings.HasPrefix(trimmed, "FAILURES:") ||
			strings.HasPrefix(trimmed, "ERROR:") ||
			strings.HasPrefix(trimmed, "Traceback (most recent call last):") ||
			strings.HasPrefix(trimmed, "E   ") {
			addRange(i, i+3)
			continue
		}
		// JS / TS / Vite / Rolldown / esbuild failures
		if viteErrRx.MatchString(trimmed) || jsErrLocRx.MatchString(trimmed) || nodeErrRx.MatchString(trimmed) {
			addRange(i-1, i+6)
		}
	}

	if len(out) > maxLines {
		out = out[:maxLines]
	}
	return out
}

func CmdRun(out, errOut io.Writer, rawCmd, cwd string, tail, head, timeoutSec int, venv string, silent bool) int {
	logDir := getLogDir()
	taskID := fmt.Sprintf("task_%d", time.Now().UnixMilli()%1000000)
	logFile := filepath.Join(logDir, taskID+".log")

	workDir := resolveWorkDir(cwd)
	env, venvDir := prepareEnvForCmd(workDir, venv)
	vLabel := venvLabel(workDir, venvDir)
	start := time.Now()

	var ctx context.Context
	var cancel context.CancelFunc
	if timeoutSec > 0 {
		ctx, cancel = context.WithTimeout(context.Background(), time.Duration(timeoutSec)*time.Second)
	} else {
		ctx, cancel = context.WithCancel(context.Background())
	}
	defer cancel()

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "cmd", "/C", rawCmd)
	} else {
		cmd = exec.CommandContext(ctx, "sh", "-c", rawCmd)
	}
	cmd.Dir = workDir
	cmd.Env = env

	var combined bytes.Buffer
	cmd.Stdout = &combined
	cmd.Stderr = &combined

	err := cmd.Run()
	retCode := 0
	if ctx.Err() == context.DeadlineExceeded {
		retCode = -1
		combined.WriteString("\n=== ERROR: Timeout expired\n")
	} else if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			retCode = exitErr.ExitCode()
		} else {
			retCode = 1
		}
	}

	duration := time.Since(start)
	durStr := formatDuration(duration)

	venvNote := ""
	if vLabel != "" {
		venvNote = fmt.Sprintf(" (venv: %s)", vLabel)
	}
	headerMeta := fmt.Sprintf("=== Command: %s%s\n=== CWD: %s\n=== Started: %s\n\n", rawCmd, venvNote, workDir, start.Format(time.ANSIC))
	_ = os.WriteFile(logFile, []byte(headerMeta+combined.String()), 0644)

	lines := splitLines(combined.String())
	if tail <= 0 && head <= 0 && !silent {
		tail = 15
	}

	vTag := ""
	if vLabel != "" {
		vTag = fmt.Sprintf(" [%s]", vLabel)
	}

	if retCode == 0 {
		fmt.Fprintf(out, "OK [exit 0, %s]%s Log: %s\n", durStr, vTag, logFile)
		if silent || tail == 0 {
			return 0
		}
		if len(lines) <= 15 {
			if len(lines) > 0 {
				fmt.Fprintln(out, strings.Join(lines, "\n"))
			}
		} else if head > 0 {
			sliceEnd := head
			if sliceEnd > len(lines) {
				sliceEnd = len(lines)
			}
			fmt.Fprintf(out, "--- Output Head (%d of %d lines) ---\n", sliceEnd, len(lines))
			fmt.Fprintln(out, strings.Join(lines[:sliceEnd], "\n"))
		} else if tail > 0 {
			sliceStart := len(lines) - tail
			if sliceStart < 0 {
				sliceStart = 0
			}
			slice := lines[sliceStart:]
			fmt.Fprintf(out, "--- Output Tail (%d of %d lines) ---\n", len(slice), len(lines))
			fmt.Fprintln(out, strings.Join(slice, "\n"))
		}
		return 0
	}

	fmt.Fprintf(out, "FAILED [exit %d, %s]%s Log: %s\n", retCode, durStr, vTag, logFile)
	tCount := tail
	if tCount <= 0 || (tCount == 15 && !silent) {
		tCount = 40
	}
	if hs := extractHighSignalFailure(lines, tCount); len(hs) > 0 {
		fmt.Fprintf(out, "--- High-Signal Failure Diagnostics (%d lines) ---\n", len(hs))
		fmt.Fprintln(out, strings.Join(hs, "\n"))
		return retCode
	}
	sliceStart := len(lines) - tCount
	if sliceStart < 0 {
		sliceStart = 0
	}
	tailSlice := lines[sliceStart:]
	fmt.Fprintf(out, "--- Failure Tail (%d lines) ---\n", len(tailSlice))
	fmt.Fprintln(out, strings.Join(tailSlice, "\n"))
	return retCode
}

// CmdPy runs Python code via external python3/venv interpreter over stdin.
func CmdPy(out, errOut io.Writer, code, cwd string, scriptArgs []string, tail, maxLines, timeoutSec int, venv string) int {
	logDir := getLogDir()
	taskID := fmt.Sprintf("py_%d", time.Now().UnixMilli()%1000000)
	logFile := filepath.Join(logDir, taskID+".log")

	workDir := resolveWorkDir(cwd)
	env, venvDir := prepareEnvForCmd(workDir, venv)
	vLabel := venvLabel(workDir, venvDir)

	pyExe := ""
	if venvDir != "" {
		pyExe = getVenvPython(venvDir)
	} else {
		cands := []string{"python3", "python"}
		if runtime.GOOS == "windows" {
			cands = []string{"python", "python3"}
		}
		for _, cand := range cands {
			if p, err := exec.LookPath(cand); err == nil {
				if runtime.GOOS == "windows" && strings.Contains(strings.ToLower(p), `\windowsapps\python`) {
					continue
				}
				pyExe = p
				break
			}
		}
	}
	if pyExe == "" {
		fmt.Fprintln(errOut, "ERROR: Python interpreter not found on target host")
		return 1
	}

	var ctx context.Context
	var cancel context.CancelFunc
	if timeoutSec > 0 {
		ctx, cancel = context.WithTimeout(context.Background(), time.Duration(timeoutSec)*time.Second)
	} else {
		ctx, cancel = context.WithCancel(context.Background())
	}
	defer cancel()

	cmdArgs := append([]string{"-"}, scriptArgs...)
	cmd := exec.CommandContext(ctx, pyExe, cmdArgs...)
	cmd.Dir = workDir
	cmd.Env = env
	cmd.Stdin = strings.NewReader(code)

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	start := time.Now()
	err := cmd.Run()
	retCode := 0
	if ctx.Err() == context.DeadlineExceeded {
		retCode = -1
		stderrBuf.WriteString("\n=== ERROR: Python execution timeout expired\n")
	} else if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			retCode = exitErr.ExitCode()
		} else {
			retCode = 1
		}
	}

	duration := time.Since(start)
	durStr := formatDuration(duration)

	if maxLines <= 0 {
		maxLines = 30
	}
	if tail <= 0 {
		tail = 30
	}
	vTag := ""
	if vLabel != "" {
		vTag = fmt.Sprintf(" [%s]", vLabel)
	}

	writeLog := func() {
		logBody := fmt.Sprintf("=== Python Eval: %s -\n=== CWD: %s\n\n=== CODE ===\n%s\n\n=== STDOUT ===\n%s\n\n=== STDERR ===\n%s\n\n=== Exit Code: %d ===\n",
			pyExe, workDir, code, stdoutBuf.String(), stderrBuf.String(), retCode)
		_ = os.WriteFile(logFile, []byte(logBody), 0644)
	}

	if retCode == 0 {
		outLines := splitLines(stdoutBuf.String())
		if len(outLines) == 0 {
			fmt.Fprintf(out, "OK [exit 0, %s]%s\n", durStr, vTag)
		} else if len(outLines) <= maxLines {
			fmt.Fprintf(out, "OK [exit 0, %s]%s\n", durStr, vTag)
			fmt.Fprintln(out, strings.Join(outLines, "\n"))
		} else {
			writeLog()
			sliceStart := len(outLines) - tail
			if sliceStart < 0 {
				sliceStart = 0
			}
			slice := outLines[sliceStart:]
			fmt.Fprintf(out, "OK [exit 0, %s]%s Log: %s\n", durStr, vTag, logFile)
			fmt.Fprintf(out, "--- Output Tail (%d of %d lines) ---\n", len(slice), len(outLines))
			fmt.Fprintln(out, strings.Join(slice, "\n"))
		}
		return 0
	}

	writeLog()
	fmt.Fprintf(out, "FAILED [exit %d, %s]%s Log: %s\n", retCode, durStr, vTag, logFile)
	errLines := splitLines(stderrBuf.String())
	if len(errLines) == 0 {
		errLines = splitLines(stdoutBuf.String())
	}
	sliceStart := len(errLines) - tail
	if sliceStart < 0 {
		sliceStart = 0
	}
	slice := errLines[sliceStart:]
	fmt.Fprintf(out, "--- Failure Tail (%d lines) ---\n", len(slice))
	fmt.Fprintln(out, strings.Join(slice, "\n"))
	return retCode
}

// CmdPip runs pip inside project virtualenv.
func CmdPip(out, errOut io.Writer, pipArgs, cwd, venv string) int {
	return CmdRun(out, errOut, "python -m pip "+pipArgs, cwd, 20, 0, 300, venv, false)
}

// CmdTest runs tests and extracts failure lines on non-zero exit.
func CmdTest(out, errOut io.Writer, rawCmd, cwd string, timeoutSec, maxLines int, venv string) int {
	if maxLines <= 0 {
		maxLines = 40
	}
	return CmdRun(out, errOut, rawCmd, cwd, maxLines, 0, timeoutSec, venv, false)
}

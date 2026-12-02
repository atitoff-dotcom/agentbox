package worker

import (
	"bytes"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
)

func runGitCmd(dir string, args ...string) (string, string, int) {
	fullArgs := append([]string{"-c", "core.quotepath=false"}, args...)
	cmd := exec.Command("git", fullArgs...)
	if dir != "" {
		cmd.Dir = dir
	}
	var outB, errB bytes.Buffer
	cmd.Stdout = &outB
	cmd.Stderr = &errB
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			code = 1
		}
	}
	return outB.String(), errB.String(), code
}

func CmdGitStatus(out, errOut io.Writer, path string) int {
	workDir := resolveWorkDir(path)
	stdout, stderr, code := runGitCmd(workDir, "status", "--porcelain=v1", "-b")
	if code != 0 {
		fmt.Fprintf(errOut, "ERROR: git status failed: %s\n", strings.TrimSpace(stderr))
		return code
	}
	lines := splitLines(stdout)
	if len(lines) == 0 {
		fmt.Fprintln(out, "=== GIT STATUS: clean ===")
		return 0
	}
	branch := strings.TrimPrefix(lines[len(lines)-len(lines)], "## ")
	changes := lines[1:]
	if len(changes) == 0 {
		fmt.Fprintf(out, "=== GIT STATUS (%s): clean ===\n", branch)
		return 0
	}
	fmt.Fprintf(out, "=== GIT STATUS (%s): %d changed files ===\n", branch, len(changes))
	for _, c := range changes {
		fmt.Fprintf(out, "  %s\n", c)
	}
	return 0
}

func CmdDiff(out, errOut io.Writer, path, rev string, cached bool, maxLines int) int {
	if maxLines <= 0 {
		maxLines = 150
	}
	workDir := resolveWorkDir("")
	targetArg := ""
	if path != "" {
		absP, err := filepath.Abs(path)
		if err == nil {
			workDir = findGitRoot(absP)
			if workDir == "" {
				workDir = filepath.Dir(absP)
			}
			targetArg = absP
		}
	}
	args := []string{"diff"}
	if cached {
		args = append(args, "--cached")
	}
	if rev != "" {
		args = append(args, rev)
	}
	if targetArg != "" {
		args = append(args, "--", targetArg)
	}
	stdout, stderr, code := runGitCmd(workDir, args...)
	if code != 0 {
		fmt.Fprintf(errOut, "ERROR: git diff failed: %s\n", strings.TrimSpace(stderr))
		return code
	}
	lines := splitLines(stdout)
	if len(lines) == 0 {
		fmt.Fprintln(out, "No diff changes.")
		return 0
	}
	if len(lines) > maxLines {
		fmt.Fprintln(out, strings.Join(lines[:maxLines], "\n"))
		fmt.Fprintf(out, "... [truncated %d more diff lines]\n", len(lines)-maxLines)
	} else {
		fmt.Fprintln(out, strings.Join(lines, "\n"))
	}
	return 0
}

func CmdGitLog(out, errOut io.Writer, path string, limit int) int {
	if limit <= 0 {
		limit = 10
	}
	workDir := resolveWorkDir(path)
	gitArgs := []string{"log", fmt.Sprintf("-n%d", limit), "--oneline", "--decorate"}
	if path != "" {
		if absP, err := filepath.Abs(path); err == nil {
			if root := findGitRoot(absP); root != "" {
				workDir = root
				if rel, err := filepath.Rel(root, absP); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
					gitArgs = append(gitArgs, "--", filepath.ToSlash(rel))
				}
			}
		}
	}
	stdout, stderr, code := runGitCmd(workDir, gitArgs...)
	if code != 0 {
		errMsg := strings.TrimSpace(stderr)
		if errMsg == "" {
			errMsg = strings.TrimSpace(stdout)
		}
		if errMsg == "" {
			errMsg = "<no output>"
		}
		fmt.Fprintf(errOut, "ERROR: git log failed (exit %d): %s\n", code, errMsg)
		return code
	}
	fmt.Fprintf(out, "=== GIT LOG (last %d) ===\n%s\n", limit, strings.TrimSpace(stdout))
	return 0
}

func CmdGitView(out, errOut io.Writer, path, rev string, start, end int) int {
	if rev == "" {
		rev = "HEAD"
	}
	absP, err := filepath.Abs(path)
	if err != nil {
		fmt.Fprintf(errOut, "ERROR: Invalid path: %s\n", path)
		return 1
	}
	root := findGitRoot(absP)
	if root == "" {
		fmt.Fprintf(errOut, "ERROR: Not a git repository: %s\n", path)
		return 1
	}
	rel, err := filepath.Rel(root, absP)
	if err != nil {
		rel = filepath.Base(absP)
	}
	spec := fmt.Sprintf("%s:%s", rev, filepath.ToSlash(rel))
	stdout, stderr, code := runGitCmd(root, "show", spec)
	if code != 0 {
		fmt.Fprintf(errOut, "ERROR: git show %s failed: %s\n", spec, strings.TrimSpace(stderr))
		return code
	}
	lines := splitLines(stdout)
	total := len(lines)
	s, e := 1, total
	if start > 1 {
		s = start
	}
	if end > 0 && end < total {
		e = end
	}
	fmt.Fprintf(out, "[%s @ %s: lines %d-%d of %d]\n", filepath.Base(path), rev, s, e, total)
	for i := s; i <= e && i <= total; i++ {
		fmt.Fprintf(out, "%4d | %s\n", i, lines[i-1])
	}
	return 0
}

func CmdGitFnHistory(out, errOut io.Writer, path, fnName string, limit int) int {
	if limit <= 0 {
		limit = 5
	}
	absP, _ := filepath.Abs(path)
	root := findGitRoot(absP)
	if root == "" {
		root = filepath.Dir(absP)
	}
	spec := fmt.Sprintf("-L:%s:%s", fnName, filepath.ToSlash(absP))
	stdout, stderr, code := runGitCmd(root, "log", fmt.Sprintf("-n%d", limit), spec)
	if code != 0 {
		fmt.Fprintf(errOut, "ERROR: git-fn-history failed: %s\n", strings.TrimSpace(stderr))
		return code
	}
	fmt.Fprintln(out, strings.TrimSpace(stdout))
	return 0
}

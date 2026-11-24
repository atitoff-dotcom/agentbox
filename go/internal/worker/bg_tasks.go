package worker

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

func bgTasksDir() string {
	dir := filepath.Join(getLogDir(), "bg_tasks")
	_ = os.MkdirAll(dir, 0755)
	return dir
}

func isProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if runtime.GOOS == "windows" {
		cmd := exec.Command("tasklist", "/FI", fmt.Sprintf("PID eq %d", pid), "/NH")
		out, err := cmd.Output()
		if err != nil {
			return false
		}
		return strings.Contains(string(out), strconv.Itoa(pid))
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = proc.Signal(os.Signal(nil))
	return err == nil
}

// CmdSpawn launches a background process and records its PID & log path.
func CmdSpawn(out, errOut io.Writer, rawCmd, cwd, venv string) int {
	workDir := resolveWorkDir(cwd)
	env, _ := prepareEnvForCmd(workDir, venv)
	taskID := fmt.Sprintf("bg_%d", time.Now().UnixMilli()%1000000)
	dir := bgTasksDir()
	logPath := filepath.Join(dir, taskID+".log")
	pidPath := filepath.Join(dir, taskID+".pid")

	logFile, err := os.Create(logPath)
	if err != nil {
		fmt.Fprintf(errOut, "ERROR: Failed to create log file: %v\n", err)
		return 1
	}

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("cmd", "/C", rawCmd)
	} else {
		cmd = exec.Command("sh", "-c", rawCmd)
	}
	cmd.Dir = workDir
	cmd.Env = env
	cmd.Stdout = logFile
	cmd.Stderr = logFile

	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		fmt.Fprintf(errOut, "ERROR: Failed to spawn process: %v\n", err)
		return 1
	}

	pid := cmd.Process.Pid
	_ = os.WriteFile(pidPath, []byte(fmt.Sprintf("%d\n%s\n%s", pid, rawCmd, logPath)), 0644)
	go func() {
		_ = cmd.Wait()
		_ = logFile.Close()
	}()

	fmt.Fprintf(out, "SPAWNED [id: %s, pid: %d] Log: %s\n", taskID, pid, logPath)
	return 0
}

// CmdStatus checks status of one or all background tasks.
func CmdStatus(out, errOut io.Writer, taskID string) int {
	dir := bgTasksDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		fmt.Fprintln(out, "No background tasks.")
		return 0
	}
	found := 0
	for _, ent := range entries {
		if !strings.HasSuffix(ent.Name(), ".pid") {
			continue
		}
		id := strings.TrimSuffix(ent.Name(), ".pid")
		if taskID != "" && id != taskID {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, ent.Name()))
		if err != nil {
			continue
		}
		parts := splitLines(string(raw))
		if len(parts) == 0 {
			continue
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(parts[len(parts)-len(parts)]))
		cmdLabel := ""
		if len(parts) > 1 {
			cmdLabel = parts[1]
		}
		state := "EXITED"
		if isProcessAlive(pid) {
			state = "RUNNING"
		}
		fmt.Fprintf(out, "Task: %s | PID: %d | Status: %s | Cmd: %s\n", id, pid, state, cmdLabel)
		found++
	}
	if found == 0 {
		fmt.Fprintln(out, "No matching background tasks found.")
	}
	return 0
}

// CmdLogs prints tail of background task log.
func CmdLogs(out, errOut io.Writer, taskID string, tailLines int) int {
	if tailLines <= 0 {
		tailLines = 40
	}
	logPath := filepath.Join(bgTasksDir(), taskID+".log")
	raw, err := os.ReadFile(logPath)
	if err != nil {
		fmt.Fprintf(errOut, "ERROR: Log not found for task %s\n", taskID)
		return 1
	}
	lines := splitLines(string(raw))
	start := len(lines) - tailLines
	if start < 0 {
		start = 0
	}
	fmt.Fprintf(out, "=== LOGS: %s (last %d of %d lines) ===\n", taskID, len(lines[start:]), len(lines))
	fmt.Fprintln(out, strings.Join(lines[start:], "\n"))
	return 0
}

// CmdKill terminates a background task by task_id.
func CmdKill(out, errOut io.Writer, taskID string) int {
	pidPath := filepath.Join(bgTasksDir(), taskID+".pid")
	raw, err := os.ReadFile(pidPath)
	if err != nil {
		fmt.Fprintf(errOut, "ERROR: Task not found: %s\n", taskID)
		return 1
	}
	parts := splitLines(string(raw))
	if len(parts) == 0 {
		return 1
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(parts[len(parts)-len(parts)]))
	if runtime.GOOS == "windows" {
		_ = exec.Command("taskkill", "/F", "/T", "/PID", strconv.Itoa(pid)).Run()
	} else if proc, err := os.FindProcess(pid); err == nil {
		_ = proc.Kill()
	}
	fmt.Fprintf(out, "OK: Killed task %s (PID %d)\n", taskID, pid)
	return 0
}

package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"agentbox/internal/config"
)

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func splitCommandLine(line string) []string {
	var args []string
	var cur strings.Builder
	var quote rune
	escaped := false
	for _, r := range line {
		if escaped {
			cur.WriteRune(r)
			escaped = false
			continue
		}
		if r == '\\' && quote == '"' {
			escaped = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
			continue
		}
		if r == '"' || r == '\'' {
			quote = r
			continue
		}
		if r == ' ' || r == '\t' {
			if cur.Len() > 0 {
				args = append(args, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteRune(r)
	}
	if cur.Len() > 0 {
		args = append(args, cur.String())
	}
	return args
}

type bridgePayload struct {
	kind     string
	commands []string
	fixCode  string
}

func extractBridgePayload(text string) *bridgePayload {
	norm := strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	var inFence bool
	var fenceLang string
	var fenceLines []string

	for _, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if strings.HasPrefix(trimmed, "```") {
			if !inFence {
				inFence = true
				fenceLang = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(trimmed, "```")))
				fenceLines = nil
			} else {
				inFence = false
				if (fenceLang == "python" || fenceLang == "py") && len(fenceLines) > 0 {
					for _, fl := range fenceLines {
						t := strings.TrimSpace(fl)
						if t != "" {
							if strings.HasPrefix(t, "# FIX:") {
								return &bridgePayload{kind: "fix", fixCode: strings.Join(fenceLines, "\n")}
							}
							break
						}
					}
				}
				var cmds []string
				for _, fl := range fenceLines {
					t := strings.TrimSpace(fl)
					if t == "agentbox" || strings.HasPrefix(t, "agentbox ") || strings.HasPrefix(t, "agentbox.exe ") {
						cmds = append(cmds, t)
					}
				}
				if len(cmds) > 0 {
					return &bridgePayload{kind: "commands", commands: cmds}
				}
			}
			continue
		}
		if inFence {
			fenceLines = append(fenceLines, rawLine)
		}
	}

	trimmedAll := strings.TrimSpace(text)
	if strings.HasPrefix(trimmedAll, "# FIX:") {
		return &bridgePayload{kind: "fix", fixCode: norm}
	}

	var standalone []string
	for _, rawLine := range lines {
		t := strings.TrimSpace(rawLine)
		if strings.HasPrefix(t, "agentbox ") || strings.HasPrefix(t, "agentbox.exe ") {
			standalone = append(standalone, t)
		}
	}
	if len(standalone) > 0 {
		return &bridgePayload{kind: "commands", commands: standalone}
	}
	return nil
}

func runFixPython(code string, venv string, out, errOut io.Writer) int {
	tmpFile, err := os.CreateTemp("", "agentbox_fix_*.py")
	if err != nil {
		fmt.Fprintf(errOut, "ERROR: Failed to create temp script: %v\n", err)
		return 1
	}
	tmpPath := tmpFile.Name()
	_, _ = tmpFile.WriteString(code)
	_ = tmpFile.Close()
	defer os.Remove(tmpPath)

	pyBin := "python"
	var candidates []string
	if venv != "" {
		candidates = append(candidates, filepath.Join(venv, "Scripts", "python.exe"), filepath.Join(venv, "bin", "python"))
	}
	candidates = append(candidates, filepath.Join(".venv", "Scripts", "python.exe"), filepath.Join("venv", "Scripts", "python.exe"))
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			pyBin = c
			break
		}
	}

	cmd := exec.Command(pyBin, "-X", "utf8", tmpPath)
	cmd.Env = append(os.Environ(), "PYTHONUTF8=1", "PYTHONIOENCODING=utf-8")
	cmd.Stdout = out
	cmd.Stderr = errOut
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		fmt.Fprintf(errOut, "ERROR: Python execution failed: %v\n", err)
		return 1
	}
	return 0
}


func RunClipboardBridge(noSubmit bool, defaultTarget string, out, errOut io.Writer) int {
	if runtime.GOOS != "windows" {
		fmt.Fprintln(errOut, "ERROR: Clipboard UI Bridge requires Windows.")
		return 1
	}
	cfg := config.LoadConfig("")
	cwd, _ := os.Getwd()

	fmt.Fprintln(out, "============================================================")
	fmt.Fprintln(out, "  AgentBox Go — Clipboard UI Bridge (ACTIVE)")
	fmt.Fprintln(out, "============================================================")
	fmt.Fprintf(out, "  Working Dir : %s\n", cwd)
	fmt.Fprintf(out, "  Auto-Submit : %v (--no-submit to disable)\n", !noSubmit)
	fmt.Fprintln(out, "  Auto-Mode   : TTY -> Clipboard Bridge | AI/Pipe -> background session daemon")
	fmt.Fprintln(out, "  Press Ctrl+C to stop.")
	fmt.Fprintln(out, "------------------------------------------------------------")

	var lastSeenHash, lastSentHash string
	if initText, err := getClipboardText(); err == nil && initText != "" {
		lastSeenHash = sha256Hex(initText)
	}
	lastSeq := getClipboardSeq()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	ticker := time.NewTicker(60 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-sigCh:
			fmt.Fprintln(out, "\n[Bridge] Shutting down...")
			return 0
		case <-ticker.C:
			if locked, title := pollF8WindowLock(); locked {
				fmt.Fprintf(out, "[%s] Window locked (F8): %s\n", time.Now().Format("15:04:05"), title)
			}
			seq := getClipboardSeq()
			if seq != 0 && seq == lastSeq {
				continue
			}
			lastSeq = seq
			text, err := getClipboardText()
			if err != nil || strings.TrimSpace(text) == "" {
				continue
			}
			h := sha256Hex(text)
			if h == lastSeenHash || h == lastSentHash {
				continue
			}
			lastSeenHash = h
			payload := extractBridgePayload(text)
			if payload == nil {
				continue
			}

			var outBuf, errBuf bytes.Buffer
			ts := time.Now().Format("15:04:05")
			if payload.kind == "fix" {
				fmt.Fprintf(out, "[%s] Executing # FIX: Python patch (%d chars)...\n", ts, len(payload.fixCode))
				tCfg := config.ResolveTarget(defaultTarget, cfg)
				code := runFixPython(payload.fixCode, tCfg.Venv, &outBuf, &errBuf)
				if code == 0 && outBuf.Len() == 0 && errBuf.Len() == 0 {
					outBuf.WriteString("OK: # FIX: script applied successfully.\n")
				}
			} else {
				fmt.Fprintf(out, "[%s] Executing %d command(s)...\n", ts, len(payload.commands))
				for _, rawCmd := range payload.commands {
					fmt.Fprintf(out, "  > %s\n", rawCmd)
					tokens := splitCommandLine(rawCmd)
					if len(tokens) > 0 && (tokens[0] == "agentbox" || tokens[0] == "agentbox.exe") {
						tokens = tokens[1:]
					}
					if len(tokens) == 0 {
						continue
					}
					if defaultTarget != "" {
						hasTarget := false
						for _, tk := range tokens {
							if tk == "-t" || tk == "--target" || strings.HasPrefix(tk, "--target=") {
								hasTarget = true
								break
							}
						}
						if !hasTarget {
							tokens = append([]string{"-t", defaultTarget}, tokens...)
						}
					}
					_ = RunCLI(tokens, &outBuf, &errBuf)
				}
			}

			var combined strings.Builder
			if outBuf.Len() > 0 {
				combined.WriteString(strings.TrimRight(outBuf.String(), "\r\n"))
			}
			if errBuf.Len() > 0 {
				if combined.Len() > 0 {
					combined.WriteString("\n")
				}
				combined.WriteString(strings.TrimRight(errBuf.String(), "\r\n"))
			}
			resultStr := combined.String()
			if resultStr == "" {
				resultStr = "(no output)"
			}

			lastSentHash = sha256Hex(resultStr)
			lastSeenHash = lastSentHash
			if err := setClipboardText(resultStr); err != nil {
				fmt.Fprintf(errOut, "[%s] ERROR setting clipboard: %v\n", ts, err)
				continue
			}
			lastSeq = getClipboardSeq()
			fmt.Fprintf(out, "[%s] Result copied to clipboard (%d chars).\n", ts, len(resultStr))

			if !noSubmit {
				sendPasteAndSubmit()
				fmt.Fprintf(out, "[%s] Auto-submitted response to active window.\n", ts)
			}
		}
	}
}

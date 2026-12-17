package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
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

	"agentbox/internal/client"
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

type patchBlock struct {
	file   string
	search string
	repl   string
}

type bridgeCommand struct {
	line  string
	stdin string
}

type bridgePayload struct {
	kind        string
	commands    []bridgeCommand
	fixCode     string
	patchTarget string
	patches     []patchBlock
}

func parsePatchBlocks(lines []string) (string, []patchBlock, error) {
	patchTarget := ""
	var blocks []patchBlock
	var curFile, state string
	var searchLines, replLines []string

	flush := func() error {
		if state == "" {
			return nil
		}
		if state != "replace" {
			return fmt.Errorf("incomplete # PATCH: block for %s (missing === separator)", curFile)
		}
		if curFile == "" {
			return fmt.Errorf("missing <<< FILE: header before <<< SEARCH")
		}
		blocks = append(blocks, patchBlock{file: curFile, search: strings.Join(searchLines, "\n"), repl: strings.Join(replLines, "\n")})
		state = ""
		searchLines = nil
		replLines = nil
		return nil
	}

	for _, raw := range lines {
		t := strings.TrimSpace(raw)
		if strings.HasPrefix(t, "# PATCH:") {
			toks := splitCommandLine(strings.TrimSpace(strings.TrimPrefix(t, "# PATCH:")))
			for i := 0; i < len(toks); i++ {
				if (toks[i] == "-t" || toks[i] == "--target") && i+1 < len(toks) {
					patchTarget = toks[i+1]
					i++
				}
			}
			continue
		}
		if strings.HasPrefix(t, "<<< FILE:") {
			if err := flush(); err != nil {
				return "", nil, err
			}
			curFile = strings.TrimSpace(strings.TrimPrefix(t, "<<< FILE:"))
			continue
		}
		if t == "<<< SEARCH" {
			if err := flush(); err != nil {
				return "", nil, err
			}
			state = "search"
			continue
		}
		if t == "===" && state == "search" {
			state = "replace"
			continue
		}
		if t == ">>>" && state == "replace" {
			if err := flush(); err != nil {
				return "", nil, err
			}
			continue
		}
		if state == "search" {
			searchLines = append(searchLines, raw)
		} else if state == "replace" {
			replLines = append(replLines, raw)
		}
	}
	if err := flush(); err != nil {
		return "", nil, err
	}
	if len(blocks) == 0 {
		return "", nil, fmt.Errorf("no valid <<< SEARCH / === / >>> blocks found in # PATCH:")
	}
	return patchTarget, blocks, nil
}

func parseBridgeCommands(lines []string) []bridgeCommand {
	var cmds []bridgeCommand
	for i := 0; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if !(t == "agentbox" || strings.HasPrefix(t, "agentbox ") || strings.HasPrefix(t, "agentbox.exe ")) {
			continue
		}
		if idx := strings.Index(t, "<<"); idx != -1 {
			cmdPart := strings.TrimSpace(t[:idx])
			delim := strings.Trim(strings.TrimSpace(t[idx+2:]), "'\"")
			if delim != "" {
				var body []string
				j := i + 1
				for ; j < len(lines); j++ {
					if strings.TrimSpace(lines[j]) == delim {
						break
					}
					body = append(body, lines[j])
				}
				i = j
				finalLine := cmdPart
				toks := splitCommandLine(cmdPart)
				hasStdinFlag := false
				for _, tok := range toks {
					if tok == "-" || tok == "--stdin" {
						hasStdinFlag = true
						break
					}
				}
				if !hasStdinFlag {
					finalLine = cmdPart + " --stdin"
				}
				cmds = append(cmds, bridgeCommand{line: finalLine, stdin: strings.Join(body, "\n")})
				continue
			}
		}
		cmds = append(cmds, bridgeCommand{line: t})
	}
	return cmds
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
				for _, fl := range fenceLines {
					t := strings.TrimSpace(fl)
					if t == "" {
						continue
					}
					if strings.HasPrefix(t, "# PATCH:") {
						pTarget, blocks, err := parsePatchBlocks(fenceLines)
						if err != nil {
							return &bridgePayload{kind: "patch_err", fixCode: err.Error()}
						}
						return &bridgePayload{kind: "patch", patchTarget: pTarget, patches: blocks}
					}
					if (fenceLang == "python" || fenceLang == "py" || fenceLang == "") && strings.HasPrefix(t, "# FIX:") {
						return &bridgePayload{kind: "fix", fixCode: strings.Join(fenceLines, "\n")}
					}
					break
				}
				if cmds := parseBridgeCommands(fenceLines); len(cmds) > 0 {
					return &bridgePayload{kind: "commands", commands: cmds}
				}
			}
			continue
		}
		if inFence {
			fenceLines = append(fenceLines, rawLine)
		}
	}

	trimmedAll := strings.TrimSpace(norm)
	if strings.HasPrefix(trimmedAll, "# PATCH:") {
		pTarget, blocks, err := parsePatchBlocks(lines)
		if err != nil {
			return &bridgePayload{kind: "patch_err", fixCode: err.Error()}
		}
		return &bridgePayload{kind: "patch", patchTarget: pTarget, patches: blocks}
	}
	if strings.HasPrefix(trimmedAll, "# FIX:") {
		return &bridgePayload{kind: "fix", fixCode: norm}
	}
	if standalone := parseBridgeCommands(lines); len(standalone) > 0 {
		return &bridgePayload{kind: "commands", commands: standalone}
	}
	return nil
}

func runPatchBatch(cfg *config.Config, targetName string, blocks []patchBlock, out, errOut io.Writer) int {
	target := config.ResolveTarget(targetName, cfg)
	if target.ReadOnly {
		fmt.Fprintf(errOut, "ERROR: Target '%s' is marked READ-ONLY. # PATCH: is forbidden.\n", target.Name)
		return 1
	}
	var applied []string
	for idx, b := range blocks {
		var stepOut, stepErr bytes.Buffer
		code := client.ExecuteAction(target.Host, target.Cwd, "patch", map[string]interface{}{
			"path":    b.file,
			"old_b64": base64.StdEncoding.EncodeToString([]byte(b.search)),
			"new_b64": base64.StdEncoding.EncodeToString([]byte(b.repl)),
		}, &stepOut, &stepErr)
		if code != 0 {
			fmt.Fprintf(errOut, "ERROR: # PATCH: failed at block %d (%s): %s\n", idx+1, b.file, strings.TrimSpace(stepErr.String()))
			for j := len(applied) - 1; j >= 0; j-- {
				var rbOut, rbErr bytes.Buffer
				_ = client.ExecuteAction(target.Host, target.Cwd, "rollback", map[string]interface{}{"path": applied[j]}, &rbOut, &rbErr)
			}
			if len(applied) > 0 {
				fmt.Fprintf(errOut, "Rolled back %d previously patched file(s).\n", len(applied))
			}
			return 1
		}
		applied = append(applied, b.file)
	}
	fmt.Fprintf(out, "OK: Applied %d # PATCH: block(s) across %d file(s).\n", len(blocks), len(applied))
	return 0
}

const fixPrelude = `from pathlib import Path as _Path
def patch_text(path, old, new):
    p = _Path(path)
    raw = p.read_bytes()
    nl = "\r\n" if b"\r\n" in raw else "\n"
    txt = raw.decode("utf-8").replace("\r\n", "\n")
    old_n, new_n = old.replace("\r\n", "\n"), new.replace("\r\n", "\n")
    cnt = txt.count(old_n)
    if cnt != 1:
        raise ValueError(f"patch_text: expected 1 match in {path}, found {cnt}")
    out = txt.replace(old_n, new_n, 1)
    p.write_bytes((out.replace("\n", "\r\n") if nl == "\r\n" else out).encode("utf-8"))

def patch_lines(path, start, end, new_text):
    p = _Path(path)
    raw = p.read_bytes()
    nl = "\r\n" if b"\r\n" in raw else "\n"
    lines = raw.decode("utf-8").replace("\r\n", "\n").split("\n")
    lines[start-1:end] = new_text.replace("\r\n", "\n").split("\n")
    p.write_bytes(nl.join(lines).encode("utf-8"))
`

func runFixPython(code string, venv string, out, errOut io.Writer) int {
	tmpFile, err := os.CreateTemp("", "agentbox_fix_*.py")
	if err != nil {
		fmt.Fprintf(errOut, "ERROR: Failed to create temp script: %v\n", err)
		return 1
	}
	tmpPath := tmpFile.Name()
	_, _ = tmpFile.WriteString(fixPrelude + "\n" + code)
	_ = tmpFile.Close()
	defer os.Remove(tmpPath)

	pyBin := "python"
	var candidates []string
	if venv != "" {
		candidates = append(candidates, filepath.Join(venv, "Scripts", "python.exe"), filepath.Join(venv, "bin", "python"))
	}
	candidates = append(candidates,
		filepath.Join(".venv", "Scripts", "python.exe"),
		filepath.Join("venv", "Scripts", "python.exe"),
		filepath.Join(".agentbox", "venv", "Scripts", "python.exe"),
		filepath.Join(".venv", "bin", "python"),
		filepath.Join("venv", "bin", "python"),
		filepath.Join(".agentbox", "venv", "bin", "python"),
	)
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
			if payload.kind == "patch_err" {
				fmt.Fprintf(&errBuf, "ERROR: %s\n", payload.fixCode)
			} else if payload.kind == "patch" {
				tName := defaultTarget
				if payload.patchTarget != "" {
					tName = payload.patchTarget
				}
				fmt.Fprintf(out, "[%s] Applying # PATCH: (%d block(s))...\n", ts, len(payload.patches))
				_ = runPatchBatch(cfg, tName, payload.patches, &outBuf, &errBuf)
			} else if payload.kind == "fix" {
				fmt.Fprintf(out, "[%s] Executing # FIX: Python patch (%d chars)...\n", ts, len(payload.fixCode))
				tCfg := config.ResolveTarget(defaultTarget, cfg)
				code := runFixPython(payload.fixCode, tCfg.Venv, &outBuf, &errBuf)
				if code == 0 && outBuf.Len() == 0 && errBuf.Len() == 0 {
					outBuf.WriteString("OK: # FIX: script applied successfully.\n")
				}
			} else {
				fmt.Fprintf(out, "[%s] Executing %d command(s)...\n", ts, len(payload.commands))
				for _, cmdItem := range payload.commands {
					fmt.Fprintf(out, "  > %s\n", cmdItem.line)
					tokens := splitCommandLine(cmdItem.line)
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
					if cmdItem.stdin != "" {
						rPipe, wPipe, pErr := os.Pipe()
						if pErr == nil {
							origStdin := os.Stdin
							os.Stdin = rPipe
							go func(data string) {
								_, _ = wPipe.WriteString(data)
								_ = wPipe.Close()
							}(cmdItem.stdin)
							_ = RunCLI(tokens, &outBuf, &errBuf)
							os.Stdin = origStdin
							_ = rPipe.Close()
							continue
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

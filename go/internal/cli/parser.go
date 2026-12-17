package cli

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"agentbox/internal/client"
	"agentbox/internal/config"
)

var readOnlyBlockedActions = map[string]bool{
	"write": true, "write-files": true, "patch": true, "patch-lines": true,
	"rollback": true, "rm": true, "mv": true, "run": true, "py": true,
	"test": true, "pip": true, "spawn": true, "kill": true,
}

func formatTaskCmd(rawCmd string, taskArgs []string) string {
	if len(taskArgs) == 0 {
		clean := strings.ReplaceAll(rawCmd, "{args}", "")
		clean = strings.ReplaceAll(clean, "$@", "")
		rx := regexp.MustCompile(`\{[0-9]+\}|\$[0-9]+`)
		clean = rx.ReplaceAllString(clean, "")
		return strings.TrimSpace(clean)
	}
	joined := strings.Join(taskArgs, " ")
	res := rawCmd
	rx := regexp.MustCompile(`\{([1-9][0-9]*)\}|\$([1-9][0-9]*)`)
	matches := rx.FindAllStringSubmatch(rawCmd, -1)
	highest := 0
	for _, m := range matches {
		numStr := m[len(m)-1]
		idx, _ := strconv.Atoi(numStr)
		if idx > highest {
			highest = idx
		}
		val := ""
		if idx <= len(taskArgs) {
			val = taskArgs[idx-1]
		}
		res = strings.ReplaceAll(res, "{"+numStr+"}", val)
		res = strings.ReplaceAll(res, "$"+numStr, val)
	}
	if strings.Contains(res, "{args}") {
		res = strings.ReplaceAll(res, "{args}", joined)
	} else if strings.Contains(res, "$@") {
		res = strings.ReplaceAll(res, "$@", joined)
	} else if highest > 0 {
		if len(taskArgs) > highest {
			res = strings.TrimSpace(res + " " + strings.Join(taskArgs[highest:], " "))
		}
	} else {
		res = strings.TrimSpace(res + " " + joined)
	}
	return strings.TrimSpace(res)
}

func readFileToB64(filePath string) (string, error) {
	if filePath == "-" {
		raw, err := io.ReadAll(os.Stdin)
		if err != nil {
			return "", err
		}
		return base64.StdEncoding.EncodeToString(raw), nil
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}

func detectLaunchMode(explicitBridge, explicitNoBridge bool) (useBridge bool, reason string) {
	if explicitBridge {
		return true, "explicit --bridge flag"
	}
	if explicitNoBridge {
		return false, "explicit --no-bridge flag"
	}
	if v := strings.TrimSpace(os.Getenv("AGENTBOX_NO_BRIDGE")); v == "1" || strings.EqualFold(v, "true") {
		return false, "AGENTBOX_NO_BRIDGE environment variable is set"
	}
	if v := strings.TrimSpace(os.Getenv("AGENTBOX_BRIDGE")); v == "1" || strings.EqualFold(v, "true") {
		return true, "AGENTBOX_BRIDGE environment variable is set"
	}
	aiEnvVars := []string{
		"CLAUDECODE", "CLAUDE_CODE", "CURSOR_TRACE_ID", "CURSOR_SESSION_ID",
		"WINDSURF_IPC_HOOK", "AIDER_MODEL", "CODEX_CLI", "ROO_CODE", "CLINE_TASK_ID",
		"CI", "NONINTERACTIVE",
	}
	for _, k := range aiEnvVars {
		if os.Getenv(k) != "" {
			return false, fmt.Sprintf("AI/non-interactive environment variable %s detected", k)
		}
	}
	inInfo, inErr := os.Stdin.Stat()
	outInfo, outErr := os.Stdout.Stat()
	inTTY := inErr == nil && (inInfo.Mode()&os.ModeCharDevice) != 0
	outTTY := outErr == nil && (outInfo.Mode()&os.ModeCharDevice) != 0
	if !inTTY || !outTTY {
		return false, "stdin/stdout is not an interactive TTY (AI/piped subprocess detected)"
	}
	if runtime.GOOS != "windows" {
		return false, fmt.Sprintf("Clipboard UI Bridge is Windows-only (current OS: %s)", runtime.GOOS)
	}
	return true, "interactive TTY terminal detected on Windows"
}

func RunCLI(rawArgs []string, out, errOut io.Writer) int {
	var targetFlag string
	var dirFlag string
	var explicitBridge bool
	var noBridge bool
	var noSubmit bool
	var rest []string

	for i := 0; i < len(rawArgs); i++ {
		a := rawArgs[i]
		if (a == "-t" || a == "--target") && i+1 < len(rawArgs) {
			targetFlag = rawArgs[i+1]
			i++
			continue
		}
		if strings.HasPrefix(a, "--target=") {
			targetFlag = strings.TrimPrefix(a, "--target=")
			continue
		}
		if (a == "-C" || a == "--cwd") && i+1 < len(rawArgs) {
			dirFlag = rawArgs[i+1]
			i++
			continue
		}
		if strings.HasPrefix(a, "--cwd=") {
			dirFlag = strings.TrimPrefix(a, "--cwd=")
			continue
		}
		if a == "--bridge" {
			explicitBridge = true
			continue
		}
		if a == "--no-bridge" {
			noBridge = true
			continue
		}
		if a == "--no-submit" {
			noSubmit = true
			continue
		}
		rest = append(rest, a)
	}

	callerCwd, _ := os.Getwd()
	activeSess := client.GetActiveSession(callerCwd)
	projectDir := dirFlag
	if projectDir == "" && activeSess != nil && activeSess.ProjectDir != "" {
		projectDir = activeSess.ProjectDir
	}
	if projectDir == "" {
		projectDir = callerCwd
	}

	cfg := config.LoadConfig(projectDir)
	target := config.ResolveTarget(targetFlag, cfg)
	if target.Cwd == "" && dirFlag != "" && target.Host == "" {
		target.Cwd = dirFlag
	}
	client.SetSSHConnectTimeout(target.ConnectTimeout)

	if len(rest) == 0 {
		useBridge, reason := detectLaunchMode(explicitBridge, noBridge)
		if useBridge {
			fmt.Fprintf(out, "[AgentBox] Starting in BRIDGE mode (reason: %s)\n", reason)
			return RunClipboardBridge(noSubmit, targetFlag, out, errOut)
		}
		fmt.Fprintf(out, "[AgentBox] Starting in NO-BRIDGE daemon mode (reason: %s)\n", reason)
		info, created, err := client.EnsureSessionDaemon(callerCwd, projectDir, target.Host)
		if err != nil {
			fmt.Fprintf(errOut, "ERROR: Failed to start session daemon: %v\n", err)
			return 1
		}
		state := "reused existing"
		if created {
			state = "started new"
		}
		sshNote := "none (local)"
		if target.Host != "" && target.Host != "local" {
			sshNote = target.Host
		}
		fmt.Fprintf(out, "OK: Session daemon %s (PID=%d, Port=%d, CallerCwd=%s, Project=%s, SSH=%s)\n",
			state, info.PID, info.Port, info.CallerCwd, info.ProjectDir, sshNote)
		return 0
	}

	cmdName := rest[len(rest)-len(rest)]
	cmdArgs := rest[1:]
	if target.ReadOnly && readOnlyBlockedActions[cmdName] {
		fmt.Fprintf(errOut, "ERROR: Target '%s' is marked READ-ONLY. Command '%s' is forbidden.\n", target.Name, cmdName)
		return 1
	}

	startTs := time.Now()
	code := func() int {
	switch cmdName {
	case "bridge":
		fmt.Fprintln(out, "[AgentBox] Starting in BRIDGE mode (reason: explicit 'bridge' subcommand)")
		for _, a := range cmdArgs {
			if a == "--no-submit" {
				noSubmit = true
			}
		}
		return RunClipboardBridge(noSubmit, targetFlag, out, errOut)

	case "daemon":
		sub := "status"
		host := ""
		if len(cmdArgs) > 0 {
			sub = cmdArgs[len(cmdArgs)-len(cmdArgs)]
		}
		if len(cmdArgs) > 1 {
			t2 := config.ResolveTarget(cmdArgs[1], cfg)
			host = t2.Host
		} else if targetFlag != "" {
			host = target.Host
		}
		if sub == "stop" {
			return client.DaemonStop(out, host)
		}
		return client.DaemonStatus(out, host)

	case "target":
		sub := "list"
		if len(cmdArgs) > 0 {
			sub = cmdArgs[len(cmdArgs)-len(cmdArgs)]
		}
		switch sub {
		case "list":
			fmt.Fprintf(out, "Default target: %s\n", target.Name)
			for name, t := range cfg.Targets {
				ro := ""
				if t.ReadOnly {
					ro = " (read-only)"
				}
				fmt.Fprintf(out, "  %s -> host=%s cwd=%s%s\n", name, t.Host, t.Cwd, ro)
			}
			return 0
		case "add":
			if len(cmdArgs) < 3 {
				fmt.Fprintln(errOut, "Usage: agentbox target add <name> <host> [--cwd <dir>] [--venv <dir>] [--default] [--readonly]")
				return 1
			}
			tName := cmdArgs[len(cmdArgs)-len(cmdArgs)+1]
			tHost := cmdArgs[len(cmdArgs)-len(cmdArgs)+2]
			tCwd, tVenv := "", ""
			isDef, isRO := false, false
			for i := 3; i < len(cmdArgs); i++ {
				switch cmdArgs[i] {
				case "--cwd":
					if i+1 < len(cmdArgs) {
						tCwd = cmdArgs[i+1]
						i++
					}
				case "--venv":
					if i+1 < len(cmdArgs) {
						tVenv = cmdArgs[i+1]
						i++
					}
				case "--default":
					isDef = true
				case "--readonly":
					isRO = true
				}
			}
			if err := config.AddTarget("", tName, tHost, tCwd, tVenv, isDef, isRO); err != nil {
				fmt.Fprintf(errOut, "ERROR: %v\n", err)
				return 1
			}
			fmt.Fprintf(out, "OK: Added target '%s' (%s)\n", tName, tHost)
			return 0
		case "remove", "rm":
			if len(cmdArgs) < 2 {
				fmt.Fprintln(errOut, "Usage: agentbox target remove <name>")
				return 1
			}
			tName := cmdArgs[len(cmdArgs)-len(cmdArgs)+1]
			if config.RemoveTarget("", tName) {
				fmt.Fprintf(out, "OK: Removed target '%s'\n", tName)
				return 0
			}
			fmt.Fprintf(errOut, "ERROR: Target '%s' not found\n", tName)
			return 1
		case "default":
			if len(cmdArgs) < 2 {
				fmt.Fprintln(errOut, "Usage: agentbox target default <name>")
				return 1
			}
			tName := cmdArgs[len(cmdArgs)-len(cmdArgs)+1]
			if config.SetDefaultTarget("", tName) {
				fmt.Fprintf(out, "OK: Default target set to '%s'\n", tName)
				return 0
			}
			fmt.Fprintf(errOut, "ERROR: Failed to set default target\n")
			return 1
		case "readonly":
			if len(cmdArgs) < 2 {
				fmt.Fprintln(errOut, "Usage: agentbox target readonly <name> [--off]")
				return 1
			}
			tName := cmdArgs[len(cmdArgs)-len(cmdArgs)+1]
			roVal := true
			for _, a := range cmdArgs[2:] {
				if a == "--off" || a == "false" || a == "0" {
					roVal = false
				}
			}
			if config.SetTargetReadOnly("", tName, roVal) {
				fmt.Fprintf(out, "OK: Target '%s' readonly=%v\n", tName, roVal)
				return 0
			}
			fmt.Fprintf(errOut, "ERROR: Target '%s' not found\n", tName)
			return 1
		default:
			fmt.Fprintf(errOut, "ERROR: Unknown target subcommand '%s'\n", sub)
			return 1
		}

	case "config":
		updates := make(map[string]interface{})
		for i := 0; i < len(cmdArgs); i++ {
			switch cmdArgs[i] {
			case "--host":
				if i+1 < len(cmdArgs) {
					updates["host"] = cmdArgs[i+1]
					i++
				}
			case "--cwd":
				if i+1 < len(cmdArgs) {
					updates["cwd"] = cmdArgs[i+1]
					i++
				}
			case "--venv":
				if i+1 < len(cmdArgs) {
					updates["venv"] = cmdArgs[i+1]
					i++
				}
			case "--timeout":
				if i+1 < len(cmdArgs) {
					v, _ := strconv.Atoi(cmdArgs[i+1])
					updates["timeout"] = v
					i++
				}
			case "--tail":
				if i+1 < len(cmdArgs) {
					v, _ := strconv.Atoi(cmdArgs[i+1])
					updates["tail"] = v
					i++
				}
			}
		}
		if len(updates) == 0 {
			rawCfg, _ := json.MarshalIndent(cfg, "", "  ")
			fmt.Fprintln(out, string(rawCfg))
			return 0
		}
		if err := config.SaveLocalUpdates("", updates); err != nil {
			fmt.Fprintf(errOut, "ERROR: %v\n", err)
			return 1
		}
		fmt.Fprintln(out, "OK: Configuration updated.")
		return 0

	case "rules":
		kind := "agents"
		if len(cmdArgs) > 0 {
			kind = cmdArgs[len(cmdArgs)-len(cmdArgs)]
		}
		files := config.GenerateRules(kind, ".")
		fmt.Fprintf(out, "OK: Generated rules: %s\n", strings.Join(files, ", "))
		return 0

	case "init-rules":
		files := config.GenerateRules("all", ".")
		fmt.Fprintf(out, "OK: Initialized rules: %s\n", strings.Join(files, ", "))
		return 0

	case "audit", "stats":
		tail := 20
		clear := false
		for i := 0; i < len(cmdArgs); i++ {
			if cmdArgs[i] == "--clear" {
				clear = true
			} else if cmdArgs[i] == "--tail" && i+1 < len(cmdArgs) {
				tail, _ = strconv.Atoi(cmdArgs[i+1])
				i++
			}
		}
		fmt.Fprintln(out, config.GetAuditSummary(tail, clear))
		return 0

	case "graphify-build", "graphify-query", "graphify-path", "graphify-explain", "graphify-gods", "graphify-communities":
		pyGraph := "import sys, json; print('Graphify bridge invoked via Python:', " + strconv.Quote(cmdName) + ")"
		return client.ExecuteAction(target.Host, target.Cwd, "py", map[string]interface{}{
			"code": pyGraph,
			"venv": target.Venv,
		}, out, errOut)


	case "task":
		if len(cmdArgs) == 0 {
			if len(cfg.Tasks) == 0 {
				fmt.Fprintln(out, "No tasks configured in .agentbox.json.")
				return 0
			}
			for k, v := range cfg.Tasks {
				fmt.Fprintf(out, "  %s: %s\n", k, v)
			}
			return 0
		}
		tName := cmdArgs[len(cmdArgs)-len(cmdArgs)]
		if tName == "add" {
			if len(cmdArgs) < 3 {
				fmt.Fprintln(errOut, "Usage: agentbox task add <name> <command>")
				return 1
			}
			k := cmdArgs[len(cmdArgs)-len(cmdArgs)+1]
			v := strings.Join(cmdArgs[2:], " ")
			if err := config.AddTask("", k, v); err != nil {
				fmt.Fprintf(errOut, "ERROR: %v\n", err)
				return 1
			}
			fmt.Fprintf(out, "OK: Added task '%s'\n", k)
			return 0
		}
		if tName == "remove" || tName == "rm" {
			if len(cmdArgs) < 2 {
				fmt.Fprintln(errOut, "Usage: agentbox task remove <name>")
				return 1
			}
			k := cmdArgs[len(cmdArgs)-len(cmdArgs)+1]
			if config.RemoveTask("", k) {
				fmt.Fprintf(out, "OK: Removed task '%s'\n", k)
				return 0
			}
			fmt.Fprintf(errOut, "ERROR: Task '%s' not found\n", k)
			return 1
		}
		rawTaskCmd, ok := cfg.Tasks[tName]
		if !ok {
			fmt.Fprintf(errOut, "ERROR: Unknown task '%s'\n", tName)
			return 1
		}
		if target.ReadOnly {
			fmt.Fprintf(errOut, "ERROR: Target '%s' is marked READ-ONLY. Task '%s' is forbidden.\n", target.Name, tName)
			return 1
		}
		finalCmd := formatTaskCmd(rawTaskCmd, cmdArgs[1:])
		return client.ExecuteAction(target.Host, target.Cwd, "run", map[string]interface{}{
			"cmd":     finalCmd,
			"venv":    target.Venv,
			"timeout": cfg.Timeout,
			"tail":    cfg.Tail,
		}, out, errOut)

	case "sync":
		sub := "status"
		dryRun := false
		force := false
		for _, a := range cmdArgs {
			switch a {
			case "status", "push", "pull":
				sub = a
			case "--dry-run":
				dryRun = true
			case "--force":
				force = true
			}
		}
		if target.ReadOnly && sub == "push" {
			fmt.Fprintf(errOut, "ERROR: Target '%s' is marked READ-ONLY. 'sync push' is forbidden.\n", target.Name)
			return 1
		}
		return client.RunSync(sub, ".", target.Host, target.Cwd, dryRun, force, out, errOut)

	case "cp":
		if len(cmdArgs) < 2 {
			fmt.Fprintln(errOut, "Usage: agentbox cp [target:]src [target:]dst")
			return 1
		}
		parseSpec := func(spec string) (string, string, string) {
			if idx := strings.Index(spec, ":"); idx > 1 {
				tName := spec[:idx]
				p := spec[idx+1:]
				t := config.ResolveTarget(tName, cfg)
				return t.Host, t.Cwd, p
			}
			return "", "", spec
		}
		srcH, srcC, srcP := parseSpec(cmdArgs[len(cmdArgs)-len(cmdArgs)])
		dstH, dstC, dstP := parseSpec(cmdArgs[1])
		return client.CopyBetweenTargets(srcH, srcC, srcP, dstH, dstC, dstP, out, errOut)

	case "view":
		argsMap := map[string]interface{}{"start": 1, "end": 100}
		for i := 0; i < len(cmdArgs); i++ {
			switch cmdArgs[i] {
			case "--start":
				if i+1 < len(cmdArgs) {
					v, _ := strconv.Atoi(cmdArgs[i+1])
					argsMap["start"] = v
					i++
				}
			case "--end":
				if i+1 < len(cmdArgs) {
					v, _ := strconv.Atoi(cmdArgs[i+1])
					argsMap["end"] = v
					i++
				}
			case "--tail":
				if i+1 < len(cmdArgs) {
					v, _ := strconv.Atoi(cmdArgs[i+1])
					argsMap["tail"] = v
					i++
				}
			default:
				argsMap["path"] = cmdArgs[i]
			}
		}
		return client.ExecuteAction(target.Host, target.Cwd, "view", argsMap, out, errOut)

	case "outline":
		return client.ExecuteAction(target.Host, target.Cwd, "outline", map[string]interface{}{
			"path": cmdArgs,
		}, out, errOut)

	case "get-fn":
		if len(cmdArgs) < 2 {
			fmt.Fprintln(errOut, "Usage: agentbox get-fn <file> <name>")
			return 1
		}
		return client.ExecuteAction(target.Host, target.Cwd, "get-fn", map[string]interface{}{
			"path": cmdArgs[len(cmdArgs)-len(cmdArgs)],
			"name": cmdArgs[len(cmdArgs)-len(cmdArgs)+1],
		}, out, errOut)

	case "find-fn":
		argsMap := map[string]interface{}{"path": "."}
		for i := 0; i < len(cmdArgs); i++ {
			if cmdArgs[i] == "--exact" {
				argsMap["exact"] = true
			} else if _, hasName := argsMap["name"]; !hasName {
				argsMap["name"] = cmdArgs[i]
			} else {
				argsMap["path"] = cmdArgs[i]
			}
		}
		return client.ExecuteAction(target.Host, target.Cwd, "find-fn", argsMap, out, errOut)

	case "refs":
		argsMap := map[string]interface{}{"path": "."}
		if len(cmdArgs) > 0 {
			argsMap["sym"] = cmdArgs[len(cmdArgs)-len(cmdArgs)]
		}
		if len(cmdArgs) > 1 {
			argsMap["path"] = cmdArgs
		}
		return client.ExecuteAction(target.Host, target.Cwd, "refs", argsMap, out, errOut)

	case "tree":
		argsMap := map[string]interface{}{"path": ".", "depth": 2}
		for i := 0; i < len(cmdArgs); i++ {
			if cmdArgs[i] == "--depth" && i+1 < len(cmdArgs) {
				v, _ := strconv.Atoi(cmdArgs[i+1])
				argsMap["depth"] = v
				i++
			} else {
				argsMap["path"] = cmdArgs[i]
			}
		}
		return client.ExecuteAction(target.Host, target.Cwd, "tree", argsMap, out, errOut)

	case "grep":
		argsMap := map[string]interface{}{"path": ".", "max_results": 20}
		posIdx := 0
		for i := 0; i < len(cmdArgs); i++ {
			switch cmdArgs[i] {
			case "-F", "--fixed":
				argsMap["fixed"] = true
			case "-l", "--files-only":
				argsMap["files_only"] = true
			case "-e", "--regexp":
				if i+1 < len(cmdArgs) {
					qs, _ := argsMap["queries"].([]string)
					argsMap["queries"] = append(qs, cmdArgs[i+1])
					i++
				}
			case "--stdin", "-":
				raw, err := io.ReadAll(os.Stdin)
				if err != nil {
					fmt.Fprintf(errOut, "ERROR: %v\n", err)
					return 1
				}
				q := strings.TrimRight(string(raw), "\r\n")
				if posIdx == 0 && argsMap["queries"] == nil {
					argsMap["query"] = q
					posIdx++
				} else {
					qs, _ := argsMap["queries"].([]string)
					argsMap["queries"] = append(qs, q)
				}
			case "--max", "-n":
				if i+1 < len(cmdArgs) {
					v, _ := strconv.Atoi(cmdArgs[i+1])
					argsMap["max_results"] = v
					i++
				}
			default:
				if posIdx == 0 && argsMap["queries"] == nil {
					argsMap["query"] = cmdArgs[i]
				} else {
					argsMap["path"] = cmdArgs[i]
				}
				posIdx++
			}
		}
		return client.ExecuteAction(target.Host, target.Cwd, "grep", argsMap, out, errOut)

	case "write":
		argsMap := map[string]interface{}{}
		for i := 0; i < len(cmdArgs); i++ {
			switch cmdArgs[i] {
			case "--append":
				argsMap["append"] = true
			case "--no-check-syntax":
				argsMap["check_syntax"] = false
			case "--stdin", "-":
				raw, err := io.ReadAll(os.Stdin)
				if err != nil {
					fmt.Fprintf(errOut, "ERROR: %v\n", err)
					return 1
				}
				argsMap["content_b64"] = base64.StdEncoding.EncodeToString(raw)
			case "--file":
				if i+1 < len(cmdArgs) {
					b64, err := readFileToB64(cmdArgs[i+1])
					if err != nil {
						fmt.Fprintf(errOut, "ERROR: %v\n", err)
						return 1
					}
					argsMap["content_b64"] = b64
					i++
				}
			default:
				argsMap["path"] = cmdArgs[i]
			}
		}
		return client.ExecuteAction(target.Host, target.Cwd, "write", argsMap, out, errOut)

	case "patch":
		argsMap := map[string]interface{}{}
		for i := 0; i < len(cmdArgs); i++ {
			switch cmdArgs[i] {
			case "--all":
				argsMap["replace_all"] = true
			case "--no-check-syntax":
				argsMap["check_syntax"] = false
			case "--old-file":
				if i+1 < len(cmdArgs) {
					b64, err := readFileToB64(cmdArgs[i+1])
					if err != nil {
						fmt.Fprintf(errOut, "ERROR: %v\n", err)
						return 1
					}
					argsMap["old_b64"] = b64
					i++
				}
			case "--new-file":
				if i+1 < len(cmdArgs) {
					b64, err := readFileToB64(cmdArgs[i+1])
					if err != nil {
						fmt.Fprintf(errOut, "ERROR: %v\n", err)
						return 1
					}
					argsMap["new_b64"] = b64
					i++
				}
			default:
				argsMap["path"] = cmdArgs[i]
			}
		}
		return client.ExecuteAction(target.Host, target.Cwd, "patch", argsMap, out, errOut)

	case "patch-lines":
		argsMap := map[string]interface{}{}
		for i := 0; i < len(cmdArgs); i++ {
			switch cmdArgs[i] {
			case "--start":
				if i+1 < len(cmdArgs) {
					v, _ := strconv.Atoi(cmdArgs[i+1])
					argsMap["start"] = v
					i++
				}
			case "--end":
				if i+1 < len(cmdArgs) {
					v, _ := strconv.Atoi(cmdArgs[i+1])
					argsMap["end"] = v
					i++
				}
			case "--stdin", "-":
				raw, err := io.ReadAll(os.Stdin)
				if err != nil {
					fmt.Fprintf(errOut, "ERROR: %v\n", err)
					return 1
				}
				argsMap["content_b64"] = base64.StdEncoding.EncodeToString(raw)
			case "--file":
				if i+1 < len(cmdArgs) {
					b64, err := readFileToB64(cmdArgs[i+1])
					if err != nil {
						fmt.Fprintf(errOut, "ERROR: %v\n", err)
						return 1
					}
					argsMap["content_b64"] = b64
					i++
				}
			default:
				argsMap["path"] = cmdArgs[i]
			}
		}
		return client.ExecuteAction(target.Host, target.Cwd, "patch-lines", argsMap, out, errOut)

	case "rollback":
		if len(cmdArgs) == 0 {
			fmt.Fprintln(errOut, "Usage: agentbox rollback <file>")
			return 1
		}
		return client.ExecuteAction(target.Host, target.Cwd, "rollback", map[string]interface{}{
			"path": cmdArgs[0],
		}, out, errOut)

	case "rm":
		var rmPaths []string
		recursive := false
		for _, a := range cmdArgs {
			if a == "-r" || a == "-rf" || a == "-fr" || a == "--recursive" {
				recursive = true
			} else {
				rmPaths = append(rmPaths, a)
			}
		}
		if len(rmPaths) == 0 {
			fmt.Fprintln(errOut, "Usage: agentbox rm <path>... [-r]")
			return 1
		}
		return client.ExecuteAction(target.Host, target.Cwd, "rm", map[string]interface{}{
			"paths":     rmPaths,
			"recursive": recursive,
		}, out, errOut)

	case "mv":
		if len(cmdArgs) < 2 {
			fmt.Fprintln(errOut, "Usage: agentbox mv <src> <dst>")
			return 1
		}
		return client.ExecuteAction(target.Host, target.Cwd, "mv", map[string]interface{}{
			"src": cmdArgs[0],
			"dst": cmdArgs[1],
		}, out, errOut)

	case "run", "test":
		argsMap := map[string]interface{}{"venv": target.Venv, "timeout": cfg.Timeout, "tail": cfg.Tail}
		for i := 0; i < len(cmdArgs); i++ {
			switch cmdArgs[i] {
			case "--tail":
				if i+1 < len(cmdArgs) {
					v, _ := strconv.Atoi(cmdArgs[i+1])
					argsMap["tail"] = v
					i++
				}
			case "--head":
				if i+1 < len(cmdArgs) {
					v, _ := strconv.Atoi(cmdArgs[i+1])
					argsMap["head"] = v
					i++
				}
			case "--silent":
				argsMap["silent"] = true
			case "--stdin", "-":
				raw, err := io.ReadAll(os.Stdin)
				if err != nil {
					fmt.Fprintf(errOut, "ERROR: %v\n", err)
					return 1
				}
				argsMap["cmd"] = string(raw)
			case "--file":
				if i+1 < len(cmdArgs) {
					raw, _ := os.ReadFile(cmdArgs[i+1])
					argsMap["cmd"] = string(raw)
					i++
				}
			default:
				argsMap["cmd"] = cmdArgs[i]
			}
		}
		return client.ExecuteAction(target.Host, target.Cwd, cmdName, argsMap, out, errOut)

	case "py":
		argsMap := map[string]interface{}{"venv": target.Venv, "timeout": cfg.Timeout}
		stdinRead := false
		for i := 0; i < len(cmdArgs); i++ {
			switch cmdArgs[i] {
			case "--stdin", "-":
				if stdinRead {
					continue
				}
				stdinRead = true
				raw, err := io.ReadAll(os.Stdin)
				if err != nil {
					fmt.Fprintf(errOut, "ERROR: %v\n", err)
					return 1
				}
				argsMap["code_b64"] = base64.StdEncoding.EncodeToString(raw)
			case "--file":
				if i+1 < len(cmdArgs) {
					b64, err := readFileToB64(cmdArgs[i+1])
					if err != nil {
						fmt.Fprintf(errOut, "ERROR: %v\n", err)
						return 1
					}
					argsMap["code_b64"] = b64
					i++
				}
			default:
				if _, hasCode := argsMap["code"]; !hasCode && argsMap["code_b64"] == nil {
					argsMap["code"] = cmdArgs[i]
				}
			}
		}
		return client.ExecuteAction(target.Host, target.Cwd, "py", argsMap, out, errOut)

	case "pip":
		return client.ExecuteAction(target.Host, target.Cwd, "pip", map[string]interface{}{
			"args": strings.Join(cmdArgs, " "),
			"venv": target.Venv,
		}, out, errOut)

	case "spawn":
		cmdStr := ""
		if len(cmdArgs) > 0 {
			cmdStr = cmdArgs[len(cmdArgs)-len(cmdArgs)]
		}
		return client.ExecuteAction(target.Host, target.Cwd, "spawn", map[string]interface{}{
			"cmd":  cmdStr,
			"venv": target.Venv,
		}, out, errOut)

	case "status":
		tID := ""
		if len(cmdArgs) > 0 {
			tID = cmdArgs[len(cmdArgs)-len(cmdArgs)]
		}
		return client.ExecuteAction(target.Host, target.Cwd, "status", map[string]interface{}{
			"task_id": tID,
		}, out, errOut)

	case "logs":
		if len(cmdArgs) == 0 {
			fmt.Fprintln(errOut, "Usage: agentbox logs <task_id>")
			return 1
		}
		return client.ExecuteAction(target.Host, target.Cwd, "logs", map[string]interface{}{
			"task_id": cmdArgs[len(cmdArgs)-len(cmdArgs)],
		}, out, errOut)

	case "kill":
		if len(cmdArgs) == 0 {
			fmt.Fprintln(errOut, "Usage: agentbox kill <task_id>")
			return 1
		}
		return client.ExecuteAction(target.Host, target.Cwd, "kill", map[string]interface{}{
			"task_id": cmdArgs[len(cmdArgs)-len(cmdArgs)],
		}, out, errOut)

	case "git-log":
		argsMap := map[string]interface{}{"limit": 10}
		for i := 0; i < len(cmdArgs); i++ {
			a := cmdArgs[i]
			if (a == "-n" || a == "--limit") && i+1 < len(cmdArgs) {
				if v, err := strconv.Atoi(cmdArgs[i+1]); err == nil && v > 0 {
					argsMap["limit"] = v
				}
				i++
			} else if strings.HasPrefix(a, "-n") && len(a) > 2 {
				if v, err := strconv.Atoi(a[2:]); err == nil && v > 0 {
					argsMap["limit"] = v
				}
			} else if !strings.HasPrefix(a, "-") {
				argsMap["path"] = a
			}
		}
		return client.ExecuteAction(target.Host, target.Cwd, "git-log", argsMap, out, errOut)

	case "git-status", "diff", "git-view", "git-fn-history":
		argsMap := map[string]interface{}{}
		if len(cmdArgs) > 0 {
			argsMap["path"] = cmdArgs[0]
		}
		if cmdName == "git-fn-history" && len(cmdArgs) > 1 {
			argsMap["name"] = cmdArgs[1]
		}
		if cmdName == "git-view" && len(cmdArgs) > 1 {
			argsMap["rev"] = cmdArgs[1]
		}
		return client.ExecuteAction(target.Host, target.Cwd, cmdName, argsMap, out, errOut)

	case "batch":
		argsMap := map[string]interface{}{}
		for i := 0; i < len(cmdArgs); i++ {
			if cmdArgs[i] == "--file" && i+1 < len(cmdArgs) {
				raw, err := os.ReadFile(cmdArgs[i+1])
				if err != nil {
					fmt.Fprintf(errOut, "ERROR: %v\n", err)
					return 1
				}
				var steps []interface{}
				_ = json.Unmarshal(raw, &steps)
				argsMap["steps"] = steps
				i++
			}
		}
		return client.ExecuteAction(target.Host, target.Cwd, "batch", argsMap, out, errOut)

	default:
		fmt.Fprintf(errOut, "ERROR: Unknown command '%s'. Valid commands: view, outline, get-fn, find-fn, refs, tree, grep, patch-lines, patch, write, cp, mv, rm, rollback, sync, task, test, run, py, pip, spawn, status, logs, kill, git-status, diff, git-log, git-view, git-fn-history, batch, target, rules, audit.\n", cmdName)
		return 1
	}
	}()
	config.RecordAudit(cmdName, target.Name, "", code, time.Since(startTs).Milliseconds())
	return code
}

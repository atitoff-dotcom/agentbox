package worker

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"agentbox/internal/protocol"
)

func argStr(args map[string]interface{}, key, def string) string {
	if v, ok := args[key]; ok && v != nil {
		if s, ok := v.(string); ok {
			return s
		}
		return fmt.Sprintf("%v", v)
	}
	return def
}

func argInt(args map[string]interface{}, key string, def int) int {
	if v, ok := args[key]; ok && v != nil {
		switch n := v.(type) {
		case float64:
			return int(n)
		case int:
			return n
		}
	}
	return def
}

func argBool(args map[string]interface{}, key string, def bool) bool {
	if v, ok := args[key]; ok && v != nil {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return def
}

func decodeBase64Arg(val string) string {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(val))
	if err != nil {
		return val
	}
	return string(raw)
}

// DispatchAction routes an action dictionary to its handler and returns an exit code.
func DispatchAction(out, errOut io.Writer, action string, args map[string]interface{}) int {
	switch action {
	case "view":
		path := argStr(args, "path", "")
		start := argInt(args, "start", 1)
		end := argInt(args, "end", 100)
		tail := argInt(args, "tail", 0)
		return CmdView(out, errOut, path, start, end, tail)

	case "tree":
		path := argStr(args, "path", ".")
		depth := argInt(args, "depth", 2)
		return CmdTree(out, errOut, path, depth)

	case "write":
		path := argStr(args, "path", "")
		content := argStr(args, "content", "")
		if b64 := argStr(args, "content_b64", ""); b64 != "" {
			content = decodeBase64Arg(b64)
		}
		appendMode := argBool(args, "append", false)
		checkSyn := argBool(args, "check_syntax", true)
		return CmdWrite(out, errOut, path, content, appendMode, checkSyn)

	case "patch":
		path := argStr(args, "path", "")
		oldText := argStr(args, "old_text", "")
		if b64 := argStr(args, "old_b64", ""); b64 != "" {
			oldText = decodeBase64Arg(b64)
		}
		newText := argStr(args, "new_text", "")
		if b64 := argStr(args, "new_b64", ""); b64 != "" {
			newText = decodeBase64Arg(b64)
		}
		replaceAll := argBool(args, "replace_all", false)
		checkSyn := argBool(args, "check_syntax", true)
		return CmdPatch(out, errOut, path, oldText, newText, replaceAll, checkSyn)

	case "patch-lines":
		path := argStr(args, "path", "")
		start := argInt(args, "start", 0)
		end := argInt(args, "end", 0)
		content := argStr(args, "content", "")
		if b64 := argStr(args, "content_b64", ""); b64 != "" {
			content = decodeBase64Arg(b64)
		}
		checkSyn := argBool(args, "check_syntax", true)
		return CmdPatchLines(out, errOut, path, start, end, content, checkSyn)

	case "rollback":
		path := argStr(args, "path", "")
		return CmdRollback(out, errOut, path)

	case "rm":
		var paths []string
		if rawList, ok := args["paths"].([]interface{}); ok {
			for _, v := range rawList {
				if s, ok := v.(string); ok && s != "" {
					paths = append(paths, s)
				}
			}
		} else if sList, ok := args["paths"].([]string); ok {
			paths = append(paths, sList...)
		} else if single := argStr(args, "path", ""); single != "" {
			paths = append(paths, single)
		}
		recursive := argBool(args, "recursive", false)
		return CmdRm(out, errOut, paths, recursive)

	case "mv":
		src := argStr(args, "src", "")
		dst := argStr(args, "dst", "")
		return CmdMv(out, errOut, src, dst)

	case "grep":
		query := argStr(args, "query", "")
		var extra []string
		if strList, ok := args["queries"].([]string); ok {
			for _, s := range strList {
				if s != "" {
					extra = append(extra, s)
				}
			}
		} else if rawList, ok := args["queries"].([]interface{}); ok {
			for _, item := range rawList {
				if s, ok := item.(string); ok && s != "" {
					extra = append(extra, s)
				}
			}
		}
		path := argStr(args, "path", ".")
		maxRes := argInt(args, "max_results", 20)
		fixed := argBool(args, "fixed", false)
		filesOnly := argBool(args, "files_only", false)
		return CmdGrep(out, errOut, query, path, maxRes, fixed, filesOnly, extra...)

	case "find-fn":
		name := argStr(args, "name", "")
		path := argStr(args, "path", ".")
		exact := argBool(args, "exact", false)
		maxRes := argInt(args, "max_results", 30)
		return CmdFindFn(out, errOut, name, path, exact, maxRes)

	case "refs":
		sym := argStr(args, "sym", argStr(args, "name", ""))
		path := argStr(args, "path", ".")
		maxRes := argInt(args, "max_results", 40)
		return CmdRefs(out, errOut, sym, path, maxRes)

	case "outline":
		var paths []string
		if strList, ok := args["path"].([]string); ok {
			paths = append(paths, strList...)
		} else if rawList, ok := args["path"].([]interface{}); ok {
			for _, item := range rawList {
				if s, ok := item.(string); ok && s != "" {
					paths = append(paths, s)
				}
			}
		} else if s := argStr(args, "path", ""); s != "" {
			paths = append(paths, s)
		}
		return CmdOutline(out, errOut, paths)

	case "get-fn":
		path := argStr(args, "path", "")
		name := argStr(args, "name", "")
		return CmdGetFn(out, errOut, path, name)

	case "run":
		cmd := argStr(args, "cmd", "")
		if b64 := argStr(args, "cmd_b64", ""); b64 != "" {
			cmd = decodeBase64Arg(b64)
		}
		cwd := argStr(args, "cwd", "")
		tail := argInt(args, "tail", 15)
		head := argInt(args, "head", 0)
		timeout := argInt(args, "timeout", 300)
		venv := argStr(args, "venv", "")
		silent := argBool(args, "silent", false)
		return CmdRun(out, errOut, cmd, cwd, tail, head, timeout, venv, silent)

	case "py":
		code := argStr(args, "code", "")
		if b64 := argStr(args, "code_b64", ""); b64 != "" {
			code = decodeBase64Arg(b64)
		}
		cwd := argStr(args, "cwd", "")
		var sArgs []string
		if rawArgs, ok := args["script_args"].([]interface{}); ok {
			for _, a := range rawArgs {
				if s, ok := a.(string); ok {
					sArgs = append(sArgs, s)
				}
			}
		}
		tail := argInt(args, "tail", 30)
		maxLines := argInt(args, "max_lines", 30)
		timeout := argInt(args, "timeout", 300)
		venv := argStr(args, "venv", "")
		return CmdPy(out, errOut, code, cwd, sArgs, tail, maxLines, timeout, venv)

	case "pip":
		pipArgs := argStr(args, "args", "")
		cwd := argStr(args, "cwd", "")
		venv := argStr(args, "venv", "")
		return CmdPip(out, errOut, pipArgs, cwd, venv)

	case "test":
		cmd := argStr(args, "cmd", "")
		if b64 := argStr(args, "cmd_b64", ""); b64 != "" {
			cmd = decodeBase64Arg(b64)
		}
		cwd := argStr(args, "cwd", "")
		timeout := argInt(args, "timeout", 300)
		maxLines := argInt(args, "max_lines", 40)
		venv := argStr(args, "venv", "")
		return CmdTest(out, errOut, cmd, cwd, timeout, maxLines, venv)

	case "git-status":
		return CmdGitStatus(out, errOut, argStr(args, "path", argStr(args, "cwd", ".")))

	case "diff":
		return CmdDiff(out, errOut, argStr(args, "path", ""), argStr(args, "rev", ""), argBool(args, "cached", false), argInt(args, "max_lines", 150))

	case "git-log":
		return CmdGitLog(out, errOut, argStr(args, "path", argStr(args, "cwd", ".")), argInt(args, "limit", 10))

	case "git-view":
		return CmdGitView(out, errOut, argStr(args, "path", ""), argStr(args, "rev", "HEAD"), argInt(args, "start", 1), argInt(args, "end", 100))

	case "git-fn-history":
		return CmdGitFnHistory(out, errOut, argStr(args, "path", ""), argStr(args, "name", ""), argInt(args, "limit", 5))

	case "spawn":
		cmd := argStr(args, "cmd", "")
		if b64 := argStr(args, "cmd_b64", ""); b64 != "" {
			cmd = decodeBase64Arg(b64)
		}
		return CmdSpawn(out, errOut, cmd, argStr(args, "cwd", ""), argStr(args, "venv", ""))

	case "status":
		return CmdStatus(out, errOut, argStr(args, "task_id", ""))

	case "logs":
		return CmdLogs(out, errOut, argStr(args, "task_id", ""), argInt(args, "lines", 50))

	case "kill":
		return CmdKill(out, errOut, argStr(args, "task_id", ""))

	case "sync-manifest":
		return CmdSyncManifest(out, errOut, argStr(args, "path", argStr(args, "cwd", ".")))

	case "sync-pack":
		var paths []string
		if rawList, ok := args["paths"].([]interface{}); ok {
			for _, v := range rawList {
				if s, ok := v.(string); ok {
					paths = append(paths, s)
				}
			}
		}
		return CmdSyncPack(out, errOut, argStr(args, "path", argStr(args, "cwd", ".")), paths, argBool(args, "to_lf", false))

	case "sync-unpack":
		var delPaths []string
		if rawList, ok := args["delete"].([]interface{}); ok {
			for _, v := range rawList {
				if s, ok := v.(string); ok {
					delPaths = append(delPaths, s)
				}
			}
		}
		return CmdSyncUnpack(out, errOut, argStr(args, "path", argStr(args, "cwd", ".")), argStr(args, "tar_b64", ""), delPaths)

	case "file-read-b64":
		return CmdFileReadB64(out, errOut, argStr(args, "path", ""))

	case "file-write-b64":
		return CmdFileWriteB64(out, errOut, argStr(args, "path", ""), argStr(args, "data_b64", ""))

	case "write-files":
		appendMode := argBool(args, "append", false)
		checkSyn := argBool(args, "check_syntax", true)
		if rawFiles, ok := args["files"].([]interface{}); ok {
			for _, item := range rawFiles {
				if fm, ok := item.(map[string]interface{}); ok {
					p := argStr(fm, "path", "")
					c := argStr(fm, "content", "")
					if b64 := argStr(fm, "content_b64", ""); b64 != "" {
						c = decodeBase64Arg(b64)
					}
					if code := CmdWrite(out, errOut, p, c, appendMode, checkSyn); code != 0 {
						return code
					}
				}
			}
		}
		return 0

	case "batch":
		stopOnErr := argBool(args, "stop_on_error", true)
		var steps []interface{}
		if rawSteps, ok := args["steps"].([]interface{}); ok {
			steps = rawSteps
		} else if strSteps := argStr(args, "steps", ""); strSteps != "" {
			_ = json.Unmarshal([]byte(strSteps), &steps)
		}
		for _, rawStep := range steps {
			sm, ok := rawStep.(map[string]interface{})
			if !ok {
				continue
			}
			act := argStr(sm, "action", argStr(sm, "cmd", ""))
			sArgs := make(map[string]interface{})
			for k, v := range sm {
				if k != "action" && k != "cmd" && k != "args" {
					sArgs[k] = v
				}
			}
			if nested, ok := sm["args"].(map[string]interface{}); ok {
				for k, v := range nested {
					sArgs[k] = v
				}
			}
			if code := DispatchAction(out, errOut, act, sArgs); code != 0 && stopOnErr {
				return code
			}
		}
		return 0

	default:
		fmt.Fprintf(errOut, "ERROR: Unknown or unimplemented action '%s'\n", action)
		return 1
	}
}

// RunIPC executes a single JSON request read from stdin.
func RunIPC() int {
	raw, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: Failed to read stdin: %v\n", err)
		return 1
	}
	var req protocol.Request
	if err := json.Unmarshal(raw, &req); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: Invalid JSON input: %v\n", err)
		return 1
	}
	return DispatchAction(os.Stdout, os.Stderr, req.Action, req.Args)
}

// RunDaemon runs the persistent line-delimited JSON stdio daemon with chunked output buffering.
func RunDaemon() int {
	_ = protocol.WriteRawEvent(os.Stdout, protocol.Event{
		Event: "ready",
		PID:   os.Getpid(),
	})

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 64*1024*1024) // up to 64MB request lines

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req protocol.Request
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = protocol.WriteRawEvent(os.Stdout, protocol.Event{
				Event:   "error",
				Message: fmt.Sprintf("Invalid JSON: %v", err),
			})
			continue
		}

		reqID := req.ID
		if reqID == "" {
			reqID = "req"
		}

		if req.Action == "ping" {
			_ = protocol.WriteRawEvent(os.Stdout, protocol.Event{ID: reqID, Event: "pong"})
			continue
		}
		if req.Action == "shutdown" {
			_ = protocol.WriteRawEvent(os.Stdout, protocol.Event{ID: reqID, Event: "exit", Code: 0})
			break
		}

		outW := protocol.NewChunkedEventWriter(reqID, "stdout", os.Stdout)
		errW := protocol.NewChunkedEventWriter(reqID, "stderr", os.Stdout)

		code := DispatchAction(outW, errW, req.Action, req.Args)

		_ = outW.Close()
		_ = errW.Close()
		_ = protocol.WriteRawEvent(os.Stdout, protocol.Event{
			ID:    reqID,
			Event: "exit",
			Code:  code,
		})
	}
	return 0
}

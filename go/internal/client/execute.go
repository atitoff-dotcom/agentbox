package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"agentbox/internal/protocol"
	"agentbox/internal/worker"
)

func normalizeRemotePath(val, cwd string) string {
	s := strings.TrimSpace(val)
	if s == "" || strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~") || cwd == "" {
		return s
	}
	return strings.TrimRight(cwd, "/") + "/" + s
}

func normalizeArgsForRemote(action string, args map[string]interface{}, cwd string) {
	if p, ok := args["path"].(string); ok && p != "" {
		args["path"] = normalizeRemotePath(p, cwd)
	} else if pList, ok := args["path"].([]string); ok {
		norm := make([]string, len(pList))
		for i, item := range pList {
			norm[i] = normalizeRemotePath(item, cwd)
		}
		args["path"] = norm
	} else if pAny, ok := args["path"].([]interface{}); ok {
		norm := make([]string, len(pAny))
		for i, item := range pAny {
			norm[i] = normalizeRemotePath(fmt.Sprintf("%v", item), cwd)
		}
		args["path"] = norm
	}
	if pList, ok := args["paths"].([]string); ok {
		norm := make([]string, len(pList))
		for i, item := range pList {
			norm[i] = normalizeRemotePath(item, cwd)
		}
		args["paths"] = norm
	} else if pAny, ok := args["paths"].([]interface{}); ok {
		norm := make([]string, len(pAny))
		for i, item := range pAny {
			norm[i] = normalizeRemotePath(fmt.Sprintf("%v", item), cwd)
		}
		args["paths"] = norm
	}
	if src, ok := args["src"].(string); ok && src != "" {
		args["src"] = normalizeRemotePath(src, cwd)
	}
	if dst, ok := args["dst"].(string); ok && dst != "" {
		args["dst"] = normalizeRemotePath(dst, cwd)
	}
	if _, hasCwd := args["cwd"]; !hasCwd && cwd != "" {
		args["cwd"] = cwd
	}
}

// ExecuteAction runs an action via the caller's persistent session daemon (if active),
// or falls back to local in-process execution / persistent SSH bridge.
func ExecuteAction(host, cwd, action string, args map[string]interface{}, out, errOut io.Writer) int {
	if args == nil {
		args = make(map[string]interface{})
	}
	cleanHost := strings.TrimSpace(host)
	isRemote := cleanHost != "" && cleanHost != "local" && cleanHost != "localhost" && cleanHost != "127.0.0.1" && cleanHost != "."

	if isRemote {
		normalizeArgsForRemote(action, args, cwd)
	}

	// 0. If a path-bound no-bridge session daemon is active for this caller CWD, route ALL calls to it
	callerCwd, _ := os.Getwd()
	if code, ok := ExecuteViaSession(callerCwd, cleanHost, cwd, action, args, out, errOut); ok {
		return code
	}

	if !isRemote {
		prevDir, _ := os.Getwd()
		if cwd != "" {
			if absCwd, err := filepath.Abs(cwd); err == nil {
				_ = os.Chdir(absCwd)
				defer os.Chdir(prevDir)
			}
		}
		return worker.DispatchAction(out, errOut, action, args)
	}

	// 1. Fast path: persistent SSH daemon bridge with chunked streaming + compression
	if code, ok := ExecuteViaBridge(cleanHost, action, args, out, errOut); ok {
		return code
	}

	// 2. Fallback: one-shot SSH IPC
	remoteBin := protocol.RemoteWorkerBinPath()
	payload, _ := json.Marshal(protocol.Request{Action: action, Args: args})
	launchCmd := fmt.Sprintf("%s worker --ipc 2>/dev/null || exit 127", remoteBin)

	runOnce := func() int {
		ctOpt := fmt.Sprintf("ConnectTimeout=%d", getSSHConnectTimeoutSec())
		cmd := exec.Command("ssh", "-C", "-T", "-o", "BatchMode=yes", "-o", ctOpt, cleanHost, launchCmd)
		cmd.Stdin = bytes.NewReader(payload)
		cmd.Stdout = out
		cmd.Stderr = errOut
		err := cmd.Run()
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				return ee.ExitCode()
			}
			return 1
		}
		return 0
	}

	code := runOnce()
	if code == 127 {
		if err := DeployRemoteWorker(cleanHost); err != nil {
			fmt.Fprintf(errOut, "ERROR: %v\n", err)
			return 1
		}
		code = runOnce()
	}
	return code
}

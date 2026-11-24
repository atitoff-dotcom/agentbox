package client

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"agentbox/internal/worker"
)

func RunSync(mode, localDir, host, remoteCwd string, dryRun, force bool, out, errOut io.Writer) int {
	if host == "" || host == "local" {
		fmt.Fprintln(errOut, "ERROR: sync requires a remote target host")
		return 1
	}
	if remoteCwd == "" {
		fmt.Fprintln(errOut, "ERROR: remote target has no 'cwd' configured")
		return 1
	}

	localManifest, err := worker.BuildSyncManifest(localDir)
	if err != nil {
		fmt.Fprintf(errOut, "ERROR: local manifest failed: %v\n", err)
		return 1
	}

	var remOut, remErr bytes.Buffer
	code := ExecuteAction(host, remoteCwd, "sync-manifest", map[string]interface{}{"path": remoteCwd}, &remOut, &remErr)
	if code != 0 {
		fmt.Fprintf(errOut, "ERROR: remote manifest failed: %s\n", strings.TrimSpace(remErr.String()))
		return code
	}

	var remoteManifest map[string]worker.ManifestEntry
	if err := json.Unmarshal([]byte(strings.TrimSpace(remOut.String())), &remoteManifest); err != nil {
		fmt.Fprintf(errOut, "ERROR: invalid remote manifest JSON: %v\n", err)
		return 1
	}

	var toPush, toPull, onlyLocal, onlyRemote []string
	for rel, lEnt := range localManifest {
		rEnt, exists := remoteManifest[rel]
		if !exists {
			onlyLocal = append(onlyLocal, rel)
			toPush = append(toPush, rel)
		} else if lEnt.SHA256 != rEnt.SHA256 {
			if lEnt.MTime >= rEnt.MTime {
				toPush = append(toPush, rel)
			} else {
				toPull = append(toPull, rel)
			}
		}
	}
	for rel := range remoteManifest {
		if _, exists := localManifest[rel]; !exists {
			onlyRemote = append(onlyRemote, rel)
			toPull = append(toPull, rel)
		}
	}
	sort.Strings(toPush)
	sort.Strings(toPull)

	if mode == "status" || dryRun {
		fmt.Fprintf(out, "=== SYNC STATUS (%s <-> %s:%s) ===\n", localDir, host, remoteCwd)
		fmt.Fprintf(out, "  To push (%d): %v\n", len(toPush), toPush)
		fmt.Fprintf(out, "  To pull (%d): %v\n", len(toPull), toPull)
		return 0
	}

	if mode == "push" {
		if len(toPush) == 0 && (!force || len(onlyRemote) == 0) {
			fmt.Fprintln(out, "OK: Remote is already up to date.")
			return 0
		}
		tarBytes, err := worker.PackSyncTarGz(localDir, toPush, true)
		if err != nil {
			fmt.Fprintf(errOut, "ERROR: pack failed: %v\n", err)
			return 1
		}
		var delList []string
		if force {
			delList = onlyRemote
		}
		return ExecuteAction(host, remoteCwd, "sync-unpack", map[string]interface{}{
			"path":    remoteCwd,
			"tar_b64": base64.StdEncoding.EncodeToString(tarBytes),
			"delete":  delList,
		}, out, errOut)
	}

	if mode == "pull" {
		if len(toPull) == 0 && (!force || len(onlyLocal) == 0) {
			fmt.Fprintln(out, "OK: Local is already up to date.")
			return 0
		}
		var packOut, packErr bytes.Buffer
		c := ExecuteAction(host, remoteCwd, "sync-pack", map[string]interface{}{
			"path":  remoteCwd,
			"paths": toPull,
		}, &packOut, &packErr)
		if c != 0 {
			fmt.Fprintf(errOut, "ERROR: remote pack failed: %s\n", strings.TrimSpace(packErr.String()))
			return c
		}
		rawTar, err := base64.StdEncoding.DecodeString(strings.TrimSpace(packOut.String()))
		if err != nil {
			fmt.Fprintf(errOut, "ERROR: base64 decode failed: %v\n", err)
			return 1
		}
		if _, err := worker.UnpackSyncTarGz(localDir, rawTar); err != nil {
			fmt.Fprintf(errOut, "ERROR: local unpack failed: %v\n", err)
			return 1
		}
		if force {
			for _, rel := range onlyLocal {
				_ = os.Remove(filepath.Join(localDir, filepath.FromSlash(rel)))
			}
		}
		fmt.Fprintf(out, "OK: Pulled %d files\n", len(toPull))
		return 0
	}

	fmt.Fprintf(errOut, "ERROR: Unknown sync subcommand '%s'\n", mode)
	return 1
}

func CopyBetweenTargets(srcHost, srcCwd, srcPath, dstHost, dstCwd, dstPath string, out, errOut io.Writer) int {
	var readOut, readErr bytes.Buffer
	if code := ExecuteAction(srcHost, srcCwd, "file-read-b64", map[string]interface{}{"path": srcPath}, &readOut, &readErr); code != 0 {
		fmt.Fprintf(errOut, "ERROR: failed to read source: %s\n", strings.TrimSpace(readErr.String()))
		return code
	}
	b64Data := strings.TrimSpace(readOut.String())
	return ExecuteAction(dstHost, dstCwd, "file-write-b64", map[string]interface{}{
		"path":     dstPath,
		"data_b64": b64Data,
	}, out, errOut)
}

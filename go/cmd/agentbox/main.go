package main

import (
	"fmt"
	"os"
	"time"

	"agentbox/internal/cli"
	"agentbox/internal/client"
	"agentbox/internal/worker"
)

func argAt(s []string, idx int) string {
	if idx < 0 || idx >= len(s) {
		return ""
	}
	return s[idx]
}

func main() {
	args := os.Args[1:]
	first := argAt(args, 0)
	if first == "worker" {
		mode := argAt(args, 1)
		if mode == "--daemon" {
			os.Exit(worker.RunDaemon())
		}
		if mode == "--ipc" {
			os.Exit(worker.RunIPC())
		}
		fmt.Fprintln(os.Stderr, "Usage: agentbox worker [--daemon|--ipc]")
		os.Exit(1)
	}
	if first == "--bridge-server" && len(args) > 1 {
		os.Exit(client.RunBridgeServer(argAt(args, 1), 30*time.Minute))
	}
	if first == "--session-server" && len(args) > 1 {
		os.Exit(client.RunSessionServer(argAt(args, 1), argAt(args, 2), argAt(args, 3), 30*time.Minute))
	}

	os.Exit(cli.RunCLI(args, os.Stdout, os.Stderr))
}

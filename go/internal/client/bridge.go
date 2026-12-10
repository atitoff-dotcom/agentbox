package client

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentbox/internal/config"
	"agentbox/internal/protocol"
)

type bridgeInfo struct {
	Port    int     `json:"port"`
	Token   string  `json:"token"`
	PID     int     `json:"pid"`
	SSHPID  int     `json:"ssh_pid"`
	Host    string  `json:"host"`
	Started float64 `json:"started"`
}

func bridgeRunDir() string {
	dir := filepath.Join(config.GlobalConfigDir(), "run")
	_ = os.MkdirAll(dir, 0755)
	return dir
}

func sanitizeHost(host string) string {
	var b strings.Builder
	for _, r := range host {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	return b.String()
}

func getBridgeInfoPath(host string) string {
	return filepath.Join(bridgeRunDir(), "bridge_"+sanitizeHost(host)+".json")
}

func isBridgeAlive(info *bridgeInfo) bool {
	if info == nil || info.Port <= 0 || info.Token == "" {
		return false
	}
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", info.Port), 500*time.Millisecond)
	if err != nil {
		return false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(1500 * time.Millisecond))

	req, _ := json.Marshal(protocol.Request{Token: info.Token, Action: "ping"})
	if _, err := conn.Write(append(req, '\n')); err != nil {
		return false
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	return err == nil && strings.Contains(line, "pong")
}

func detectRemoteArch(host string) (string, error) {
	ctOpt := fmt.Sprintf("ConnectTimeout=%d", getSSHConnectTimeoutSec())
	cmd := exec.Command("ssh", "-T", "-o", "BatchMode=yes", "-o", ctOpt, host, "uname -s -m")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("ssh arch probe failed: %v (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return protocol.ParseRemotePlatform(stdout.String())
}

func DeployRemoteWorker(host string) error {
	arch, err := detectRemoteArch(host)
	if err != nil {
		return err
	}
	workerGz, err := protocol.EmbeddedWorkerGz(arch)
	if err != nil {
		return err
	}
	remoteCmd := protocol.RemoteWorkerDeployCmd(arch)

	ctOpt := fmt.Sprintf("ConnectTimeout=%d", getSSHConnectTimeoutSec())
	cmd := exec.Command("ssh", "-C", "-T", "-o", "BatchMode=yes", "-o", ctOpt, host, remoteCmd)
	cmd.Stdin = bytes.NewReader(workerGz)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("ssh deploy failed (%s): %v (%s)", arch, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func startRemoteDaemonProcess(host string) (*exec.Cmd, io.WriteCloser, *bufio.Reader, error) {
	launchCmd := protocol.RemoteWorkerLaunchCmd("worker --daemon")

	tryStart := func() (*exec.Cmd, io.WriteCloser, *bufio.Reader, int, error) {
		ctOpt := fmt.Sprintf("ConnectTimeout=%d", getSSHConnectTimeoutSec())
		cmd := exec.Command(
			"ssh", "-C", "-T",
			"-o", "BatchMode=yes",
			"-o", ctOpt,
			"-o", "ServerAliveInterval=15",
			"-o", "ServerAliveCountMax=3",
			host,
			launchCmd,
		)
		stdin, err := cmd.StdinPipe()
		if err != nil {
			return nil, nil, nil, 1, err
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil, nil, nil, 1, err
		}
		if err := cmd.Start(); err != nil {
			return nil, nil, nil, 1, err
		}
		reader := bufio.NewReader(stdout)
		readyLine, err := reader.ReadString('\n')
		if err != nil || !strings.Contains(readyLine, "ready") {
			_ = cmd.Wait()
			code := 1
			if cmd.ProcessState != nil {
				code = cmd.ProcessState.ExitCode()
			}
			return nil, nil, nil, code, fmt.Errorf("daemon handshake failed (exit %d)", code)
		}
		return cmd, stdin, reader, 0, nil
	}

	cmd, stdin, reader, code, err := tryStart()
	if err == nil {
		return cmd, stdin, reader, nil
	}
	if code == 127 {
		if depErr := DeployRemoteWorker(host); depErr != nil {
			return nil, nil, nil, depErr
		}
		cmd, stdin, reader, _, err = tryStart()
		return cmd, stdin, reader, err
	}
	return nil, nil, nil, err
}

func spawnDetachedBridge(host string) {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	cmd := exec.Command(exe, "--bridge-server", host)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	setDetachedSysProcAttr(cmd)
	_ = cmd.Start()
}

// ExecuteViaBridge executes an action over the persistent SSH bridge, auto-spawning if needed.
func ExecuteViaBridge(host, action string, args map[string]interface{}, out, errOut io.Writer) (int, bool) {
	infoPath := getBridgeInfoPath(host)
	var info *bridgeInfo
	if raw, err := os.ReadFile(infoPath); err == nil {
		var parsed bridgeInfo
		if json.Unmarshal(raw, &parsed) == nil && isBridgeAlive(&parsed) {
			info = &parsed
		}
	}

	if info == nil {
		_ = os.Remove(infoPath)
		spawnDetachedBridge(host)
		deadline := time.Now().Add(time.Duration(getSSHConnectTimeoutSec()+2) * time.Second)
		for time.Now().Before(deadline) {
			time.Sleep(80 * time.Millisecond)
			if raw, err := os.ReadFile(infoPath); err == nil {
				var parsed bridgeInfo
				if json.Unmarshal(raw, &parsed) == nil && isBridgeAlive(&parsed) {
					info = &parsed
					break
				}
			}
		}
		if info == nil {
			return 1, false
		}
	}

	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", info.Port), 5*time.Second)
	if err != nil {
		return 1, false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(300 * time.Second))

	reqID := "req_" + strconv.FormatInt(time.Now().UnixNano()/1e6, 10)
	req := protocol.Request{
		Token:  info.Token,
		ID:     reqID,
		Action: action,
		Args:   args,
	}
	rawReq, _ := json.Marshal(req)
	if _, err := conn.Write(append(rawReq, '\n')); err != nil {
		return 1, false
	}

	reader := bufio.NewReader(conn)
	exitCode := 0
	gotExit := false
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			break
		}
		var ev protocol.Event
		if json.Unmarshal([]byte(strings.TrimSpace(line)), &ev) != nil {
			continue
		}
		switch ev.Event {
		case "stdout":
			_, _ = io.WriteString(out, ev.Data)
		case "stderr":
			_, _ = io.WriteString(errOut, ev.Data)
		case "exit":
			exitCode = ev.Code
			gotExit = true
		}
		if gotExit {
			break
		}
	}
	if !gotExit {
		return 1, false
	}
	return exitCode, true
}

// DaemonStatus prints status of active SSH bridges.
func DaemonStatus(out io.Writer, targetHost string) int {
	sessActive := 0
	if targetHost == "" {
		sessActive = SessionDaemonStatus(out)
	}
	entries, err := os.ReadDir(bridgeRunDir())
	if err != nil {
		fmt.Fprintln(out, "No active SSH daemons.")
		return 0
	}
	active := 0
	for _, ent := range entries {
		if !strings.HasPrefix(ent.Name(), "bridge_") || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		p := filepath.Join(bridgeRunDir(), ent.Name())
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var info bridgeInfo
		if json.Unmarshal(raw, &info) != nil {
			continue
		}
		if targetHost != "" && info.Host != targetHost {
			continue
		}
		if isBridgeAlive(&info) {
			active++
			uptime := int(time.Since(time.Unix(int64(info.Started), 0)).Seconds())
			fmt.Fprintf(out, "Host: %s | Status: ACTIVE (Sub-ms latency) | PID: %d | Port: %d | Uptime: %ds\n", info.Host, info.PID, info.Port, uptime)
		} else {
			_ = os.Remove(p)
		}
	}
	if active == 0 && sessActive == 0 {
		fmt.Fprintln(out, "No active SSH or session daemons.")
	}
	return 0
}

// DaemonStop shuts down active SSH bridges.
func DaemonStop(out io.Writer, targetHost string) int {
	sessStopped := 0
	if targetHost == "" {
		sessStopped = SessionDaemonStop(out, "")
	}
	entries, err := os.ReadDir(bridgeRunDir())
	if err != nil {
		fmt.Fprintln(out, "No active SSH daemons to stop.")
		return 0
	}
	stopped := 0
	for _, ent := range entries {
		if !strings.HasPrefix(ent.Name(), "bridge_") || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		p := filepath.Join(bridgeRunDir(), ent.Name())
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var info bridgeInfo
		if json.Unmarshal(raw, &info) != nil {
			continue
		}
		if targetHost != "" && info.Host != targetHost {
			continue
		}
		if conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", info.Port), 500*time.Millisecond); err == nil {
			req, _ := json.Marshal(protocol.Request{Token: info.Token, Action: "shutdown"})
			_, _ = conn.Write(append(req, '\n'))
			_ = conn.Close()
			stopped++
			fmt.Fprintf(out, "Stopped SSH daemon for %s\n", info.Host)
		}
		_ = os.Remove(p)
	}
	if stopped == 0 && sessStopped == 0 {
		fmt.Fprintln(out, "No active SSH or session daemons to stop.")
	}
	return 0
}

func RunBridgeServer(host string, idleTimeout time.Duration) int {
	if idleTimeout <= 0 {
		idleTimeout = 30 * time.Minute
	}
	safeHost := sanitizeHost(host)
	logPath := filepath.Join(bridgeRunDir(), "bridge_"+safeHost+".log")
	logFile, _ := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if logFile != nil {
		defer logFile.Close()
	}
	logMsg := func(format string, a ...interface{}) {
		if logFile != nil {
			fmt.Fprintf(logFile, "[%s] "+format+"\n", append([]interface{}{time.Now().Format("15:04:05")}, a...)...)
		}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		logMsg("listen error: %v", err)
		return 1
	}
	defer ln.Close()

	port := ln.Addr().(*net.TCPAddr).Port
	tokBytes := make([]byte, 16)
	_, _ = rand.Read(tokBytes)
	token := hex.EncodeToString(tokBytes)

	sshClient, sshSess, sshStdin, sshReader, err := startNativeSSHDaemon(host)
	if err != nil {
		logMsg("startNativeSSHDaemon failed: %v", err)
		return 1
	}
	stopKeepalive := make(chan struct{})
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				_, _, _ = sshClient.SendRequest("keepalive@openssh.com", true, nil)
			case <-stopKeepalive:
				return
			}
		}
	}()
	defer func() {
		close(stopKeepalive)
		_ = sshStdin.Close()
		_ = sshSess.Close()
		_ = sshClient.Close()
	}()

	infoPath := getBridgeInfoPath(host)
	info := bridgeInfo{
		Port:    port,
		Token:   token,
		PID:     os.Getpid(),
		SSHPID:  0,
		Host:    host,
		Started: float64(time.Now().Unix()),
	}
	if rawInfo, err := json.MarshalIndent(info, "", "  "); err == nil {
		_ = os.WriteFile(infoPath, rawInfo, 0644)
	}
	defer os.Remove(infoPath)

	var sshMu sync.Mutex
	lastActive := time.Now()
	tcpLn := ln.(*net.TCPListener)
	logMsg("Bridge listening on 127.0.0.1:%d for host %s", port, host)

	for {
		_ = tcpLn.SetDeadline(time.Now().Add(2 * time.Second))
		conn, err := tcpLn.Accept()
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				if time.Since(lastActive) > idleTimeout {
					logMsg("Idle timeout reached, shutting down bridge")
					break
				}
				continue
			}
			break
		}
		lastActive = time.Now()

		shouldStop := handleBridgeConn(conn, token, &sshMu, sshStdin, sshReader)
		_ = conn.Close()
		if shouldStop {
			logMsg("Shutdown requested via IPC")
			break
		}
	}
	return 0
}

func handleBridgeConn(conn net.Conn, token string, sshMu *sync.Mutex, sshStdin io.Writer, sshReader *bufio.Reader) bool {
	_ = conn.SetDeadline(time.Now().Add(120 * time.Second))
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return false
	}
	var req protocol.Request
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &req); err != nil {
		return false
	}
	if req.Token != token {
		return false
	}
	if req.Action == "ping" {
		_ = protocol.WriteRawEvent(conn, protocol.Event{ID: req.ID, Event: "pong"})
		return false
	}
	if req.Action == "shutdown" {
		_ = protocol.WriteRawEvent(conn, protocol.Event{ID: req.ID, Event: "exit", Code: 0})
		return true
	}

	sshMu.Lock()
	defer sshMu.Unlock()

	fwd := protocol.Request{ID: req.ID, Action: req.Action, Args: req.Args}
	rawFwd, _ := json.Marshal(fwd)
	if _, err := sshStdin.Write(append(rawFwd, '\n')); err != nil {
		return true
	}

	for {
		respLine, err := sshReader.ReadString('\n')
		if err != nil {
			return true
		}
		_, _ = conn.Write([]byte(respLine))
		var ev protocol.Event
		if json.Unmarshal([]byte(strings.TrimSpace(respLine)), &ev) == nil && ev.Event == "exit" {
			break
		}
	}
	return false
}

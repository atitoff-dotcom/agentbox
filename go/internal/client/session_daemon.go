package client

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentbox/internal/protocol"
	"agentbox/internal/worker"
	"golang.org/x/crypto/ssh"
)

type SessionInfo struct {
	CallerCwd   string   `json:"caller_cwd"`
	ProjectDir  string   `json:"project_dir"`
	Port        int      `json:"port"`
	Token       string   `json:"token"`
	PID         int      `json:"pid"`
	Started     float64  `json:"started"`
	ActiveHosts []string `json:"active_hosts,omitempty"`
}

func normalizeCwdKey(cwd string) string {
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	if abs, err := filepath.Abs(cwd); err == nil {
		cwd = abs
	}
	cwd = filepath.Clean(cwd)
	if runtime.GOOS == "windows" {
		cwd = strings.ToLower(cwd)
	}
	return cwd
}

func sessionHash(callerCwd string) string {
	sum := sha256.Sum256([]byte(normalizeCwdKey(callerCwd)))
	return hex.EncodeToString(sum[:])[:20]
}

func getSessionInfoPath(callerCwd string) string {
	return filepath.Join(bridgeRunDir(), "session_"+sessionHash(callerCwd)+".json")
}

func isSessionAlive(info *SessionInfo) bool {
	if info == nil || info.Port <= 0 || info.Token == "" {
		return false
	}
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", info.Port), 400*time.Millisecond)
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

// GetActiveSession returns active session daemon info for callerCwd if alive.
func GetActiveSession(callerCwd string) *SessionInfo {
	infoPath := getSessionInfoPath(callerCwd)
	raw, err := os.ReadFile(infoPath)
	if err != nil {
		return nil
	}
	var info SessionInfo
	if json.Unmarshal(raw, &info) != nil {
		return nil
	}
	if !isSessionAlive(&info) {
		_ = os.Remove(infoPath)
		return nil
	}
	return &info
}

// EnsureSessionDaemon starts a background session daemon bound to callerCwd if not already running.
func EnsureSessionDaemon(callerCwd, projectDir, initHost string) (*SessionInfo, bool, error) {
	if callerCwd == "" {
		callerCwd, _ = os.Getwd()
	}
	if abs, err := filepath.Abs(callerCwd); err == nil {
		callerCwd = abs
	}
	if projectDir != "" {
		if absP, err := filepath.Abs(projectDir); err == nil {
			projectDir = absP
		}
	}
	if existing := GetActiveSession(callerCwd); existing != nil {
		return existing, false, nil
	}

	exe, err := os.Executable()
	if err != nil {
		return nil, false, err
	}
	cwdB64 := base64.StdEncoding.EncodeToString([]byte(callerCwd))
	projB64 := base64.StdEncoding.EncodeToString([]byte(projectDir))
	cmd := exec.Command(exe, "--session-server", cwdB64, projB64, initHost)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	setDetachedSysProcAttr(cmd)
	if err := cmd.Start(); err != nil {
		return nil, false, err
	}

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(60 * time.Millisecond)
		if info := GetActiveSession(callerCwd); info != nil {
			return info, true, nil
		}
	}
	return nil, false, fmt.Errorf("timed out waiting for session daemon to start")
}

// ExecuteViaSession forwards an action to the active session daemon for callerCwd.
func ExecuteViaSession(callerCwd, host, cwd, action string, args map[string]interface{}, out, errOut io.Writer) (int, bool) {
	info := GetActiveSession(callerCwd)
	if info == nil {
		return 1, false
	}
	if args == nil {
		args = make(map[string]interface{})
	}
	if cwd != "" {
		args["cwd"] = cwd
	} else if info.ProjectDir != "" && (host == "" || host == "local") {
		args["cwd"] = info.ProjectDir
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
		Host:   host,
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


type persistentSSHSess struct {
	host       string
	client     *ssh.Client
	sess       *ssh.Session
	stdin      io.WriteCloser
	reader     *bufio.Reader
	stopKeep   chan struct{}
	mu         sync.Mutex
}

func openPersistentSSHSess(host string) (*persistentSSHSess, error) {
	c, s, stdin, reader, err := startNativeSSHDaemon(host)
	if err != nil {
		return nil, err
	}
	stopCh := make(chan struct{})
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				_, _, _ = c.SendRequest("keepalive@openssh.com", true, nil)
			case <-stopCh:
				return
			}
		}
	}()
	return &persistentSSHSess{
		host:     host,
		client:   c,
		sess:     s,
		stdin:    stdin,
		reader:   reader,
		stopKeep: stopCh,
	}, nil
}

func (p *persistentSSHSess) close() {
	if p == nil {
		return
	}
	select {
	case <-p.stopKeep:
	default:
		close(p.stopKeep)
	}
	if p.stdin != nil {
		_ = p.stdin.Close()
	}
	if p.sess != nil {
		_ = p.sess.Close()
	}
	if p.client != nil {
		_ = p.client.Close()
	}
}

type sessionHub struct {
	mu       sync.Mutex
	sessions map[string]*persistentSSHSess
	infoPath string
	info     SessionInfo
}

func (h *sessionHub) syncInfoFile() {
	h.mu.Lock()
	hosts := make([]string, 0, len(h.sessions))
	for k := range h.sessions {
		hosts = append(hosts, k)
	}
	h.info.ActiveHosts = hosts
	raw, err := json.MarshalIndent(h.info, "", "  ")
	h.mu.Unlock()
	if err == nil {
		_ = os.WriteFile(h.infoPath, raw, 0644)
	}
}

func (h *sessionHub) getOrConnectSSH(host string) (*persistentSSHSess, error) {
	h.mu.Lock()
	existing, ok := h.sessions[host]
	h.mu.Unlock()
	if ok && existing != nil {
		return existing, nil
	}
	created, err := openPersistentSSHSess(host)
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	if cur, exists := h.sessions[host]; exists && cur != nil {
		h.mu.Unlock()
		created.close()
		return cur, nil
	}
	h.sessions[host] = created
	h.mu.Unlock()
	h.syncInfoFile()
	return created, nil
}

func (h *sessionHub) dropSSH(host string, target *persistentSSHSess) {
	h.mu.Lock()
	if cur, ok := h.sessions[host]; ok && cur == target {
		delete(h.sessions, host)
	}
	h.mu.Unlock()
	target.close()
	h.syncInfoFile()
}

func (h *sessionHub) closeAll() {
	h.mu.Lock()
	all := make([]*persistentSSHSess, 0, len(h.sessions))
	for k, v := range h.sessions {
		all = append(all, v)
		delete(h.sessions, k)
	}
	h.mu.Unlock()
	for _, s := range all {
		s.close()
	}
}

func isRemoteHostName(host string) bool {
	c := strings.TrimSpace(host)
	return c != "" && c != "local" && c != "localhost" && c != "127.0.0.1" && c != "."
}

// RunSessionServer runs the background daemon tied to a caller working directory.
func RunSessionServer(cwdB64, projectDirB64, initHost string, idleTimeout time.Duration) int {
	if idleTimeout <= 0 {
		idleTimeout = 30 * time.Minute
	}
	cwdBytes, err := base64.StdEncoding.DecodeString(cwdB64)
	if err != nil || len(cwdBytes) == 0 {
		return 1
	}
	callerCwd := string(cwdBytes)
	projectDir := ""
	if projectDirB64 != "" {
		if pBytes, err := base64.StdEncoding.DecodeString(projectDirB64); err == nil {
			projectDir = string(pBytes)
		}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 1
	}
	defer ln.Close()

	port := ln.Addr().(*net.TCPAddr).Port
	tokBytes := make([]byte, 16)
	_, _ = rand.Read(tokBytes)
	token := hex.EncodeToString(tokBytes)

	infoPath := getSessionInfoPath(callerCwd)
	hub := &sessionHub{
		sessions: make(map[string]*persistentSSHSess),
		infoPath: infoPath,
		info: SessionInfo{
			CallerCwd:  callerCwd,
			ProjectDir: projectDir,
			Port:       port,
			Token:      token,
			PID:        os.Getpid(),
			Started:    float64(time.Now().Unix()),
		},
	}
	defer hub.closeAll()
	defer os.Remove(infoPath)

	if isRemoteHostName(initHost) {
		_, _ = hub.getOrConnectSSH(strings.TrimSpace(initHost))
	}
	hub.syncInfoFile()

	lastActive := time.Now()
	tcpLn := ln.(*net.TCPListener)

	for {
		_ = tcpLn.SetDeadline(time.Now().Add(2 * time.Second))
		conn, err := tcpLn.Accept()
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				if time.Since(lastActive) > idleTimeout {
					break
				}
				continue
			}
			break
		}
		lastActive = time.Now()
		shouldStop := handleSessionConn(conn, token, hub, callerCwd, projectDir)
		_ = conn.Close()
		if shouldStop {
			break
		}
	}
	return 0
}

func handleSessionConn(conn net.Conn, token string, hub *sessionHub, callerCwd, projectDir string) bool {
	_ = conn.SetDeadline(time.Now().Add(180 * time.Second))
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

	host := strings.TrimSpace(req.Host)
	if !isRemoteHostName(host) {
		var outBuf, errBuf bytes.Buffer
		prevDir, _ := os.Getwd()
		targetDir := projectDir
		if cArg, ok := req.Args["cwd"].(string); ok && cArg != "" {
			targetDir = cArg
		}
		if targetDir == "" {
			targetDir = callerCwd
		}
		if targetDir != "" {
			_ = os.Chdir(targetDir)
			defer os.Chdir(prevDir)
		}
		code := worker.DispatchAction(&outBuf, &errBuf, req.Action, req.Args)
		if outBuf.Len() > 0 {
			_ = protocol.WriteRawEvent(conn, protocol.Event{ID: req.ID, Event: "stdout", Data: outBuf.String()})
		}
		if errBuf.Len() > 0 {
			_ = protocol.WriteRawEvent(conn, protocol.Event{ID: req.ID, Event: "stderr", Data: errBuf.String()})
		}
		_ = protocol.WriteRawEvent(conn, protocol.Event{ID: req.ID, Event: "exit", Code: code})
		return false
	}

	sshSess, err := hub.getOrConnectSSH(host)
	if err != nil {
		_ = protocol.WriteRawEvent(conn, protocol.Event{ID: req.ID, Event: "stderr", Data: fmt.Sprintf("ERROR: SSH session failed for %s: %v\n", host, err)})
		_ = protocol.WriteRawEvent(conn, protocol.Event{ID: req.ID, Event: "exit", Code: 1})
		return false
	}

	sshSess.mu.Lock()
	defer sshSess.mu.Unlock()

	fwd := protocol.Request{ID: req.ID, Action: req.Action, Args: req.Args}
	rawFwd, _ := json.Marshal(fwd)
	if _, err := sshSess.stdin.Write(append(rawFwd, '\n')); err != nil {
		hub.dropSSH(host, sshSess)
		_ = protocol.WriteRawEvent(conn, protocol.Event{ID: req.ID, Event: "stderr", Data: fmt.Sprintf("ERROR: SSH write failed: %v\n", err)})
		_ = protocol.WriteRawEvent(conn, protocol.Event{ID: req.ID, Event: "exit", Code: 1})
		return false
	}

	for {
		respLine, err := sshSess.reader.ReadString('\n')
		if err != nil {
			hub.dropSSH(host, sshSess)
			_ = protocol.WriteRawEvent(conn, protocol.Event{ID: req.ID, Event: "stderr", Data: fmt.Sprintf("ERROR: SSH read failed: %v\n", err)})
			_ = protocol.WriteRawEvent(conn, protocol.Event{ID: req.ID, Event: "exit", Code: 1})
			return false
		}
		_, _ = conn.Write([]byte(respLine))
		var ev protocol.Event
		if json.Unmarshal([]byte(strings.TrimSpace(respLine)), &ev) == nil && ev.Event == "exit" {
			break
		}
	}
	return false
}

// SessionDaemonStatus prints active path-bound session daemons.
func SessionDaemonStatus(out io.Writer) int {
	entries, err := os.ReadDir(bridgeRunDir())
	if err != nil {
		return 0
	}
	active := 0
	for _, ent := range entries {
		if !strings.HasPrefix(ent.Name(), "session_") || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		p := filepath.Join(bridgeRunDir(), ent.Name())
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var info SessionInfo
		if json.Unmarshal(raw, &info) != nil {
			continue
		}
		if isSessionAlive(&info) {
			active++
			uptime := int(time.Since(time.Unix(int64(info.Started), 0)).Seconds())
			hostsStr := "none"
			if len(info.ActiveHosts) > 0 {
				hostsStr = strings.Join(info.ActiveHosts, ",")
			}
			fmt.Fprintf(out, "Session Path: %s | Project: %s | SSH: [%s] | PID: %d | Port: %d | Uptime: %ds\n",
				info.CallerCwd, info.ProjectDir, hostsStr, info.PID, info.Port, uptime)
		} else {
			_ = os.Remove(p)
		}
	}
	return active
}

// SessionDaemonStop stops active path-bound session daemons (all or matching callerCwd if specified).
func SessionDaemonStop(out io.Writer, filterCwd string) int {
	entries, err := os.ReadDir(bridgeRunDir())
	if err != nil {
		return 0
	}
	stopped := 0
	normFilter := ""
	if filterCwd != "" {
		normFilter = normalizeCwdKey(filterCwd)
	}
	for _, ent := range entries {
		if !strings.HasPrefix(ent.Name(), "session_") || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		p := filepath.Join(bridgeRunDir(), ent.Name())
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var info SessionInfo
		if json.Unmarshal(raw, &info) != nil {
			continue
		}
		if normFilter != "" && normalizeCwdKey(info.CallerCwd) != normFilter {
			continue
		}
		if conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", info.Port), 500*time.Millisecond); err == nil {
			req, _ := json.Marshal(protocol.Request{Token: info.Token, Action: "shutdown"})
			_, _ = conn.Write(append(req, '\n'))
			_ = conn.Close()
			stopped++
			fmt.Fprintf(out, "Stopped session daemon for %s (PID %d)\n", info.CallerCwd, info.PID)
		}
		_ = os.Remove(p)
	}
	return stopped
}

package client

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"agentbox/internal/protocol"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

type sshHostParams struct {
	HostName      string
	User          string
	Port          string
	IdentityFiles []string
}

func resolveSSHParams(target string) sshHostParams {
	params := sshHostParams{
		Port: "22",
	}
	userPart := ""
	hostPart := strings.TrimSpace(target)
	if atIdx := strings.Index(hostPart, "@"); atIdx != -1 {
		userPart = hostPart[:atIdx]
		hostPart = hostPart[atIdx+1:]
	}
	if colonIdx := strings.LastIndex(hostPart, ":"); colonIdx != -1 && !strings.Contains(hostPart, "]") {
		params.Port = hostPart[colonIdx+1:]
		hostPart = hostPart[:colonIdx]
	}
	params.HostName = hostPart
	params.User = userPart

	home, err := os.UserHomeDir()
	if err == nil {
		cfgPath := filepath.Join(home, ".ssh", "config")
		if raw, err := os.ReadFile(cfgPath); err == nil {
			applySSHConfig(string(raw), hostPart, &params)
		}
	}

	if params.User == "" {
		if u := os.Getenv("USER"); u != "" {
			params.User = u
		} else if u := os.Getenv("USERNAME"); u != "" {
			params.User = u
		} else {
			params.User = "root"
		}
	}
	if len(params.IdentityFiles) == 0 && home != "" {
		for _, kName := range []string{"id_ed25519", "id_ecdsa", "id_rsa"} {
			kp := filepath.Join(home, ".ssh", kName)
			if _, err := os.Stat(kp); err == nil {
				params.IdentityFiles = append(params.IdentityFiles, kp)
			}
		}
	}
	return params
}

func applySSHConfig(content, alias string, params *sshHostParams) {
	home, _ := os.UserHomeDir()
	inMatch := false
	for _, rawLine := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 1 {
			continue
		}
		key := strings.ToLower(fields[len(fields)-len(fields)])
		val := strings.Join(fields[1:], " ")
		if key == "host" {
			inMatch = false
			for _, pat := range fields[1:] {
				if pat == "*" || pat == alias {
					inMatch = true
					break
				}
				if matched, _ := filepath.Match(pat, alias); matched {
					inMatch = true
					break
				}
			}
			continue
		}
		if !inMatch {
			continue
		}
		switch key {
		case "hostname":
			params.HostName = val
		case "user":
			if params.User == "" {
				params.User = val
			}
		case "port":
			params.Port = val
		case "identityfile":
			if strings.HasPrefix(val, "~/") && home != "" {
				val = filepath.Join(home, filepath.FromSlash(val[2:]))
			}
			params.IdentityFiles = append(params.IdentityFiles, val)
		}
	}
}

func loadSSHAuthMethods(params sshHostParams) []ssh.AuthMethod {
	var methods []ssh.AuthMethod
	var signers []ssh.Signer

	if sock := os.Getenv("SSH_AUTH_SOCK"); sock != "" {
		if conn, err := net.Dial("unix", sock); err == nil {
			agClient := agent.NewClient(conn)
			methods = append(methods, ssh.PublicKeysCallback(agClient.Signers))
		}
	}

	for _, idPath := range params.IdentityFiles {
		pemBytes, err := os.ReadFile(idPath)
		if err != nil {
			continue
		}
		if signer, err := ssh.ParsePrivateKey(pemBytes); err == nil {
			signers = append(signers, signer)
		}
	}
	if len(signers) > 0 {
		methods = append(methods, ssh.PublicKeys(signers...))
	}
	return methods
}

var defaultSSHConnectTimeoutSec = 5

func SetSSHConnectTimeout(sec int) {
	if sec > 0 {
		defaultSSHConnectTimeoutSec = sec
	}
}

func getSSHConnectTimeoutSec() int {
	if defaultSSHConnectTimeoutSec > 0 {
		return defaultSSHConnectTimeoutSec
	}
	return 5
}

func dialNativeSSH(target string) (*ssh.Client, error) {
	params := resolveSSHParams(target)
	authMethods := loadSSHAuthMethods(params)
	if len(authMethods) == 0 {
		return nil, fmt.Errorf("no SSH keys or agent found for %s", target)
	}

	cfg := &ssh.ClientConfig{
		User:            params.User,
		Auth:            authMethods,
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         time.Duration(getSSHConnectTimeoutSec()) * time.Second,
	}
	addr := net.JoinHostPort(params.HostName, params.Port)
	return ssh.Dial("tcp", addr, cfg)
}

func detectRemoteArchOverSession(client *ssh.Client) (string, error) {
	sess, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer sess.Close()

	var stdout, stderr bytes.Buffer
	sess.Stdout = &stdout
	sess.Stderr = &stderr
	if err := sess.Run("uname -s -m"); err != nil {
		return "", fmt.Errorf("native ssh arch probe failed: %v (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return protocol.ParseRemotePlatform(stdout.String())
}

func deployWorkerOverSession(client *ssh.Client) error {
	arch, err := detectRemoteArchOverSession(client)
	if err != nil {
		return err
	}
	workerGz, err := protocol.EmbeddedWorkerGz(arch)
	if err != nil {
		return err
	}
	sess, err := client.NewSession()
	if err != nil {
		return err
	}
	defer sess.Close()

	remoteCmd := protocol.RemoteWorkerDeployCmd(arch)
	sess.Stdin = bytes.NewReader(workerGz)
	var stderr bytes.Buffer
	sess.Stderr = &stderr
	if err := sess.Run(remoteCmd); err != nil {
		return fmt.Errorf("native ssh deploy failed (%s): %v (%s)", arch, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func startNativeSSHDaemon(host string) (*ssh.Client, *ssh.Session, io.WriteCloser, *bufio.Reader, error) {
	client, err := dialNativeSSH(host)
	if err != nil {
		return nil, nil, nil, nil, err
	}

	launchCmd := protocol.RemoteWorkerLaunchCmd("worker --daemon")

	openDaemon := func() (*ssh.Session, io.WriteCloser, *bufio.Reader, int, error) {
		sess, err := client.NewSession()
		if err != nil {
			return nil, nil, nil, 1, err
		}
		stdin, err := sess.StdinPipe()
		if err != nil {
			_ = sess.Close()
			return nil, nil, nil, 1, err
		}
		stdout, err := sess.StdoutPipe()
		if err != nil {
			_ = sess.Close()
			return nil, nil, nil, 1, err
		}
		if err := sess.Start(launchCmd); err != nil {
			_ = sess.Close()
			return nil, nil, nil, 1, err
		}
		reader := bufio.NewReader(stdout)
		readyLine, err := reader.ReadString('\n')
		if err != nil || !strings.Contains(readyLine, "ready") {
			waitErr := sess.Wait()
			_ = sess.Close()
			code := 1
			if ee, ok := waitErr.(*ssh.ExitError); ok {
				code = ee.ExitStatus()
			}
			return nil, nil, nil, code, fmt.Errorf("daemon handshake failed (exit %d)", code)
		}
		return sess, stdin, reader, 0, nil
	}

	sess, stdin, reader, code, err := openDaemon()
	if err == nil {
		return client, sess, stdin, reader, nil
	}
	if code == 127 {
		if depErr := deployWorkerOverSession(client); depErr != nil {
			_ = client.Close()
			return nil, nil, nil, nil, depErr
		}
		sess, stdin, reader, _, err = openDaemon()
		if err != nil {
			_ = client.Close()
			return nil, nil, nil, nil, err
		}
		return client, sess, stdin, reader, nil
	}
	_ = client.Close()
	return nil, nil, nil, nil, err
}

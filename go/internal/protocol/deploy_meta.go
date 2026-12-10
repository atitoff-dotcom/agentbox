package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

func NormalizeRemoteArch(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "x86_64", "amd64":
		return "amd64", nil
	case "aarch64", "arm64":
		return "arm64", nil
	default:
		return "", fmt.Errorf("unsupported remote architecture %q (supported: amd64, arm64)", strings.TrimSpace(raw))
	}
}

func ParseRemotePlatform(raw string) (string, error) {
	fields := strings.Fields(raw)
	if len(fields) < 2 {
		return "", fmt.Errorf("unexpected uname output: %q", strings.TrimSpace(raw))
	}
	if strings.ToLower(fields[0]) != "linux" {
		return "", fmt.Errorf("unsupported remote OS %q (only linux workers are embedded)", fields[0])
	}
	return NormalizeRemoteArch(fields[1])
}

func EmbeddedWorkerGz(arch string) ([]byte, error) {
	norm, err := NormalizeRemoteArch(arch)
	if err != nil {
		return nil, err
	}
	var data []byte
	switch norm {
	case "amd64":
		data = EmbeddedWorkerLinuxAmd64Gz
	case "arm64":
		data = EmbeddedWorkerLinuxArm64Gz
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("embedded worker binary for linux/%s not bundled in this build", norm)
	}
	return data, nil
}

func WorkerHash12ForArch(arch string) string {
	data, err := EmbeddedWorkerGz(arch)
	if err != nil || len(data) == 0 {
		return "dev"
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:12]
}

func WorkerHash12() string {
	return WorkerHash12ForArch("amd64")
}

func RemoteWorkerBinPathForArch(arch string) string {
	return fmt.Sprintf("$HOME/.agentbox/worker-go-%s-%s", arch, WorkerHash12ForArch(arch))
}

func RemoteWorkerBinPath() string {
	return RemoteWorkerBinPathForArch("amd64")
}

func RemoteWorkerLaunchCmd(workerArgs string) string {
	hAmd64 := WorkerHash12ForArch("amd64")
	hArm64 := WorkerHash12ForArch("arm64")
	return fmt.Sprintf(
		`m=$(uname -m); case "$m" in x86_64|amd64) b="$HOME/.agentbox/worker-go-amd64-%s";; aarch64|arm64) b="$HOME/.agentbox/worker-go-arm64-%s";; *) exit 127;; esac; "$b" %s 2>/dev/null || exit 127`,
		hAmd64, hArm64, workerArgs,
	)
}

func RemoteWorkerDeployCmd(arch string) string {
	remoteBin := RemoteWorkerBinPathForArch(arch)
	tmpBin := remoteBin + ".tmp"
	return fmt.Sprintf(
		`mkdir -p "$HOME/.agentbox" && rm -f "$HOME/.agentbox/worker-go-%s-"* && gzip -d > "%s" && chmod +x "%s" && mv -f "%s" "%s"`,
		arch, tmpBin, tmpBin, tmpBin, remoteBin,
	)
}

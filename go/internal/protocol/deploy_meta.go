package protocol

import (
	"crypto/sha256"
	"encoding/hex"
)

func WorkerHash12() string {
	if len(EmbeddedWorkerLinuxAmd64Gz) == 0 {
		return "dev"
	}
	sum := sha256.Sum256(EmbeddedWorkerLinuxAmd64Gz)
	return hex.EncodeToString(sum[:])[:12]
}

func RemoteWorkerBinPath() string {
	return "~/.agentbox/worker-go-" + WorkerHash12()
}

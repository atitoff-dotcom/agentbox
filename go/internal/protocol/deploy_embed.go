//go:build embed_worker

package protocol

import _ "embed"

//go:embed embedded/worker-linux-amd64.gz
var EmbeddedWorkerLinuxAmd64Gz []byte

//go:embed embedded/worker-linux-arm64.gz
var EmbeddedWorkerLinuxArm64Gz []byte

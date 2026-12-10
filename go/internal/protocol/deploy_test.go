package protocol

import (
	"strings"
	"testing"
)

func TestNormalizeRemoteArch(t *testing.T) {
	cases := map[string]string{
		"x86_64":    "amd64",
		"amd64":     "amd64",
		"aarch64\n": "arm64",
		"ARM64":     "arm64",
	}
	for in, want := range cases {
		got, err := NormalizeRemoteArch(in)
		if err != nil || got != want {
			t.Fatalf("NormalizeRemoteArch(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}
	if _, err := NormalizeRemoteArch("armv7l"); err == nil {
		t.Fatal("expected error for unsupported arch armv7l")
	}
}

func TestParseRemotePlatform(t *testing.T) {
	arch, err := ParseRemotePlatform("Linux\naarch64\n")
	if err != nil || arch != "arm64" {
		t.Fatalf("got (%q, %v), want (arm64, nil)", arch, err)
	}
	if _, err := ParseRemotePlatform("Darwin arm64"); err == nil {
		t.Fatal("expected error for non-Linux OS")
	}
}

func TestRemoteWorkerCommands(t *testing.T) {
	launch := RemoteWorkerLaunchCmd("worker --daemon")
	if !strings.Contains(launch, "worker-go-amd64-") || !strings.Contains(launch, "worker-go-arm64-") {
		t.Fatalf("launch command missing arch paths: %s", launch)
	}
	deploy := RemoteWorkerDeployCmd("arm64")
	if !strings.Contains(deploy, "worker-go-arm64-") {
		t.Fatalf("deploy command missing arm64 path: %s", deploy)
	}
}

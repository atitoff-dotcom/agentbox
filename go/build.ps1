$ErrorActionPreference = "Stop"
$ScriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
Set-Location $ScriptDir

$EmbedDir = Join-Path $ScriptDir "internal/protocol/embedded"
New-Item -ItemType Directory -Force -Path $EmbedDir | Out-Null

foreach ($Arch in @("amd64", "arm64")) {
    Write-Host "[worker] Cross-compiling & compressing Linux $Arch worker..."
    $env:GOOS = "linux"
    $env:GOARCH = $Arch
    $env:CGO_ENABLED = "0"
    $LinuxBin = Join-Path $EmbedDir "worker-linux-$Arch"
    go build -ldflags="-s -w" -o $LinuxBin ./cmd/agentbox
    python -c "import gzip, pathlib; p=pathlib.Path(r'$LinuxBin'); pathlib.Path(r'$LinuxBin.gz').write_bytes(gzip.compress(p.read_bytes(), compresslevel=9)); p.unlink()"
}

Write-Host "[client] Building Windows amd64 agentbox.exe..."
$env:GOOS = "windows"
$env:GOARCH = "amd64"
$env:CGO_ENABLED = "0"
go build -tags embed_worker -ldflags="-s -w" -o (Join-Path $ScriptDir "agentbox.exe") ./cmd/agentbox

Write-Host "Build complete!"

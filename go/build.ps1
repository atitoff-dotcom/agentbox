$ErrorActionPreference = "Stop"
$ScriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
Set-Location $ScriptDir

$EmbedDir = Join-Path $ScriptDir "internal/protocol/embedded"
New-Item -ItemType Directory -Force -Path $EmbedDir | Out-Null

Write-Host "[1/3] Cross-compiling Linux amd64 worker..."
$env:GOOS = "linux"
$env:GOARCH = "amd64"
$env:CGO_ENABLED = "0"
$LinuxBin = Join-Path $EmbedDir "worker-linux-amd64"
go build -ldflags="-s -w" -o $LinuxBin ./cmd/agentbox

Write-Host "[2/3] Compressing worker binary with gzip..."
python -c "import gzip, pathlib; p=pathlib.Path(r'$LinuxBin'); pathlib.Path(r'$LinuxBin.gz').write_bytes(gzip.compress(p.read_bytes(), compresslevel=9)); p.unlink()"

Write-Host "[3/3] Building Windows amd64 agentbox.exe..."
$env:GOOS = "windows"
$env:GOARCH = "amd64"
$env:CGO_ENABLED = "0"
go build -tags embed_worker -ldflags="-s -w" -o (Join-Path $ScriptDir "agentbox.exe") ./cmd/agentbox

Write-Host "Build complete!"

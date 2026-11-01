# Builds the Tsukuru desktop app: web client -> embedded copy -> windowed exe.
# Usage: pwsh ./build.ps1 [-SkipWeb] [-SkipExe]
#   -SkipWeb  reuse an existing web/dist instead of running `npm run build`
#   -SkipExe  only refresh the embedded copy (what the tests need)
param(
    [switch]$SkipWeb,
    [switch]$SkipExe
)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $MyInvocation.MyCommand.Path
$web = Join-Path $root '..\web'
$dist = Join-Path $web 'dist'
$embed = Join-Path $root 'internal\webdist\dist'

if (-not $SkipWeb) {
    Push-Location $web
    try {
        npm run build
        if ($LASTEXITCODE -ne 0) { throw 'web build failed' }
    }
    finally { Pop-Location }
}

if (-not (Test-Path (Join-Path $dist 'index.html'))) {
    throw "web/dist has no index.html: run without -SkipWeb"
}

if (Test-Path $embed) { Remove-Item -Recurse -Force $embed }
Copy-Item -Recurse $dist $embed

if ($SkipExe) { return }

Push-Location $root
try {
    # Icon resource: go-winres is pinned by the tool directive in go.mod. The
    # generated .syso is gitignored and picked up by go build.
    go run github.com/tc-hib/go-winres make --in winres/winres.json --arch amd64
    if ($LASTEXITCODE -ne 0) { throw "go-winres failed" }
    # production: Wails' debug logger writes to stderr otherwise.
    $env:CGO_ENABLED = '0'
    go build -tags production -ldflags '-H windowsgui' -o tsukuru-desktop.exe .
    if ($LASTEXITCODE -ne 0) { throw 'go build failed' }
}
finally { Pop-Location }

<#
.SYNOPSIS
    交叉编译 agy-quota 全平台发布二进制到 dist/ 目录（零 CGO，纯 Go SQLite）。
#>
param(
    [string]$Version = "0.5.5",
    [string]$OutDir = "dist"
)

$ErrorActionPreference = "Stop"

if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    if (Test-Path "C:\Program Files\Go\bin\go.exe") {
        $env:PATH = "C:\Program Files\Go\bin;" + $env:PATH
    }
}

$Commit = "dev"
try {
    $gitOut = git rev-parse --short HEAD 2>$null
    if ($LASTEXITCODE -eq 0 -and $gitOut) { $Commit = $gitOut.Trim() }
} catch {}

$BuildTime = (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ")
$LdFlags = "-s -w -X github.com/agy-quota/agy-quota/internal/version.Version=$Version -X github.com/agy-quota/agy-quota/internal/version.Commit=$Commit -X github.com/agy-quota/agy-quota/internal/version.BuildTime=$BuildTime"

$Targets = @(
    @{ GOOS = "windows"; GOARCH = "amd64"; Ext = ".exe" },
    @{ GOOS = "darwin";  GOARCH = "arm64"; Ext = "" },
    @{ GOOS = "darwin";  GOARCH = "amd64"; Ext = "" },
    @{ GOOS = "linux";   GOARCH = "amd64"; Ext = "" },
    @{ GOOS = "linux";   GOARCH = "arm64"; Ext = "" }
)

New-Item -ItemType Directory -Force -Path $OutDir | Out-Null

foreach ($t in $Targets) {
    $outName = "agy-quota-$($t.GOOS)-$($t.GOARCH)$($t.Ext)"
    $outPath = Join-Path $OutDir $outName
    Write-Host "编译 $outName ..."
    $env:CGO_ENABLED = "0"
    $env:GOOS = $t.GOOS
    $env:GOARCH = $t.GOARCH
    & go build -trimpath -ldflags $LdFlags -o $outPath ./cmd/agy-quota
    if ($LASTEXITCODE -ne 0) {
        throw "编译 $outName 失败"
    }
    $sizeMB = [Math]::Round((Get-Item $outPath).Length / 1MB, 2)
    Write-Host "  完成: $outPath ($sizeMB MB)"
}

Remove-Item Env:GOOS -ErrorAction SilentlyContinue
Remove-Item Env:GOARCH -ErrorAction SilentlyContinue
Remove-Item Env:CGO_ENABLED -ErrorAction SilentlyContinue

Write-Host "`n全部 5 个平台二进制构建完成，输出目录：$OutDir"

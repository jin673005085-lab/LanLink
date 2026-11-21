param([string]$SignalURL = '')
$ErrorActionPreference = 'Stop'
$repoRoot = Split-Path $PSScriptRoot -Parent
$windres = (Get-Command windres.exe -ErrorAction SilentlyContinue).Source
if (-not $windres) { throw '找不到 windres.exe。请将 MSYS2 UCRT64 的 bin 目录加入 PATH' }
$resource = Join-Path $PSScriptRoot 'cli/lanlink_release_windows_amd64.syso'
if (Test-Path -LiteralPath $resource) { throw "已有发布资源文件，请确认没有其他构建在运行：$resource" }
$temp = Join-Path ([IO.Path]::GetTempPath()) ('lanlink-cli-' + [Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $temp | Out-Null
$resourceCreated = $false
$previousBuildEnv = @{ GOOS = $env:GOOS; GOARCH = $env:GOARCH; CGO_ENABLED = $env:CGO_ENABLED }
Push-Location $repoRoot
try {
    if ($SignalURL -and $SignalURL -notmatch '^https://[A-Za-z0-9.-]+(:[0-9]+)?/?$') {
        throw 'SignalURL 必须是 HTTPS 根域名地址'
    }
    Copy-Item -LiteralPath (Join-Path $PSScriptRoot 'gui/build/windows/LanLink.manifest') -Destination (Join-Path $temp 'LanLink.manifest')
    Push-Location $temp
    try {
        '1 24 "LanLink.manifest"' | Set-Content -LiteralPath 'LanLink.rc' -Encoding ascii
        & $windres --target=pe-x86-64 --input-format=rc --output-format=coff -i LanLink.rc -o LanLink.syso
        if ($LASTEXITCODE -ne 0) { throw '编译 Windows 管理员权限清单失败' }
    } finally { Pop-Location }
    [IO.File]::Copy((Join-Path $temp 'LanLink.syso'), $resource, $false)
    $resourceCreated = $true
    $env:GOOS = 'windows'
    $env:GOARCH = 'amd64'
    $env:CGO_ENABLED = '0'
    New-Item -ItemType Directory -Path dist -Force | Out-Null
    $linkFlags = '-s -w'
    if ($SignalURL) { $linkFlags += " -X main.defaultSignalURL=$($SignalURL.TrimEnd('/'))" }
    go build -trimpath -ldflags $linkFlags -o dist/lanlink.exe ./app/cli
    if ($LASTEXITCODE -ne 0) { throw '编译失败' }
    Write-Output '已生成 dist/lanlink.exe（包含 Wintun，启动时需要管理员权限）'
} finally {
    if ($resourceCreated) { Remove-Item -LiteralPath $resource -ErrorAction SilentlyContinue }
    foreach ($file in 'LanLink.manifest', 'LanLink.rc', 'LanLink.syso') {
        Remove-Item -LiteralPath (Join-Path $temp $file) -ErrorAction SilentlyContinue
    }
    Remove-Item -LiteralPath $temp -ErrorAction SilentlyContinue
    foreach ($name in $previousBuildEnv.Keys) {
        if ($null -eq $previousBuildEnv[$name]) { Remove-Item -LiteralPath "Env:$name" -ErrorAction SilentlyContinue }
        else { Set-Item -LiteralPath "Env:$name" -Value $previousBuildEnv[$name] }
    }
    Pop-Location
}

param(
    [string]$Version = '0.11.3',
    [string]$Icon = (Join-Path $PSScriptRoot 'build/windows/LanLink.ico'),
    [string]$OutputPath = (Join-Path $PSScriptRoot '../../dist/LanLink-GUI.exe')
)
$ErrorActionPreference = 'Stop'
if ($Version -notmatch '^\d{1,5}\.\d{1,5}\.\d{1,5}(\.\d{1,5})?$') { throw '版本号应为三段或四段数字，例如 0.7.0' }
$parts = @($Version.Split('.') | ForEach-Object { [int]$_ })
if ($parts | Where-Object { $_ -gt 65535 }) { throw '版本号每段不能超过 65535' }
if ($parts.Count -eq 3) { $parts += 0 }
$numeric = $parts -join ','
$iconPath = (Resolve-Path -LiteralPath $Icon).Path
if ([IO.Path]::GetExtension($iconPath) -ne '.ico') { throw '图标必须是 Windows .ico 文件' }
$manifest = Join-Path $PSScriptRoot 'build/windows/LanLink.manifest'
$windres = (Get-Command windres.exe -ErrorAction SilentlyContinue).Source
if (-not $windres) { throw '找不到 windres.exe。请安装 MSYS2 UCRT64 的 binutils 并把其 bin 目录加入 PATH' }
$nodeExe = (Get-Command node.exe).Source
$npmCLI = Join-Path (Split-Path $nodeExe -Parent) 'node_modules/npm/bin/npm-cli.js'
function Invoke-Npm {
    if (Test-Path -LiteralPath $npmCLI) { & $nodeExe $npmCLI @args }
    else { npm.cmd @args }
}
$repoRoot = Split-Path (Split-Path $PSScriptRoot -Parent) -Parent
$output = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($OutputPath)
$previousVersion = $env:VITE_LANLINK_VERSION
Push-Location (Join-Path $PSScriptRoot 'frontend')
try {
    $env:VITE_LANLINK_VERSION = $Version
    Invoke-Npm ci
    if ($LASTEXITCODE -ne 0) { throw '安装前端依赖失败' }
    Invoke-Npm run build
    if ($LASTEXITCODE -ne 0) { throw '前端构建失败' }
} finally {
    $env:VITE_LANLINK_VERSION = $previousVersion
    Pop-Location
}
$resource = Join-Path $PSScriptRoot 'lanlink_release_windows_amd64.syso'
if (Test-Path -LiteralPath $resource) { throw "已有发布资源文件，请确认没有其他构建在运行：$resource" }
$temp = Join-Path ([IO.Path]::GetTempPath()) ('lanlink-' + [Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $temp | Out-Null
$resourceCreated = $false
$previousBuildEnv = @{ GOOS = $env:GOOS; GOARCH = $env:GOARCH; CGO_ENABLED = $env:CGO_ENABLED }
Push-Location $repoRoot
try {
    $env:GOOS = 'windows'
    $env:GOARCH = 'amd64'
    $env:CGO_ENABLED = '0'
    Copy-Item -LiteralPath $iconPath -Destination (Join-Path $temp 'LanLink.ico')
    Copy-Item -LiteralPath $manifest -Destination (Join-Path $temp 'LanLink.manifest')
    Push-Location $temp
    try {
    @"
3 ICON "LanLink.ico"
1 24 "LanLink.manifest"
1 VERSIONINFO
FILEVERSION $numeric
PRODUCTVERSION $numeric
FILEOS 0x00040004
FILETYPE 1
BEGIN
  BLOCK "StringFileInfo"
  BEGIN
    BLOCK "040904B0"
    BEGIN
      VALUE "FileDescription", "LanLink"
      VALUE "FileVersion", "$Version"
      VALUE "InternalName", "LanLink"
      VALUE "OriginalFilename", "LanLink-GUI.exe"
      VALUE "ProductName", "LanLink"
      VALUE "ProductVersion", "$Version"
    END
  END
  BLOCK "VarFileInfo"
  BEGIN
    VALUE "Translation", 0x0409, 1200
  END
END
"@ | Set-Content -LiteralPath 'LanLink.rc' -Encoding ascii
        & $windres --target=pe-x86-64 --input-format=rc --output-format=coff -i LanLink.rc -o LanLink.syso
        if ($LASTEXITCODE -ne 0) { throw '编译 Windows 图标和版本资源失败' }
    } finally {
        Pop-Location
    }
    [IO.File]::Copy((Join-Path $temp 'LanLink.syso'), $resource, $false)
    $resourceCreated = $true
    New-Item -ItemType Directory -Path (Split-Path -Parent $output) -Force | Out-Null
    go build -tags 'desktop,production' -trimpath -ldflags '-s -w -H windowsgui' -o $output ./app/gui
    if ($LASTEXITCODE -ne 0) { throw 'Windows GUI 构建失败' }
    if ((Get-Item -LiteralPath $output).VersionInfo.ProductVersion -ne $Version) { throw 'EXE 版本资源校验失败' }
    Get-FileHash -LiteralPath $output -Algorithm SHA256
} finally {
    if ($resourceCreated) { Remove-Item -LiteralPath $resource -ErrorAction SilentlyContinue }
    foreach ($file in 'LanLink.ico', 'LanLink.manifest', 'LanLink.rc', 'LanLink.syso') {
        Remove-Item -LiteralPath (Join-Path $temp $file) -ErrorAction SilentlyContinue
    }
    Remove-Item -LiteralPath $temp -ErrorAction SilentlyContinue
    foreach ($name in $previousBuildEnv.Keys) {
        if ($null -eq $previousBuildEnv[$name]) { Remove-Item -LiteralPath "Env:$name" -ErrorAction SilentlyContinue }
        else { Set-Item -LiteralPath "Env:$name" -Value $previousBuildEnv[$name] }
    }
    Pop-Location
}

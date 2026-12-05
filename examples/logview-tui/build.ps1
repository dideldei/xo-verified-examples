param(
  [string]$Xo,
  [string]$Clang,
  [string]$Output = "logview.exe",
  [switch]$UseWslClang,
  [switch]$PrepareWslClang,
  [switch]$Test
)

$ErrorActionPreference = 'Stop'
Push-Location $PSScriptRoot
$settings = @{}
foreach ($name in 'XO_STD', 'XO_CLANG', 'XO_CACHE_HOME') {
  $settings[$name] = [Environment]::GetEnvironmentVariable($name, 'Process')
}
try {
  $xoExe = if ($Xo) { (Resolve-Path -LiteralPath $Xo).Path } else { (Get-Command xo.exe -CommandType Application).Source }
  $version = & $xoExe version
  if ($LASTEXITCODE -ne 0 -or $version -ne 'xo 0.58.0 windows/amd64') {
    throw "Expected Xo 0.58.0 windows/amd64, found $version"
  }
  $tools = (New-Item -ItemType Directory -Path .toolchain -Force).FullName
  $env:XO_CACHE_HOME = (New-Item -ItemType Directory -Path .xo-cache -Force).FullName

  # Keep the upstream distribution intact. Native Xo 0.58.0 modifies the
  # shared output code page before main. The Win32 port writes UTF-16.
  $stdSource = Join-Path (Get-Item $xoExe).Directory.Parent.FullName 'lib/xo/std'
  $privateStd = Join-Path $tools 'xo-std'
  if (!(Test-Path -LiteralPath $privateStd)) {
    Copy-Item -LiteralPath $stdSource -Destination $privateStd -Recurse
  }
  $sourceEntry = Join-Path $stdSource 'native/llrt/entry.xo'
  $privateEntry = Join-Path $privateStd 'native/llrt/entry.xo'
  $entry = Get-Content -LiteralPath $sourceEntry -Raw
  $statement = 'let _cp = sys_windows.SetConsoleOutputCP(CP_UTF8)'
  if ($entry.IndexOf($statement) -lt 0) {
    throw 'The expected startup statement is missing from native/llrt/entry.xo'
  }
  $patched = $entry.Replace($statement, '// The application writes Unicode via WriteConsoleW without changing the code page.')
  if ($patched -ne (Get-Content -LiteralPath $privateEntry -Raw)) {
    Set-Content -LiteralPath $privateEntry -Value $patched -Encoding utf8 -NoNewline
  }
  $env:XO_STD = $privateStd

  if ($UseWslClang -or $PrepareWslClang) {
    if ($PrepareWslClang) {
      $wslFolder = '/mnt/' + $tools.Substring(0, 1).ToLowerInvariant() +
        ($tools.Substring(2) -replace '\\', '/')
      $bootstrap = $wslFolder + '/../build-tools/prepare-wsl-clang.sh'
      & wsl.exe -d Ubuntu --cd $wslFolder -- sh $bootstrap
      if ($LASTEXITCODE -ne 0) { throw 'WSL Clang preparation failed' }
    }
    $wslClang = Join-Path $tools 'wsl-clang.exe'
    $wrapperSource = Join-Path $PSScriptRoot 'build-tools/wsl-clang.cs'
    if (!(Test-Path $wslClang) -or (Get-Item $wrapperSource).LastWriteTimeUtc -gt (Get-Item $wslClang).LastWriteTimeUtc) {
      $csc = Join-Path $env:SystemRoot 'Microsoft.NET/Framework64/v4.0.30319/csc.exe'
      & $csc /nologo "/out:$wslClang" $wrapperSource
      if ($LASTEXITCODE -ne 0) { throw 'WSL Clang launcher build failed' }
    }
    $env:XO_CLANG = $wslClang
  } elseif ($Clang) {
    $env:XO_CLANG = (Resolve-Path -LiteralPath $Clang).Path
  }
  if ($Test) {
    & $xoExe check --offline .
    if ($LASTEXITCODE -ne 0) { throw 'Xo check failed' }
    & $xoExe test --offline --fail-empty .
    if ($LASTEXITCODE -ne 0) { throw 'Xo tests failed' }
  }
  & $xoExe build --offline --release -o $Output .
  if ($LASTEXITCODE -ne 0) { throw 'Xo build failed' }
} finally {
  foreach ($name in $settings.Keys) {
    [Environment]::SetEnvironmentVariable($name, $settings[$name], 'Process')
  }
  Pop-Location
}

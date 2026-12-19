# Install from GitHub Releases or a local archive and checksum.
$ErrorActionPreference = 'Stop'
$cpu = $env:PROCESSOR_ARCHITEW6432
if (!$cpu) { $cpu = $env:PROCESSOR_ARCHITECTURE }
switch ($cpu) {
    'AMD64' { $arch = 'amd64' }
    'ARM64' { $arch = 'arm64' }
    default { throw "Unsupported Windows processor $cpu" }
}

$archive = "gx-windows-$arch.tar.gz"
$dest = $env:GX_INSTALL_DIR
if (!$dest) { $dest = Join-Path $env:LOCALAPPDATA 'Programs\gx' }
if ($dest -notmatch '^(?:[A-Za-z]:[\\/]|\\\\)') { throw 'GX_INSTALL_DIR must be an absolute path.' }
$target = Join-Path $dest 'gx.exe'
$stage = Join-Path $dest ('.gx-install-' + [guid]::NewGuid())
[void][IO.Directory]::CreateDirectory($stage)
try {
    foreach ($file in @("$archive.sha256", $archive)) {
        $path = Join-Path $stage $file
        if ($env:GX_RELEASE_DIR) {
            Copy-Item -LiteralPath (Join-Path $env:GX_RELEASE_DIR $file) -Destination $path
        } else {
            Invoke-WebRequest -UseBasicParsing -Uri "https://github.com/skanga/gx/releases/latest/download/$file" -OutFile $path -TimeoutSec 180
        }
    }
    $package = Join-Path $stage $archive
    $digest = (Get-FileHash -LiteralPath $package -Algorithm SHA256).Hash
    if ([IO.File]::ReadAllText("$package.sha256").TrimEnd() -ine "$digest  $archive") {
        throw "Checksum mismatch for $archive"
    }
    & "$env:SystemRoot\System32\tar.exe" -xzf $package -C $stage gx.exe
    if ($LASTEXITCODE -ne 0) { throw 'Could not extract gx.exe.' }
    $exe = Join-Path $stage 'gx.exe'
    $item = Get-Item -LiteralPath $exe
    if (!$item.Length -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
        throw 'Invalid gx.exe in archive.'
    }
    if (Test-Path -LiteralPath $target) {
        $old = Get-Item -LiteralPath $target
        if ($old.PSIsContainer -or ($old.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
            throw "Refusing to replace a link or directory at $target"
        }
        [IO.File]::Replace($exe, $target, (Join-Path $stage 'previous.exe'))
    } else {
        [IO.File]::Move($exe, $target)
    }
    Write-Host "Installed $target"
    if (($env:Path -split ';') -notcontains $dest) { Write-Host "Add $dest to your user Path." }
} finally {
    Remove-Item -LiteralPath $stage -Recurse -Force
}

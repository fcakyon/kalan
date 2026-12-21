& {
  $ErrorActionPreference = "Stop"
  $ProgressPreference = "SilentlyContinue"

  if ($PSVersionTable.PSVersion.Major -lt 6) {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    Add-Type -AssemblyName System.IO.Compression.FileSystem
  }

  $repo = "https://github.com/fcakyon/kalan/releases"
  $version = if ($env:KALAN_VERSION) { $env:KALAN_VERSION } else { "latest" }
  $installDir = if ($env:KALAN_INSTALL_DIR) {
    $env:KALAN_INSTALL_DIR
  } else {
    Join-Path $env:LOCALAPPDATA "Programs\kalan"
  }
  $installDir = $installDir.TrimEnd('\')
  if (-not $installDir) {
    $installDir = $env:LOCALAPPDATA
  }

  if ($version -ceq "latest") {
    $base = "$repo/latest/download"
  } elseif ($version -cmatch '^v[0-9]+\.[0-9]+\.[0-9]+\z') {
    $base = "$repo/download/$version"
  } else {
    throw "Expected KALAN_VERSION like v0.2.0"
  }

  $rawArch = try {
    [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString()
  } catch {
    if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
  }

  switch ($rawArch) {
    "ARM64" { $arch = "arm64" }
    "X64" { $arch = "amd64" }
    "AMD64" { $arch = "amd64" }
    default { throw "Unsupported architecture: $rawArch" }
  }

  $archive = "kalan-windows-$arch.zip"
  $tmp = Join-Path ([System.IO.Path]::GetTempPath()) ("kalan-" + [System.Guid]::NewGuid().ToString("N"))
  $staging = $null
  $backup = $null
  [void][System.IO.Directory]::CreateDirectory($tmp)

  try {
    $checksumPath = Join-Path $tmp "checksums.txt"
    Invoke-WebRequest -UseBasicParsing -Uri "$base/checksums.txt" -OutFile $checksumPath

    $expected = $null
    foreach ($line in Get-Content -LiteralPath $checksumPath) {
      $parts = $line -split '\s+'
      if ($parts.Length -ge 2 -and $parts[1] -ceq $archive) {
        $expected = $parts[0]
        break
      }
    }
    if (-not $expected) {
      throw "Checksum entry missing for $archive"
    }

    $zipPath = Join-Path $tmp $archive
    Invoke-WebRequest -UseBasicParsing -Uri "$base/$archive" -OutFile $zipPath

    $actual = (Get-FileHash -Algorithm SHA256 -LiteralPath $zipPath).Hash
    if ($actual -ne $expected) {
      throw "Checksum mismatch for $archive"
    }

    [void][System.IO.Directory]::CreateDirectory($installDir)
    $staging = Join-Path $installDir (".kalan.tmp." + [System.Guid]::NewGuid().ToString("N") + ".exe")
    $zip = [System.IO.Compression.ZipFile]::OpenRead($zipPath)
    try {
      $entry = $zip.Entries | Where-Object { $_.FullName -ceq "kalan.exe" } | Select-Object -First 1
      if (-not $entry) {
        throw "kalan.exe missing from $archive"
      }
      [System.IO.Compression.ZipFileExtensions]::ExtractToFile($entry, $staging, $true)
    } finally {
      $zip.Dispose()
    }

    $target = Join-Path $installDir "kalan.exe"
    if (Test-Path -LiteralPath $target) {
      $backup = Join-Path $installDir (".kalan.old." + [System.Guid]::NewGuid().ToString("N") + ".exe")
      Move-Item -LiteralPath $target -Destination $backup -Force
    }
    try {
      Move-Item -LiteralPath $staging -Destination $target -Force
      $staging = $null
    } catch {
      if ($backup -and (Test-Path -LiteralPath $backup)) {
        Move-Item -LiteralPath $backup -Destination $target -Force -ErrorAction SilentlyContinue
      }
      throw
    }
    if ($backup -and (Test-Path -LiteralPath $backup)) {
      Remove-Item -LiteralPath $backup -Force -ErrorAction SilentlyContinue
    }

    $envKey = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey("Environment", $true)
    try {
      if ($envKey) {
        $rawUserPath = $envKey.GetValue("Path", "", "DoNotExpandEnvironmentNames")
        $entries = @($rawUserPath -split ';' | Where-Object { $_ })
        $hasEntry = $entries | Where-Object {
          [Environment]::ExpandEnvironmentVariables($_).TrimEnd('\').Equals($installDir, [System.StringComparison]::OrdinalIgnoreCase)
        }
        if (-not $hasEntry) {
          $nextPath = ($entries + $installDir) -join ';'
          $envKey.SetValue("Path", $nextPath, [Microsoft.Win32.RegistryValueKind]::ExpandString)
          $env:Path = "$env:Path;$installDir"
          if (-not ("Kalan.NativeMethods" -as [type])) {
            Add-Type -Namespace "Kalan" -Name "NativeMethods" -MemberDefinition @"
[System.Runtime.InteropServices.DllImport("user32.dll", SetLastError = true, CharSet = System.Runtime.InteropServices.CharSet.Auto)]
public static extern System.IntPtr SendMessageTimeout(System.IntPtr hWnd, uint Msg, System.UIntPtr wParam, string lParam, uint fuFlags, uint uTimeout, out System.UIntPtr lpdwResult);
"@
          }
          $broadcastResult = [System.UIntPtr]::Zero
          [void][Kalan.NativeMethods]::SendMessageTimeout([System.IntPtr]0xffff, 0x001A, [System.UIntPtr]::Zero, "Environment", 2, 5000, [ref]$broadcastResult)
          Write-Output "Added $installDir to your user PATH."
        }
      }
    } finally {
      if ($envKey) { $envKey.Dispose() }
    }

    $versionOutput = & $target --version
    if ($LASTEXITCODE -ne 0) {
      throw "Failed to run $target --version (exit $LASTEXITCODE)"
    }
    Write-Output "Installed $versionOutput to $target"
  } finally {
    if ($staging -and (Test-Path -LiteralPath $staging)) {
      Remove-Item -LiteralPath $staging -Force -ErrorAction SilentlyContinue
    }
    if (Test-Path -LiteralPath $tmp) {
      Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
    }
  }
}

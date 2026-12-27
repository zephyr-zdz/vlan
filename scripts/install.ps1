# Installs or updates vlan on Windows 10, 11 and Server, in a PowerShell that runs as
# administrator:
#
#   irm BASE-URL/install.ps1 | iex
#   & ([scriptblock]::Create((irm BASE-URL/install.ps1))) SERVER-KEY@ADDRESS
#
# This is a template. scripts/publish.sh fills in BaseUrl and DefaultJoin. It has to
# work with Windows PowerShell 5.1, and with ASCII characters only.

param([string]$Join = '')

# The block keeps the settings and variables out of the session of the user. It never
# calls exit, which would close the window.
& {
    param([string]$Join)

    $BaseUrl = ''
    $DefaultJoin = ''

    Set-StrictMode -Version 2
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue' # Expand-Archive would show a progress bar
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

    # The driver of the virtual interface, signed by the authors of WireGuard. The
    # checksum is from https://www.wintun.net.
    $WintunUrl = 'https://www.wintun.net/builds/wintun-0.14.1.zip'
    $WintunHash = '07c256185d6ee3652e09fa55c0b673e2624b565e02c4b9091c79ca7d2f24ef51'

    # Limits for downloads, in seconds: for all attempts together, and for a connection
    # over which nothing arrives. Invoke-WebRequest has no limits that hold in all versions.
    $SumsTime = 120
    $ProgramTime = 900
    $StallTime = 30
    $RetryDelay = 2

    Add-Type -AssemblyName System.Net.Http

    # Wait-Task waits for a part of a download and returns its result.
    function Wait-Task($Task, [Diagnostics.Stopwatch]$Clock, [int]$Limit) {
        $left = [Math]::Min($StallTime, $Limit - $Clock.Elapsed.TotalSeconds)
        if ($left -le 0 -or -not $Task.Wait([TimeSpan]::FromSeconds($left))) {
            throw (New-Object TimeoutException 'it took too long')
        }
        $Task.Result
    }

    # Get-File downloads a file. It tries again after problems that may pass.
    function Get-File([string]$Url, [string]$File, [int]$Limit) {
        $clock = [Diagnostics.Stopwatch]::StartNew()
        for ($attempt = 1; ; $attempt++) {
            $client = $null
            $response = $null
            $target = $null
            $final = $false
            try {
                $client = New-Object Net.Http.HttpClient
                $client.Timeout = [TimeSpan]::FromSeconds($Limit)
                $response = Wait-Task $client.GetAsync($Url, [Net.Http.HttpCompletionOption]::ResponseHeadersRead) $clock $Limit
                if (-not $response.IsSuccessStatusCode) {
                    $code = [int]$response.StatusCode
                    $final = $code -lt 500 -and $code -ne 408 -and $code -ne 429
                    throw "the server answered with status $code"
                }
                $source = Wait-Task $response.Content.ReadAsStreamAsync() $clock $Limit
                $target = [IO.File]::Create($File)
                $buffer = New-Object byte[] 131072
                $length = 0
                while (($count = Wait-Task $source.ReadAsync($buffer, 0, $buffer.Length) $clock $Limit) -gt 0) {
                    $target.Write($buffer, 0, $count)
                    $length += $count
                }
                $expected = $response.Content.Headers.ContentLength
                if ($null -ne $expected -and $length -ne $expected) { throw 'the connection broke off' }
                return
            } catch {
                $reason = $_.Exception.GetBaseException().Message
                if ($final -or $attempt -ge 4 -or $clock.Elapsed.TotalSeconds + $RetryDelay -ge $Limit) {
                    throw "Cannot download ${Url}: $reason. Nothing was installed."
                }
            } finally {
                if ($null -ne $target) { $target.Dispose() }
                if ($null -ne $response) { $response.Dispose() }
                if ($null -ne $client) { $client.Dispose() }
            }
            Start-Sleep -Seconds $RetryDelay
        }
    }

    function Get-Checked([string]$Url, [string]$File, [string]$Hash) {
        Get-File $Url $File $ProgramTime
        if ((Get-FileHash -Algorithm SHA256 -LiteralPath $File).Hash -ne $Hash) {
            throw "The checksum of $Url is wrong. Nothing was installed. If a new version is being published right now, try again in a moment."
        }
    }

    if (-not $BaseUrl) { throw 'This is only the template; scripts/publish.sh creates the real one.' }
    $user = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
    if (-not $user.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
        throw 'This needs a PowerShell that runs as administrator. Right-click the Start button and choose "Terminal (Admin)".'
    }
    $processor = $env:PROCESSOR_ARCHITECTURE
    if (Test-Path Env:PROCESSOR_ARCHITEW6432) { $processor = $env:PROCESSOR_ARCHITEW6432 } # in a 32-bit PowerShell
    switch ($processor) {
        'AMD64' { $arch = 'amd64' }
        'ARM64' { $arch = 'arm64' }
        default { throw "The processor type $processor is not supported, only AMD64 and ARM64." }
    }

    $programFiles = $env:ProgramFiles
    if (Test-Path Env:ProgramW6432) { $programFiles = $env:ProgramW6432 }
    $dir = Join-Path $programFiles 'vlan'
    $config = Join-Path $dir 'config\node.json'
    $registered = Test-Path -LiteralPath 'HKLM:\SYSTEM\CurrentControlSet\Services\vlan'
    $installed = Test-Path -LiteralPath $config
    if ($Join -eq 'restore-node') {
        if (-not $installed) { throw "Missing $config" }
        $Join = ''
    } elseif ($registered -and -not $installed) {
        throw "Missing $config"
    } elseif ($installed -and -not $registered) {
        throw "Found a saved configuration. To restore it, run: & ([scriptblock]::Create((irm $BaseUrl/install.ps1))) restore-node"
    }
    if ($installed) {
        if ($Join) { Write-Host 'This machine is set up already and keeps its configuration; the argument is not used.' }
    } else {
        if (-not $Join) { $Join = $DefaultJoin }
        if (-not $Join) {
            throw "vlan is not set up on this machine, and nothing was changed. To set it up, add the key and the address of your server:`n`n  & ([scriptblock]::Create((irm $BaseUrl/install.ps1))) SERVER-KEY@ADDRESS`n"
        }
        if ($Join -notmatch '^[A-Za-z0-9+/]{43}=@[\[\]A-Za-z0-9.:_-]+$') {
            throw 'The argument must have the form SERVER-KEY@ADDRESS.'
        }
    }

    $temp = Join-Path ([IO.Path]::GetTempPath()) ('vlan-install-' + [Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $temp | Out-Null
    try {
        # It will hold a private key, so only administrators and the system may look into it.
        & "$env:SystemRoot\System32\icacls.exe" $temp /inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' /grant:r '*S-1-5-32-544:(OI)(CI)F' | Out-Null
        if ($LASTEXITCODE -ne 0) { throw 'Cannot protect the directory for temporary files.' }

        Write-Host "Downloading vlan from $BaseUrl"
        $sums = Join-Path $temp 'SHA256SUMS'
        Get-File "$BaseUrl/SHA256SUMS" $sums $SumsTime
        $hashes = @{}
        foreach ($line in Get-Content -LiteralPath $sums) {
            $fields = $line -split '\s+'
            if ($fields.Count -eq 2) { $hashes[$fields[1]] = $fields[0] }
        }
        # vlan-ui is the graphical front end.
        foreach ($program in 'vlan', 'vlan-ui') {
            $name = "$program-windows-$arch.exe"
            if (-not $hashes.ContainsKey($name)) { throw "SHA256SUMS has no entry for $name. Nothing was installed." }
            Get-Checked "$BaseUrl/$name" (Join-Path $temp "$program.exe") $hashes[$name]
        }
        $vlan = Join-Path $temp 'vlan.exe'

        $library = Join-Path $temp 'wintun.dll'
        $present = Join-Path $dir 'wintun.dll'
        if (Test-Path -LiteralPath $present) {
            Copy-Item -LiteralPath $present -Destination $library
        } else {
            Write-Host "Downloading $WintunUrl"
            $zip = Join-Path $temp 'wintun.zip'
            Get-Checked $WintunUrl $zip $WintunHash
            $unpacked = Join-Path $temp 'wintun'
            Expand-Archive -LiteralPath $zip -DestinationPath $unpacked
            $found = @(Get-ChildItem -LiteralPath $unpacked -Recurse -Filter 'wintun.dll' | Where-Object { $_.Directory.Name -eq $arch })
            if ($found.Count -ne 1) { throw "There is no wintun.dll for $arch in $WintunUrl. Nothing was installed." }
            Copy-Item -LiteralPath $found[0].FullName -Destination $library
        }

        & $vlan version
        if ($LASTEXITCODE -ne 0) { throw 'The program does not run. Nothing was installed.' }
        if ($installed) {
            Write-Host 'Updating the node.'
        } else {
            Push-Location -LiteralPath $temp
            try { & $vlan init node $Join | Out-Null } finally { Pop-Location }
            if ($LASTEXITCODE -ne 0) { throw 'Cannot create the configuration. Nothing was installed.' }
            $config = Join-Path $temp 'node.json'
            Write-Host 'Installing the node. A new device waits about 15 seconds for the server.'
        }
        # This ends with the command that lets a new device in on the VPS.
        & $vlan service install node -config $config
        if ($LASTEXITCODE -ne 0) { throw 'The installation failed; the message above says why.' }
        Write-Host "`nThe commands vlan and vlan-ui work in new terminals."
    } finally {
        Remove-Item -LiteralPath $temp -Recurse -Force -ErrorAction SilentlyContinue
    }
} $Join

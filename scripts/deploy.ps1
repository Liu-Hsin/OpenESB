<#
.SYNOPSIS
    Build, start, stop and inspect the three OpenESB processes.

.DESCRIPTION
    Manages esb-proxy (:8080), esb-admin (127.0.0.1:8081) and esb-web (:8082).
    All secrets are read from environment variables; nothing is hardcoded.
    Processes are tracked by PID files with a process start-time signature,
    so -Stop only terminates instances launched by this script.

.EXAMPLE
    .\scripts\deploy.ps1                 # build if missing, then start all
.EXAMPLE
    .\scripts\deploy.ps1 -Build          # force rebuild, then start all
.EXAMPLE
    .\scripts\deploy.ps1 -Status         # show process status
.EXAMPLE
    .\scripts\deploy.ps1 -Stop           # stop only script-managed instances
#>
[CmdletBinding(DefaultParameterSetName = 'Start')]
param(
    [Parameter(ParameterSetName = 'Start')]
    [switch]$Build,

    [Parameter(ParameterSetName = 'Start')]
    [switch]$NoBuild,

    [Parameter(ParameterSetName = 'Stop')]
    [switch]$Stop,

    [Parameter(ParameterSetName = 'Status')]
    [switch]$Status,

    [int]$HealthTimeoutSec = 30
)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$Root = (Resolve-Path (Join-Path $PSScriptRoot '..')).Path
$BinDir = Join-Path $Root 'bin'
$DataDir = Join-Path $Root 'data'
$LogDir = Join-Path $Root 'logs'
$RunDir = Join-Path $Root 'run'
$WebDist = Join-Path $Root 'web\dist'

$Services = @(
    @{ Name = 'esb-proxy'; Exe = 'esb-proxy.exe'; Cmd = './cmd/esb-proxy'; Port = 8080; Health = '/healthz' },
    @{ Name = 'esb-admin'; Exe = 'esb-admin.exe'; Cmd = './cmd/esb-admin'; Port = 8081; Health = '/healthz'; DegradedOK = $true },
    @{ Name = 'esb-web';   Exe = 'esb-web.exe';   Cmd = './cmd/esb-web';   Port = 8082; Health = '/' }
)

function Write-Step([string]$Message) {
    Write-Host "[deploy] $Message" -ForegroundColor Cyan
}

function Write-Ok([string]$Message) {
    Write-Host "[deploy] $Message" -ForegroundColor Green
}

function Write-WarnLine([string]$Message) {
    Write-Host "[deploy] WARN: $Message" -ForegroundColor Yellow
}

function Fail([string]$Message) {
    Write-Host "[deploy] ERROR: $Message" -ForegroundColor Red
    exit 1
}

function Get-PidFile([string]$Name) {
    return Join-Path $RunDir "$Name.pid"
}

function Get-AddrFor([string]$Name) {
    switch ($Name) {
        'esb-proxy' { return "$env:ESB_PROXY_ADDR" }
        'esb-admin' { return "$env:ESB_ADMIN_ADDR" }
        'esb-web'   { return "$env:ESB_WEB_ADDR" }
    }
    return ''
}

function Get-PortFromAddr([string]$Addr, [int]$Default) {
    if ($Addr -match ':(\d+)$') { return [int]$Matches[1] }
    return $Default
}

function Get-ServiceByName([string]$Name) {
    return ($Services | Where-Object { $_.Name -eq $Name } | Select-Object -First 1)
}

function Test-ManagedProcess([string]$Name) {
    $File = Get-PidFile $Name
    if (-not (Test-Path -LiteralPath $File)) { return $null }
    $Raw = (Get-Content -LiteralPath $File -Raw).Trim()
    $Parts = $Raw -split '\|', 2
    if ($Parts.Count -ne 2) { return $null }
    $Id = 0
    if (-not [int]::TryParse($Parts[0], [ref]$Id)) { return $null }
    $Proc = Get-Process -Id $Id -ErrorAction SilentlyContinue
    if ($null -eq $Proc) { return $null }
    if ($Proc.StartTime.Ticks.ToString() -ne $Parts[1]) { return $null }
    return $Proc
}

function Set-Defaults {
    if (-not $env:ESB_SQLITE_PATH)   { $env:ESB_SQLITE_PATH = './data/esb_config.db' }
    if (-not $env:ESB_PROXY_ADDR)    { $env:ESB_PROXY_ADDR = ':8080' }
    if (-not $env:ESB_ADMIN_ADDR)    { $env:ESB_ADMIN_ADDR = '127.0.0.1:8081' }
    if (-not $env:ESB_WEB_ADDR)      { $env:ESB_WEB_ADDR = ':8082' }
    if (-not $env:ESB_PROXY_URL)     { $env:ESB_PROXY_URL = 'http://127.0.0.1:8080' }
    if (-not $env:ESB_ADMIN_UPSTREAM) { $env:ESB_ADMIN_UPSTREAM = 'http://127.0.0.1:8081' }
    if (-not $env:ESB_WEB_DIR)       { $env:ESB_WEB_DIR = './web/dist' }
    if (-not $env:ESB_TRUSTED_PROXIES) { $env:ESB_TRUSTED_PROXIES = '127.0.0.1,::1' }
}

function Assert-Environment {
    $Username = $env:ESB_ADMIN_USERNAME
    $Password = $env:ESB_ADMIN_PASSWORD
    if (($Username -and -not $Password) -or ($Password -and -not $Username)) {
        Fail 'ESB_ADMIN_USERNAME and ESB_ADMIN_PASSWORD must be set together'
    }
    if (-not $env:ESB_INTERNAL_TOKEN) {
        Write-WarnLine 'ESB_INTERNAL_TOKEN is empty; admin-to-proxy retry authentication is disabled'
    }
    if (-not $env:ESB_CREDENTIAL_KEY) {
        Write-WarnLine 'ESB_CREDENTIAL_KEY is empty; saving downstream credentials is disabled'
    }
    if (-not $env:ESB_MYSQL_DSN) {
        $AllowNoAudit = "$env:ESB_ALLOW_NO_AUDIT"
        if ($AllowNoAudit.Trim() -eq 'true') {
            Write-WarnLine 'ESB_MYSQL_DSN is empty with ESB_ALLOW_NO_AUDIT=true; full auditing and request_id idempotency protection are DISABLED (degraded mode)'
        } else {
            Fail 'ESB_MYSQL_DSN is required (esb-proxy fails closed without audit persistence); set ESB_MYSQL_DSN or ESB_ALLOW_NO_AUDIT=true for explicit degradation'
        }
    }
}

function Invoke-Build([bool]$Force) {
    $GoMissing = $Force
    if (-not $GoMissing) {
        foreach ($Svc in $Services) {
            if (-not (Test-Path -LiteralPath (Join-Path $BinDir $Svc.Exe))) { $GoMissing = $true }
        }
    }
    if ($GoMissing) {
        New-Item -ItemType Directory -Force -Path $BinDir | Out-Null
        Push-Location $Root
        try {
            foreach ($Svc in $Services) {
                $Out = Join-Path $BinDir $Svc.Exe
                if ($Force -or -not (Test-Path -LiteralPath $Out)) {
                    Write-Step "building $($Svc.Name) -> $Out"
                    & go build -o $Out $Svc.Cmd
                    if ($LASTEXITCODE -ne 0) { Fail "go build failed for $($Svc.Name)" }
                }
            }
        } finally {
            Pop-Location
        }
    }

    if ($Force -or -not (Test-Path -LiteralPath (Join-Path $WebDist 'index.html'))) {
        $WebDir = Join-Path $Root 'web'
        Push-Location $WebDir
        try {
            if (-not (Test-Path -LiteralPath (Join-Path $WebDir 'node_modules'))) {
                Write-Step 'npm ci'
                & npm ci
                if ($LASTEXITCODE -ne 0) { Fail 'npm ci failed' }
            }
            Write-Step 'npm run build'
            & npm run build
            if ($LASTEXITCODE -ne 0) { Fail 'npm run build failed' }
        } finally {
            Pop-Location
        }
    }
}

function Stop-Services([string[]]$OnlyNames) {
    $Order = @('esb-web', 'esb-admin', 'esb-proxy')
    foreach ($Name in $Order) {
        if ($OnlyNames -and ($OnlyNames -notcontains $Name)) { continue }
        $Proc = Test-ManagedProcess $Name
        $File = Get-PidFile $Name
        if ($null -ne $Proc) {
            try {
                Stop-Process -Id $Proc.Id -Force -ErrorAction Stop
                Write-Ok "stopped $Name (PID $($Proc.Id))"
            } catch {
                Write-WarnLine "failed to stop $Name (PID $($Proc.Id)): $_"
            }
        } else {
            Write-WarnLine "$Name is not running (or PID file is stale)"
        }
        if (Test-Path -LiteralPath $File) { Remove-Item -LiteralPath $File -Force }
    }
}

function Start-Services {
    New-Item -ItemType Directory -Force -Path $DataDir, $LogDir, $RunDir | Out-Null
    $Started = @()
    foreach ($Svc in $Services) {
        $Existing = Test-ManagedProcess $Svc.Name
        if ($null -ne $Existing) {
            Write-WarnLine "$($Svc.Name) already running (PID $($Existing.Id)); skipping"
            continue
        }
        $Exe = Join-Path $BinDir $Svc.Exe
        if (-not (Test-Path -LiteralPath $Exe)) { Fail "missing $Exe; run with -Build" }
        $Previous = Get-PidFile $Svc.Name
        if (Test-Path -LiteralPath $Previous) { Remove-Item -LiteralPath $Previous -Force }

        $OutLog = Join-Path $LogDir "$($Svc.Name).out.log"
        $ErrLog = Join-Path $LogDir "$($Svc.Name).err.log"
        $Proc = Start-Process -FilePath $Exe -WorkingDirectory $Root `
            -RedirectStandardOutput $OutLog -RedirectStandardError $ErrLog `
            -WindowStyle Hidden -PassThru
        $Stamp = (Get-Process -Id $Proc.Id).StartTime.Ticks.ToString()
        Set-Content -LiteralPath (Get-PidFile $Svc.Name) -Value "$($Proc.Id)|$Stamp" -Encoding Ascii
        Write-Ok "started $($Svc.Name) (PID $($Proc.Id))"
        $Started += $Svc.Name
    }
    return $Started
}

function Wait-Healthy {
    $Deadline = (Get-Date).AddSeconds($HealthTimeoutSec)
    $Pending = @{}
    foreach ($Svc in $Services) { $Pending[$Svc.Name] = $false }
    while ((Get-Date) -lt $Deadline) {
        foreach ($Name in @($Pending.Keys)) {
            if ($Pending[$Name]) { continue }
            $Svc = Get-ServiceByName $Name
            $Port = Get-PortFromAddr (Get-AddrFor $Name) $Svc.Port
            $Url = "http://127.0.0.1:$Port$($Svc.Health)"
            try {
                $Resp = Invoke-WebRequest -Uri $Url -UseBasicParsing -TimeoutSec 2 -ErrorAction Stop
                if ($Resp.StatusCode -eq 200) {
                    $Pending[$Name] = $true
                    Write-Ok "$Name healthy at $Url"
                } elseif ($Svc.DegradedOK -and $Resp.StatusCode -eq 503) {
                    $Pending[$Name] = $true
                    Write-WarnLine "$Name is listening but /healthz reports a degraded dependency (MySQL)"
                }
            } catch {
                $Code = 0
                if ($_.Exception.Response) {
                    try { $Code = [int]$_.Exception.Response.StatusCode } catch { $Code = 0 }
                }
                if ($Svc.DegradedOK -and $Code -eq 503) {
                    $Pending[$Name] = $true
                    Write-WarnLine "$Name is listening but /healthz reports a degraded dependency (MySQL)"
                }
            }
        }
        $Unhealthy = @($Pending.Values | Where-Object { -not $_ })
        if ($Unhealthy.Count -eq 0) { return $true }
        Start-Sleep -Milliseconds 800
    }
    foreach ($Name in @($Pending.Keys)) {
        if (-not $Pending[$Name]) {
            Write-WarnLine "$Name did not become healthy within ${HealthTimeoutSec}s"
        }
    }
    return $false
}

function Show-ErrLogs {
    foreach ($Svc in $Services) {
        $ErrLog = Join-Path $LogDir "$($Svc.Name).err.log"
        if ((Test-Path -LiteralPath $ErrLog) -and ((Get-Item -LiteralPath $ErrLog).Length -gt 0)) {
            Write-Host "[deploy] --- $($Svc.Name) stderr ---" -ForegroundColor Red
            Get-Content -LiteralPath $ErrLog -Tail 20
        }
    }
}

function Show-Status {
    $Rows = foreach ($Svc in $Services) {
        $Proc = Test-ManagedProcess $Svc.Name
        [pscustomobject]@{
            Service = $Svc.Name
            Port    = (Get-PortFromAddr (Get-AddrFor $Svc.Name) $Svc.Port)
            PID     = $(if ($null -ne $Proc) { $Proc.Id } else { '-' })
            State   = $(if ($null -ne $Proc) { 'running' } else { 'stopped' })
        }
    }
    $Rows | Format-Table -AutoSize
}

if ($Status) {
    Show-Status
    exit 0
}

if ($Stop) {
    Set-Defaults
    Stop-Services $null
    exit 0
}

Assert-Environment
Set-Defaults
if (-not $NoBuild) {
    Invoke-Build $Build
}
$Started = Start-Services
if (-not (Wait-Healthy)) {
    Show-ErrLogs
    if ($Started.Count -gt 0) {
        Write-Step 'rolling back processes started by this run'
        Stop-Services $Started
    }
    Fail 'startup failed health checks'
}
Show-Status
$WebPort = Get-PortFromAddr $env:ESB_WEB_ADDR 8082
$ProxyPort = Get-PortFromAddr $env:ESB_PROXY_ADDR 8080
Write-Ok "Management UI : http://localhost:$WebPort/"
Write-Ok "Forwarding API: http://localhost:$ProxyPort/Esb/Service/{system_code}"

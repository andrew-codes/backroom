<#
.SYNOPSIS
Runs the GitHub Actions runner for exactly one job from a JIT config.

.DESCRIPTION
A JIT config is a single-use, job-scoped registration blob returned by
POST /repos/{owner}/{repo}/actions/runners/generate-jitconfig. The runner
registers itself, runs one job and removes itself, so no long-lived token ever
lives on the VM.

Provide the config through the BACKROOM_JITCONFIG environment variable or
-JitConfigFile. It is never accepted as a plain parameter so it does not end up
in shell history.

.EXAMPLE
$env:BACKROOM_JITCONFIG = '<encoded_jit_config>'
.\Start-BackroomRunner.ps1
#>
[CmdletBinding()]
param(
    [string]$JitConfigFile,
    [string]$InstallDir = 'C:\actions-runner'
)

$ErrorActionPreference = 'Stop'

$jitConfig = $env:BACKROOM_JITCONFIG
if ($JitConfigFile) {
    $jitConfig = (Get-Content -Path $JitConfigFile -Raw).Trim()
}
if (-not $jitConfig) {
    throw 'No JIT config. Set BACKROOM_JITCONFIG or pass -JitConfigFile.'
}

$runCmd = Join-Path $InstallDir 'run.cmd'
if (-not (Test-Path $runCmd)) {
    throw "Runner not found at $runCmd."
}

# Documented invocation: run.cmd --jitconfig <encoded_jit_config>. The value is
# visible in this VM's process list while the job runs, which is acceptable
# because the config is single-use, job-scoped and the VM is disposable.
Remove-Item Env:\BACKROOM_JITCONFIG -ErrorAction SilentlyContinue
& $runCmd --jitconfig $jitConfig
exit $LASTEXITCODE

# Measures Mercury's resource budget on Windows: time to first /healthz and idle working set.
# Usage: .\bench\measure.ps1 -Bin .\bin\mercury.exe
param(
  [string]$Bin = ".\bin\mercury.exe",
  [int]$MaxStartMs = 1000,
  [int]$MaxIdleMb = 40
)

$data = Join-Path $env:TEMP ("mercury-bench-" + [guid]::NewGuid())
$port = 18080
$sw = [Diagnostics.Stopwatch]::StartNew()
$proc = Start-Process -FilePath $Bin -ArgumentList "-data `"$data`" -addr 127.0.0.1:$port -log-level warn" -PassThru -WindowStyle Hidden
try {
  while ($true) {
    try { Invoke-WebRequest -UseBasicParsing "http://127.0.0.1:$port/healthz" -TimeoutSec 1 | Out-Null; break } catch { Start-Sleep -Milliseconds 10 }
    if ($sw.ElapsedMilliseconds -gt 10000) { throw "server did not start" }
  }
  $startMs = $sw.ElapsedMilliseconds
  Start-Sleep -Seconds 5
  $proc.Refresh()
  $wsMb = [math]::Round($proc.WorkingSet64 / 1MB, 1)
  "cold start: $startMs ms (budget $MaxStartMs ms)"
  "idle working set: $wsMb MB (budget $MaxIdleMb MB)"
  "binary: {0:N1} MB" -f ((Get-Item $Bin).Length / 1MB)
  if ($startMs -gt $MaxStartMs -or $wsMb -gt $MaxIdleMb) { "FAIL: over budget"; exit 1 }
} finally {
  Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue
  Remove-Item -Recurse -Force $data -ErrorAction SilentlyContinue
}

# Preuve "0 erreur pendant un déploiement" (Windows PowerShell)
# 1. Lancer ce script   2. Pousser un tag (git push origin vX.Y.Z)   3. Attendre la fin du pipeline   4. Ctrl+C
# Le journal est écrit dans preuve-AAAAMMJJ-HHMMSS.log
param([string]$Url = "https://quelpoke.copy-paste.pro/romain/")

$log = "preuve-$(Get-Date -Format yyyyMMdd-HHmmss).log"
$tmp = New-TemporaryFile
$total = 0; $errors = 0; $versions = [ordered]@{}
Write-Host "Surveillance de $Url (1 requête/s). Ctrl+C pour arrêter." -ForegroundColor Cyan
try {
  while ($true) {
    $code = curl.exe -s -m 2 -o $tmp.FullName -w "%{http_code}" $Url
    $ver = "?"
    $m = Select-String -Path $tmp.FullName -Pattern '<title>.*\((.+)\)</title>' -List
    if ($m) { $ver = $m.Matches[0].Groups[1].Value }
    $line = "{0} {1} {2}" -f (Get-Date -Format "HH:mm:ss.fff"), $code, $ver
    Add-Content -Path $log -Value $line
    $total++
    if ($code -ne "200") { $errors++; Write-Host $line -ForegroundColor Red } else { Write-Host $line }
    if (-not $versions.Contains($ver)) { $versions[$ver] = $line }
    Start-Sleep -Seconds 1
  }
}
finally {
  Remove-Item $tmp -ErrorAction SilentlyContinue
  $summary = @(
    "",
    "===== RÉSUMÉ =====",
    "Requêtes : $total",
    "Erreurs (code != 200) : $errors",
    "Versions vues (1re apparition) :"
  ) + ($versions.Values | ForEach-Object { "  $_" })
  $summary | Add-Content -Path $log
  $summary | ForEach-Object { Write-Host $_ -ForegroundColor $(if ($errors -eq 0) { "Green" } else { "Red" }) }
  Write-Host "Journal : $log"
}

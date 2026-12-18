#!/usr/bin/env bash
# Preuve "0 erreur pendant un déploiement" (Linux / Cloud Shell / VM)
# 1. ./preuve-zero-erreur.sh   2. git push origin vX.Y.Z   3. fin du pipeline   4. Ctrl+C
URL="${1:-https://quelpoke.copy-paste.pro/romain/}"
LOG="preuve-$(date +%Y%m%d-%H%M%S).log"
TMP=$(mktemp)
summary() {
  {
    echo; echo "===== RÉSUMÉ ====="
    echo "Requêtes : $(grep -c . "$LOG")"
    echo "Erreurs (code != 200) : $(awk '$2 != "200"' "$LOG" | wc -l)"
    echo "Versions vues (1re apparition) :"; awk '!seen[$3]++ {print "  " $0}' "$LOG"
  } | tee -a "$LOG.resume"
  rm -f "$TMP"; exit 0
}
trap summary INT TERM
echo "Surveillance de $URL (1 requête/s). Ctrl+C pour arrêter."
while :; do
  code=$(curl -s -m 2 -o "$TMP" -w '%{http_code}' "$URL")
  ver=$(sed -n 's/.*<title>.*(\(.*\))<\/title>.*/\1/p' "$TMP" | head -1)
  echo "$(date +%H:%M:%S.%3N) $code ${ver:-?}" | tee -a "$LOG"
  sleep 1
done

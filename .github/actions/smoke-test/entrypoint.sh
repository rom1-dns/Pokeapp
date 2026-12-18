#!/bin/sh
# Smoke test : la page répond en 200, sert la version attendue, et les sondes sont OK.
# Usage : entrypoint.sh <url> <version attendue> [timeout en s]
set -u
URL="$1"; WANT="$2"; TIMEOUT="${3:-120}"
case "$URL" in */) ;; *) URL="$URL/" ;; esac
END=$(( $(date +%s) + TIMEOUT ))
try=0
echo "Smoke test de $URL (version attendue : $WANT, délai max ${TIMEOUT}s)"

# 1. Attendre que la Gateway serve la nouvelle version (elle bascule en quelques secondes)
while :; do
  try=$((try + 1))
  got=$(curl -fsS -m 5 "${URL}version" 2>/dev/null | sed -n 's/.*"version":"\([^"]*\)".*/\1/p')
  [ "$got" = "$WANT" ] && break
  if [ "$(date +%s)" -ge "$END" ]; then
    echo "::error::Échec : ${URL}version renvoie '${got:-rien}' au lieu de '$WANT' après ${TIMEOUT}s"
    exit 1
  fi
  echo "  essai $try : version '${got:-pas de réponse}', on réessaie dans 3 s"
  sleep 3
done
echo "OK version : $got"

# 2. La page principale répond en 200 et affiche la version dans le titre
body=$(mktemp)
code=$(curl -sS -m 10 -o "$body" -w '%{http_code}' "$URL")
if [ "$code" != "200" ]; then
  echo "::error::Échec : la page répond $code"; exit 1
fi
if ! grep -q "<title>.*($WANT)</title>" "$body"; then
  echo "::error::Échec : la version $WANT n'apparaît pas dans le titre de la page"; exit 1
fi
echo "OK page : HTTP 200, titre contient ($WANT), $(wc -c < "$body") octets"

# 3. Les sondes répondent aussi à travers la Gateway
for p in healthz readyz; do
  c=$(curl -sS -m 5 -o /dev/null -w '%{http_code}' "$URL$p")
  [ "$c" = "200" ] || { echo "::error::Échec : /$p répond $c"; exit 1; }
  echo "OK /$p"
done

# 4. L'API de sauvegarde répond (code inconnu = 404 attendu, pas 5xx)
c=$(curl -sS -m 5 -o /dev/null -w '%{http_code}' "${URL}save?code=SMOKETST")
case "$c" in 5*) echo "::error::Échec : /save répond $c"; exit 1 ;; esac
echo "OK /save ($c)"

[ -n "${GITHUB_STEP_SUMMARY:-}" ] && echo "✅ Smoke test OK : $URL sert $WANT" >> "$GITHUB_STEP_SUMMARY"
echo "Smoke test réussi"

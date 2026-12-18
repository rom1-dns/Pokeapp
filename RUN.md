# quelpoke : prêt pour la prod (TP « Run »)

## Ce que fait chaque critère

| # | Exigence | Où c'est fait |
|---|----------|---------------|
| 1 | Image taguée par le commit, fini `:latest` | `deploy.yaml` : tag = `$GITHUB_SHA`. Le chart **refuse** un tag vide ou `latest`. |
| 2 | Version visible | Variable `VERSION` (tag git, sinon SHA court) → titre de la page + `…/romain/version`. |
| 3 | Probes readiness + liveness | `/readyz` (prêt + disque inscriptible, 503 pendant l'arrêt), `/healthz` (liveness + startup). |
| 4 | 0 erreur pendant un déploiement | `maxSurge 1 / maxUnavailable 0`, `minReadySeconds 10`, nouveau pod sur le même nœud (disque RWO), arrêt propre de l'appli (drain 20 s puis `Shutdown`). Preuve : `scripts/preuve-zero-erreur.ps1`. |
| 5 | Rollback < 1 min | `helm rollback` (terminal ou workflow **Rollback quelpoke**) ou redéploiement de l'image d'un ancien commit. |
| 6 | Smoke test à la fin du CD | Action Docker maison `.github/actions/smoke-test`. Si elle échoue : pipeline rouge **et** rollback automatique. |
| Bonus | Smoke test en action Docker | `.github/actions/smoke-test` (Dockerfile + entrypoint.sh) |
| Bonus | Scanner épinglé par SHA | Trivy `aquasecurity/trivy-action@57a97c7e…` (v0.35.0) |
| Bonus | Plus petite image | Multi-stage → `FROM scratch`, binaire statique, non-root : **≈ 3,4 Mo** compressée (contre ~300 Mo avant). |

## Mise en place

1. Copier les fichiers du zip à la racine du dépôt (remplacer `main.go`, `Dockerfile`, `helm/`, `.github/`), puis :

```powershell
git add -A
git commit -m "Run : tag SHA, probes, zero downtime, smoke test, rollback, Kuma"
git push
git tag v4.9.0
git push origin v4.9.0
```

2. Ce premier déploiement remplace l'**ancienne** appli, qui ne savait pas s'arrêter proprement : quelques erreurs sont possibles **cette fois-ci seulement**. La preuve se fait donc sur le déploiement suivant (v4.9.1).

## 4. Prouver 0 erreur

Terminal 1 (laisser tourner) :
```powershell
powershell -ExecutionPolicy Bypass -File scripts\preuve-zero-erreur.ps1
```
Terminal 2 : faire un petit changement (même un commentaire), puis
```powershell
git commit -am "test zero downtime"; git push; git tag v4.9.1; git push origin v4.9.1
```
Quand le pipeline est vert, `Ctrl+C` dans le terminal 1 → résumé : nombre de requêtes, **erreurs : 0**, et le moment où la version passe de v4.9.0 à v4.9.1. Le fichier `preuve-….log` est la preuve.

Sous Linux / Cloud Shell : `./scripts/preuve-zero-erreur.sh` (même chose).

## 5. Rollback en moins d'1 minute, chronométré

**Façon 1 : Helm remet la révision précédente** (même image, même config, déjà présente sur le nœud)
```powershell
helm history quelpoke -n romain
Measure-Command { helm rollback quelpoke -n romain --wait } | Select-Object TotalSeconds
```

**Façon 2 : redéployer l'image d'un ancien commit**, sans rebuild, parce que chaque image est taguée par son SHA. Onglet **Actions → Rollback quelpoke → Run workflow**, champ « commit » = le SHA voulu (vide = version précédente). La durée s'affiche dans le résumé du job.

Ensuite, règle de la maison : la vraie correction passe **par un commit** (`git revert <sha>` + nouveau tag). Pas de `kubectl edit`.

## Mesurer : Uptime Kuma

Kuma est déployé automatiquement par le pipeline (`k8s/uptime-kuma.yaml` : Deployment + PVC + Service, image épinglée `2.5.11-slim`, requests 256Mi).

```powershell
kubectl -n romain port-forward svc/uptime-kuma 3001:3001
```
Ouvrir http://localhost:3001, créer le compte admin, puis :

1. **Mon appli** : type *HTTP(s)*, URL `https://quelpoke.copy-paste.pro/romain/`, intervalle 20 s.
2. **Un voisin** : même chose avec son chemin (ex. `https://quelpoke.copy-paste.pro/raph/`).
3. **Keyword** : type *HTTP(s) - Keyword*, URL `https://quelpoke.copy-paste.pro/romain/version`, mot-clé `"version":"v4.9.1"`. Il passe au rouge si une autre version est en ligne.
4. **Alerte téléphone** : installer l'appli **ntfy**, s'abonner à un sujet difficile à deviner (ex. `quelpoke-romain-7f3k9`). Dans Kuma : *Paramètres → Notifications → ntfy*, serveur `https://ntfy.sh`, même sujet, *Tester*. L'activer sur les moniteurs.
5. **Tuer le pod** :
   ```powershell
   kubectl -n romain delete pod -l app=uptime-kuma
   ```
   Relancer le port-forward : les moniteurs sont toujours là, car la base SQLite est sur le PVC.

## Réponses aux questions

**Les probes ne suffisent pas (indice).** Quand un pod s'arrête, Kubernetes envoie SIGTERM **en même temps** qu'il le retire des endpoints. La Gateway (load balancer Google) met plusieurs secondes à s'en rendre compte et continue d'envoyer des requêtes à un pod déjà mort : 502. Il faut donc aussi :
- que le pod continue de servir quelques secondes après SIGTERM (`DRAIN_SECONDS=20`), puis termine les requêtes en cours (`Shutdown`) ;
- démarrer le nouveau pod avant d'arrêter l'ancien (`maxUnavailable: 0`) et attendre qu'il soit stable (`minReadySeconds`).

**Que trouvez-vous dans vos logs ? Est-ce légal ?** (`kubectl logs -n romain deploy/quelpoke`)
On y voit le trafic : les boucles curl des camarades, Uptime Kuma, et surtout des **robots qui scannent** (`/.env`, `/wp-login.php`, `/.git/config`…) à la recherche de failles.
- **Scanner pour trouver des failles** : tenter d'accéder sans autorisation à un système est un délit en France (art. 323-1 du Code pénal), même sans réussir.
- **Garder ces logs** est légal, mais une adresse IP est une donnée personnelle (RGPD). Il faut un but précis (sécurité), une durée limitée (la CNIL recommande 6 mois à 1 an pour des logs de sécurité) et ne garder que le nécessaire. C'est pour ça que l'appli **tronque les IP** (`81.12.34.0`) et n'écrit **pas** la query string : elle contient les codes de synchronisation, qui sont des mots de passe.

**Pourquoi `sleep 1` et pas plus vite ?** Une seconde suffit pour voir une coupure, puisqu'un déploiement dure des dizaines de secondes. Plus vite, on charge pour rien une Gateway **partagée par toute la promo** (et payée sur les crédits du prof). On remplit les logs. On risque d'être limité ou bloqué comme un robot (rate limiting). Et on mesure alors un test de charge, pas la disponibilité.

## Limites connues

- 1 seul pod (disque RWO + salons SSE en mémoire). Pendant ~30 s de déploiement, l'ancien et le nouveau pod partagent le disque ; les écritures sont atomiques (fichier temporaire + rename).
- Si le nœud est plein, le nouveau pod (obligatoirement sur le même nœud) reste en attente : `helm --wait` échoue après 5 min, mais l'ancien pod continue de servir, donc pas de coupure.
- Si Trivy trouve une faille HIGH/CRITICAL corrigeable, le pipeline s'arrête avant le push. C'est voulu : reconstruire avec une image Go plus récente.

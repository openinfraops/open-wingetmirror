# intune-autopackager

Serveur Go pour automatiser la creation de packages applicatifs en amont d'Intune, avec base locale SQLite.

## Objectifs couverts

- Sources d'information applicatives multiples:
  - `store` (Microsoft Store)
  - `winget`
  - `vendor` (source editeur)
  - `remote` (URL distante custom)
  - `local` (source locale)
- Recuperation binaire + hash SHA256 pour packaging local.
- Trois modes de creation:
  - `custom-local`: package d'une appli custom depuis 0 (sources locales)
  - `custom-remote`: package custom avec binaire recupere depuis URL distante
  - `standard-provider`: package automatise depuis source referencee en base (fournisseur/winget/...)
- Base SQLite locale cataloguant:
  - nom d'application
  - fournisseur
  - differents packages/sources disponibles
- Authentification + RBAC:
  - utilisateurs locaux ou federes SAMLv2
  - roles `admin`, `it_packager`, `hash_validator`
  - sessions par token Bearer
- Classification applicative:
  - table de classifications
  - liaison n-n application <-> classification
- Execution:
  - mode CLI
  - mode serveur web
  - mode service Windows

## Architecture

- `cmd/autopackager/main.go`: entree CLI/Web/Service
- `internal/storage/sqlite.go`: schema SQLite + CRUD
- `internal/storage/auth.go`: utilisateurs, roles, sessions, validation hash
- `internal/storage/classification.go`: classifications applicatives
- `internal/sources/providers.go`: resolution de source (direct URL, winget, store)
- `internal/packager/engine.go`: download, hash SHA256, compilation package
- `internal/httpapi/server.go`: API HTTP
- `internal/appsvc/service.go`: integration service Windows

## Prerequis

- Go 1.22+ (ou version compatible locale)
- Windows recommande pour les workflows Intune
- Optionnel: `IntuneWinAppUtil.exe` pour produire un vrai `.intunewin`
- Optionnel: `winget` pour resolution auto des URLs via identifiant

## Installation

```powershell
go mod tidy
go build ./cmd/autopackager
```

Bootstrap admin initial (base vide):

```powershell
./autopackager.exe -mode web -bootstrap-admin-user admin -bootstrap-admin-pass "ChangeMe!123"
```

## CLI rapide

Creer une application dans le catalogue:

```powershell
./autopackager.exe -mode cli app add --name "7-Zip" --publisher "7-Zip.org"
```

Ajouter une source:

```powershell
./autopackager.exe -mode cli source add --app-id 1 --type winget --provider winget --identifier "7zip.7zip"
```

Build standard depuis fournisseur/source en base:

```powershell
./autopackager.exe -mode cli build --mode standard-provider --app "7-Zip" --publisher "7-Zip.org" --output .\build\out
```

Build custom depuis source locale:

```powershell
./autopackager.exe -mode cli build --mode custom-local --input-dir .\myapp --setup setup.exe --output .\build\out
```

Build custom depuis URL distante:

```powershell
./autopackager.exe -mode cli build --mode custom-remote --remote-url "https://example.org/installer.msi" --output .\build\out
```

Gestion users/roles en CLI:

```powershell
./autopackager.exe -mode cli user add --username admin2 --password "Passw0rd!" --admin --it --hash-validator
./autopackager.exe -mode cli user role --user-id 2 --role hash_validator --enable=true
./autopackager.exe -mode cli user add --username jdoe --display-name "John Doe" --source samlv2 --external-id "john.doe@contoso.com" --it
./autopackager.exe -mode cli user auth-source --user-id 2 --source samlv2 --external-id "aad:9f2f0d12-..."
```

Gestion classifications en CLI:

```powershell
./autopackager.exe -mode cli classification add --name "Navigateur" --description "Applications web"
./autopackager.exe -mode cli classification assign --app-id 1 --classification-id 1
```

## Mode web

```powershell
./autopackager.exe -mode web -addr :8080
```

Exposer une API source Winget REST sur un port dedie (compatible `winget source add -t Microsoft.Rest`):

```powershell
./autopackager.exe -mode web -addr :8080 -winget-addr :8090
```

Endpoints:

- `GET /health`
- `POST /auth/login`
- `POST /auth/logout`
- `GET /auth/me`
- `POST /auth/bootstrap-default` (cree `admin` si aucun user)
- `GET /admin/users` (admin)
- `POST /admin/users` (admin, support `auth_source=local|samlv2`)
- `POST /admin/users/auth-source` (admin, change la source d'auth d'un user)
- `POST /admin/users/roles` (admin, activation/desactivation role)
- `GET /admin/config/auth-sources` (admin, liste config locale/SAMLv2)
- `POST /admin/config/auth-sources` (admin, active/desactive et sauvegarde la config d'une source)
- `GET /apps`
- `POST /apps`
- `GET /apps/{id}/classifications`
- `POST /apps/{id}/classifications`
- `GET /classifications`
- `POST /classifications`
- `GET /catalog/search?q=7zip&limit=10` (recherche internet via winget)
- `POST /catalog/import/winget` (import en base depuis un id winget)
- `POST /winget/repo/sync` (synchronise un cache local de resultats Winget)
- `GET /winget/repo?q=chrome&limit=50` (liste le cache local Winget)
- `GET /winget/repo/{id}` (detail d'un package Winget en cache)
- `POST /sources`
- `POST /sources/{id}/validate-hash` (hash_validator)
- `POST /builds`
- `POST /deployments/plan`

Winget REST (base `/api/`) :

- `GET /api/information`
- `POST /api/manifestSearch`
- `GET /api/packageManifests`
- `GET /api/packageManifests/{id}`
- `GET /api/packages`
- `GET /api/packages/{id}`

Exemple login:

```json
{
  "source": "local",
  "username": "admin",
  "password": "ChangeMe!123"
}
```

Creation user SAMLv2 (API admin):

```json
POST /admin/users
{
  "username": "jdoe",
  "display_name": "John Doe",
  "auth_source": "samlv2",
  "external_id": "john.doe@contoso.com"
}
```

Mise a jour source d'auth d'un user (API admin):

```json
POST /admin/users/auth-source
{
  "user_id": 3,
  "auth_source": "samlv2",
  "external_id": "aad:9f2f0d12-..."
}
```

## IHM Web

- Accueil: `GET /`
- Admin: `GET /ui/admin`
- Configuration: `GET /ui/config`
- Packaging: `GET /ui/packaging`

Le token d'auth est stocke dans `sessionStorage` du navigateur (`ap_token`) pour eviter la reconnexion a chaque refresh de page.

## Identifiants par defaut (bootstrap)

Si la base ne contient aucun utilisateur, vous pouvez creer le premier compte admin via:

- bouton `Bootstrap default admin` dans `/ui/admin`
- ou endpoint `POST /auth/bootstrap-default`

Credentials crees:

- username: `admin`
- password: `Admin!2026`

Important: changer ce mot de passe apres le premier login.

Exemple activation role hash validator via interface admin:

```json
{
  "user_id": 3,
  "role": "hash_validator",
  "enabled": true
}
```

Exemple import depuis internet (winget):

```json
POST /catalog/import/winget
{
  "id": "Google.Chrome"
}
```

Exemple synchronisation d'un repo Winget local (cache):

```json
POST /winget/repo/sync
{
  "query": "chrome",
  "limit": 25
}
```

Exemple consultation du cache:

```text
GET /winget/repo?q=google&limit=20
GET /winget/repo/Google.Chrome
```

Exemple ajout de la source dans winget client:

```powershell
winget source add --name IntuneAutoRepo --arg http://localhost:8090/api/ --type Microsoft.Rest --accept-source-agreements
```

Note: `winget source add` demande des privileges administrateur. Sur un environnement de production, preferez une URL HTTPS pour la source REST.

Exemple `POST /builds`:

```json
{
  "mode": "standard-provider",
  "app_name": "7-Zip",
  "publisher": "7-Zip.org",
  "provider": "winget",
  "output_dir": "./build/out"
}
```

## Mode service Windows

Installer le service:

```powershell
./autopackager.exe -mode service -service-cmd install
```

Demarrer:

```powershell
./autopackager.exe -mode service -service-cmd start
```

Arreter:

```powershell
./autopackager.exe -mode service -service-cmd stop
```

Desinstaller:

```powershell
./autopackager.exe -mode service -service-cmd uninstall
```

## Notes importantes

- Si `IntuneWinAppUtil.exe` est configure et disponible, le moteur tente de produire un `.intunewin`.
- Sinon, fallback automatique en archive `.zip` + metadata JSON.
- Pour `store`, ce projet fournit un plan de deploiement; la re-empaquetage binaire Store n'est pas expose nativement.

## Prochaine etape

La partie push vers Intune (Graph API / Win32 app upload / assignment) peut etre ajoutee ensuite sur cette base, sans casser les modes de generation deja en place.

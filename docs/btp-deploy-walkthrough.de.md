# BTP-Deploy-Walkthrough (Schritt-für-Schritt, reproduzierbar)

> [!WARNING]
> Dieses Vorgehen wurde für einen Hochfrequenz Sub-Account in der BTP getestet.
> Dieser Text ist mehr ein Protokoll, was zum Deployment getan wurde und eher weniger eine kompakte Anleitung.
> Das Vorgehen ist **prinzipiell** übertragbar aber einzelne Werte können so nicht wiederverwendet werden.

Dieses Dokument protokolliert chronologisch, was beim ersten realen Deploy des MWE nach SAP BTP Cloud Foundry getan wurde — inklusive Klicks im Cockpit, ausgeführter Shell-Kommandos und getroffener Entscheidungen.
Ziel: Ein:e andere:r Entwickler:in kann den Ablauf auf einer ähnlichen Umgebung (Windows 11, neues BTP-Konto) eins-zu-eins nachvollziehen.

Die autoritative Checkliste liegt in [Issue #4](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/4).
Dieses Walkthrough ergänzt sie um reale URLs, tatsächlich beobachtete Cockpit-Labels und Abweichungen.

> [!NOTE]
> Dieses Walkthrough beschreibt gezielt den Deploy **mit** Approuter (`web/`). Der Approuter ist im
> Template zwar standardmäßig aktiv, aber optional — siehe README §"Do you need the approuter?".
> Ein Fork ohne Browser-Nutzer:innen lässt die approuter-spezifischen Schritte (u. a. die
> Redirect-URI-Konfiguration) weg und spricht den Backend-Host direkt an.

---

## Umgebung

- **Betriebssystem:** Windows 11 Pro (10.0.26200), deutsche Lokalisierung
- **Shell:** Git-Bash + Windows PowerShell 5.1
- **Vorhandene Tools vor dem Start:** `gh` 2.88.0
- **Zielkonto:** HF Dev Account (Global Account) → Subaccount `HF CloudFoundry`

---

## Phase 0 — Werkzeuge bereitstellen

### 0.1 Cloud Foundry CLI via winget installieren

Zuerst über `winget search` die korrekte Paket-ID ermittelt.
Wichtig, weil eine naive Vermutung (`CloudFoundry.CloudFoundryCLI`) **fehlschlägt**:

```powershell
winget search "cloud foundry" --accept-source-agreements
# Ergebnis:
# CloudFoundry.CLI.v7   7.7.11
# CloudFoundry.CLI.v8   8.7.11
```

Issue #4 fordert v8+, daher v8 installiert:

```powershell
winget install --id CloudFoundry.CLI.v8 `
  --accept-source-agreements --accept-package-agreements --disable-interactivity
```

Die Installation legt `cf` und `cf8` als CLI-Aliase an und aktualisiert die System-PATH-Variable.

### 0.2 Go 1.27 via winget installieren

```powershell
winget search --id GoLang.Go
# Ergebnis: Go Programming Language 1.27

winget install --id GoLang.Go `
  --accept-source-agreements --accept-package-agreements --disable-interactivity
```

Das Repo pinnt in `go.mod` auf `go 1.27`, und 1.27 erfüllt das.

### 0.3 Fallstrick: PATH in bestehenden Shells

winget schreibt neue Einträge in die System- und User-PATH-Variable.
**Bereits geöffnete Terminals sehen diese Änderung nicht.**
Konsequenz: Nach der Installation das Terminal schließen und neu öffnen, sonst:

```
bash: cf: command not found
```

Verifikation in einem frischen PowerShell-Fenster:

```powershell
cf --version   # cf.exe version 8.7.11+b1b4068ff.2024-07-09
go version     # go version go1.27 windows/amd64
```

---

## Phase 1 — BTP-Cockpit öffnen und Region ermitteln

Ziel dieser Phase: Die Region-Kennung (`eu10`, `us10`, …) herausfinden, die später in `cf api` und `vars.yml` fließt.

### 1.1 Generischen Cockpit-Einstieg ansteuern

Im Browser (hier: Playwright-gesteuertes Chromium):

```
https://account.hana.ondemand.com/
```

Diese URL leitet auf den regionalen Cockpit weiter.
In unserem Fall lautet das Ziel:

```
https://emea.cockpit.btp.cloud.sap/cockpit
```

> **Abweichung zu Issue #4, Sektion 0.**
> Der Hinweis dort — _"Verify at: `https://cockpit.<region>.hana.ondemand.com/`"_ — ist veraltet.
> Die aktuelle EMEA-Cockpit-URL ist `https://emea.cockpit.btp.cloud.sap/cockpit`.
> Der generische Einstieg `https://account.hana.ondemand.com/` funktioniert weiterhin und leitet korrekt weiter.

### 1.2 SSO-Login

Der Cockpit zeigte einen Anmelden-Button; nach Klick lief die SAP-ID-Service- bzw. IdP-Authentifizierung durch.
Für dieses Protokoll wurde der Login vom Menschen durchgeführt, nicht durch den Browser-Automaten.

Nach erfolgreichem Login: angemeldet als `<Vorname Nachname> (<email>)`.

### 1.3 Global Account wählen

Der Cockpit fragte: _"Wählen Sie Ihr globales Konto"_.
Zur Auswahl standen:

| Global Account                         | Subdomain                                 |
| -------------------------------------- | ----------------------------------------- |
| **HF Dev Account**                     | `hochfrequenzunternehmensberatunggmbh`    |
| Hochfrequenz Unternehmensberatung GmbH | `hochfrequenzunternehmensberatunggmbh-02` |

**Entscheidung:** `HF Dev Account`, weil das MWE explizit ein Entwicklungs- bzw. Experimentier-Artefakt ist.
Klick auf die Kachel, dann Klick auf **Weiter**.

Ergebnis-URL:

```
https://emea.cockpit.btp.cloud.sap/cockpit#/globalaccount/CA10691993TID000000000740400366/accountModel…
```

### 1.4 Subaccounts sichten

Im HF Dev Account existieren **zwei** Subaccounts:

| Subaccount                             | Provider  | Region (Cockpit-Anzeige) | Umgebung                                  |
| -------------------------------------- | --------- | ------------------------ | ----------------------------------------- |
| **HF CloudFoundry**                    | AWS       | Europe (Frankfurt) – AWS | Umgebungsübergreifend (Cloud Foundry)     |
| Hochfrequenz Unternehmensberatung GmbH | SAP (Neo) | Europe (Rot)             | **Neo** — wird zum 31.12.2028 eingestellt |

**Entscheidung:** `HF CloudFoundry`.
Der Neo-Subaccount scheidet aus: das MWE zielt explizit auf Cloud Foundry, und Neo befindet sich bereits in der Auslaufphase.

### 1.5 API-Endpunkt ablesen → Region

Klick auf die Kachel **HF CloudFoundry** öffnet die Subaccount-Übersicht.
Dort steht im Block **Cloud Foundry**:

```
API Endpoint:  https://api.cf.eu10.hana.ondemand.com
```

Daraus direkt abgelesen:

- **Region-Slug:** `eu10`
- **cfapps-Domain:** `cfapps.eu10.hana.ondemand.com`

Diese beiden Werte fließen in die folgenden Schritte der Issue-#4-Checkliste ein:

| Datei / Kommando                                   | Wert                            |
| -------------------------------------------------- | ------------------------------- |
| `cf api https://api.cf.<region>.hana.ondemand.com` | `eu10`                          |
| `vars.yml` → Feld `domain:`                        | `cfapps.eu10.hana.ondemand.com` |

---

## Phase 2 — Cockpit-Verifikationen (Issue #4, Sektion 0)

### 2.1 Subaccount-Übersicht sichten

Im Subaccount `HF CloudFoundry` wurden auf der Übersichtsseite folgende Kernwerte abgelesen:

| Feld             | Wert                                    |
| ---------------- | --------------------------------------- |
| Subdomain        | `hf-cf`                                 |
| Region           | Europe (Frankfurt) – AWS                |
| CF API Endpoint  | `https://api.cf.eu10.hana.ondemand.com` |
| Org Name         | `HF Dev Account_hf-cf`                  |
| Org ID           | `6bb025f9-f118-4112-9c07-9b35627e4f0f`  |
| Org Memory Limit | 2.048 MB                                |
| Produktiveinsatz | Nein                                    |

Der Subaccount enthält bereits **4 Spaces** mit insgesamt 15 Applikationen und 16 Service-Instanzen (Zahlen zum Zeitpunkt des ersten Deploys; Space-Namen anderer HF-Projekte werden hier nicht aufgeführt):

| Space            | Apps | Service-Instanzen |
| ---------------- | ---- | ----------------- |
| `dev`            | 11   | 10                |
| (weitere Spaces) | 4    | 6                 |

**Entscheidung:** Deploy in den bestehenden `dev`-Space.
Ein eigener Space (z. B. `go-btp-mwe`) wäre sauberer isoliert, setzt aber Subaccount-Admin-Rechte voraus und ist nicht zwingend nötig.

> **Beobachtung (potenzieller Blocker):** Im Cockpit erscheint oben der Hinweis
> _"Einige Daten und Funktionen auf dieser Seite sind nicht für Sie verfügbar. Sie müssen Administrator eines globalen Kontos oder Unterkontos sein."_
> Damit könnten Schritte 4b (Role Collection anlegen) und 4c (Destination anlegen) aus Issue #4 an fehlenden Admin-Rechten scheitern.
> Wir gehen vorläufig weiter und wissen spätestens in Phase 4 Bescheid.

### 2.2 Cloud Connector verifizieren

Navigation: **Konnektivität → Cloud-Connectors**.

Aktueller Stand laut Cockpit:

- Kopfzeile: **Aktive Verbindungen: 1**
- Tabelle: ein Eintrag mit Standort-ID `(default)`
- Zeilen-Aktion "Trennen der Verbindung erzwingen" ist verfügbar → bestätigt, dass die Verbindung gerade aktiv ist.

Daraus folgen zwei verwertbare Erkenntnisse:

1. Der Cloud Connector ist gepaart und online — Voraussetzung aus Sektion 0 erfüllt.
2. Weil es nur genau **eine** Cloud-Connector-Verbindung gibt (Location ID `(default)`), muss in Sektion 4c **kein** `CloudConnectorLocationId` auf der Destination gesetzt werden.

> **Abweichung zu Issue #4, Sektion 0:**
> Der Checklisten-Text sagt, die CC-Zeile müsse _"Connected (grün)"_ anzeigen.
> Das aktuelle Cockpit zeigt **keinen** farbigen Pro-Zeile-Status, sondern stattdessen oben einen Zähler `Aktive Verbindungen: N` und listet unten die Location-IDs der gerade verbundenen Cloud Connectors.
> Erscheint die Location-ID im Grid, gilt der CC als verbunden.

### 2.3 Entitlements (nicht verifizierbar)

Ein eigener Nav-Eintrag _"Berechtigungen / Entitlements"_ war in der linken Navigation **nicht sichtbar**.
Wahrscheinliche Ursache: fehlende Admin-Rechte (passt zur obigen Warnmeldung).

**Vorgehen:** Wir überspringen die explizite Entitlement-Verifikation und lassen das spätere `cf create-service` in Sektion 2 als De-facto-Prüfung laufen.
Das Risiko ist gering, weil der Subaccount bereits produktiv 11 Apps in `dev` betreibt; XSUAA, Destination und Connectivity sind faktisch mit hoher Wahrscheinlichkeit entitlet.
Falls doch nicht, schlägt `cf create-service` explizit mit einem Entitlement-Fehler fehl und wir stoppen dort.

---

## Phase 3 — CF-CLI-Login und lokales Preflight (Issue #4, Sektion 1)

### 3.1 API-Endpunkt setzen und anmelden

```powershell
cf api https://api.cf.eu10.hana.ondemand.com     # setzt den Endpunkt für die Session
cf login --sso                                    # → druckt eine /passcode-URL, öffnen, Code einfügen
# Auswahl-Prompts:
#   Org   → HF Dev Account_hf-cf
#   Space → dev
```

Nach erfolgreichem Login zeigt `cf target`:

```
API endpoint:   https://api.cf.eu10.hana.ondemand.com
API version:    3.215.0
user:           <email>
org:            HF Dev Account_hf-cf
space:          dev
```

### 3.2 Preflight-Checks

| Kommando                       | Ergebnis                                                                                                                                                              |
| ------------------------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `go test ./...`                | ✅ alle Tests grün                                                                                                                                                    |
| `go test ./... -race`          | ❌ `-race requires cgo; enable cgo by setting CGO_ENABLED=1` — unter Windows ohne MinGW-gcc nicht verfügbar; CI läuft auf Linux mit `-race`, darum lokal übersprungen |
| `go vet ./...`                 | ✅ sauber                                                                                                                                                             |
| `cf buildpacks \| grep -i go`  | ✅ `go_buildpack cflinuxfs4 v1.10.44` → klassisches CF-Buildpack, **kein** Paketo                                                                                     |
| `cp vars.example.yml vars.yml` | ✅ Default `cfapps.eu10.hana.ondemand.com` bereits korrekt — keine Editierung nötig                                                                                   |

> **Beobachtung:** `vars.yml` ist nicht in `.gitignore`.
> Enthält hier nur Hostname und Domain (keine Geheimnisse), sollte aber der Konsistenz halber ignoriert werden.
> Follow-up.

### 3.3 Kollisions-Prechecks

Im bestehenden `dev`-Space:

- **App-Namen:** `go-btp-mwe`, `go-btp-mwe-web` existieren dort noch nicht — keine Kollision.
- **Service-Namen:** `go-xsuaa`, `go-dest`, `go-cc` existieren dort noch nicht — keine Kollision.
- **Entitlements:** Im Space existieren bereits Instanzen von `xsuaa/application`, `destination/lite` und `connectivity/lite` (unter anderen Namen, von anderen Projekten im selben Subaccount).
  Das belegt indirekt, dass die benötigten Entitlements im Subaccount vorhanden sind — der zuvor nicht verifizierbare Punkt aus Phase 2.3 ist damit erledigt.

---

## Phase 4 — Service-Instanzen anlegen (Issue #4, Sektion 2)

```powershell
cf create-service xsuaa        application go-xsuaa -c xs-security.json
cf create-service destination  lite        go-dest
cf create-service connectivity lite        go-cc
```

`go-dest` und `go-cc` werden **synchron** erstellt (`OK` zurück in <1 s).
`go-xsuaa` läuft **asynchron** (`Create in progress`), ist aber typischerweise in <5 s fertig.

Polling per `cf service go-xsuaa`:

```
status:    create succeeded
started:   2026-04-23T12:11:09Z
```

Alle drei Instanzen waren nach ca. 10 s vorhanden.

---

## Phase 5 — `cf push` (Issue #4, Sektion 3)

Zwei Fehlschläge vor dem erfolgreichen Push.
Die Details sind wichtig, weil beide Fehlermodi in der Checkliste nicht gewarnt waren.

### 5.1 Erster Fehlschlag — Route-Kontingent überschritten

```
FAILED
For application 'go-btp-mwe': Routes quota exceeded for organization 'HF Dev Account_hf-cf'.
```

Ursache: Die Org hat ein Routen-Kontingent von **20** und lag bereits bei exakt `20/20` Routen.
`cf push` benötigt für zwei Apps zwei zusätzliche Routen — dafür war kein Platz.

**Diagnose-Kommando** (org-weit, alle Spaces, im Gegensatz zu `cf routes`, das nur den aktuellen Space zeigt):

```powershell
cf curl "/v3/routes?per_page=100&organization_guids=<org-guid>" `
  | ConvertFrom-Json `
  | Select-Object -ExpandProperty pagination `
  | Select-Object -ExpandProperty total_results
```

Kontingent ablesen:

```powershell
cf curl /v3/organization_quotas/<quota-guid> | ConvertFrom-Json | Select-Object routes
```

**Lösung:** Eine gestoppte App entfernt, um Routen-Slots freizugeben:

```powershell
cf delete <app-name> -f -r
```

Überraschung: obwohl `cf routes` im `dev`-Space nur eine Route für diese App zeigte, hat das Löschen mit `-r` **drei** Routen-Slots freigegeben (org-weit, inklusive Orphan-Routen aus anderen Spaces).
Route-Count nach Löschung: `17/20`.

### 5.2 Zweiter Fehlschlag — Buildpack findet `main` nicht

Staging lief, dann:

```
-----> Installing go 1.23.12
**WARNING** Installing package '.' (default)
-----> Running: go install -tags cloudfoundry -buildmode pie .
no Go files in /tmp/app
**ERROR** Unable to compile application: exit status 1
BuildpackCompileFailed
```

Ursache: Das klassische CF-`go_buildpack` **erkennt `cmd/server` nicht automatisch** — es führt `go install .` im Modul-Root aus, und dort liegen keine `.go`-Dateien.
Die Auto-Erkennung von `cmd/server` ist eine **Paketo-spezifische Eigenschaft** (via `BP_GO_TARGETS`), die das klassische Buildpack **nicht** hat.
Der bisherige Kommentar in `manifest.yml` und die README hatten das falsch dargestellt.

**Fix:** `GO_INSTALL_PACKAGE_SPEC: ./cmd/server` als `env:` auf der Backend-App setzen.
Der zugehörige PR ist [#8](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/8).

### 5.3 Beobachtung zu Go-Versionen (kein Fehler, aber Risiko)

Das Buildpack installiert **Go 1.23.12**, obwohl `go.mod` `go 1.27` verlangt.
Go 1.23 ist mit dem 1.27-Release EOL gegangen.
Der Build hat in unserem Fall trotzdem funktioniert — entweder zieht Gos Auto-Toolchain-Feature `go 1.27` über das Netzwerk (BTP-Stager erlaubt hier offenbar Egress), oder der Code nutzt keine post-1.23-Features.
Wird ein zukünftiger Commit 1.27-Features nutzen, schlägt der Build ohne Vorwarnung fehl.

### 5.4 Dritter Versuch — grün

Nach dem Fix erreichten beide Apps `running 1/1`:

| App              | URL                                                    | RAM              | Status  |
| ---------------- | ------------------------------------------------------ | ---------------- | ------- |
| `go-btp-mwe`     | `https://go-btp-mwe.cfapps.eu10.hana.ondemand.com`     | 19,9 MB / 128 MB | running |
| `go-btp-mwe-web` | `https://go-btp-mwe-web.cfapps.eu10.hana.ondemand.com` | 61,9 MB / 128 MB | running |

Smoke-Test:

```powershell
Invoke-WebRequest https://go-btp-mwe-web.cfapps.eu10.hana.ondemand.com/healthz
# status=200 body=ok
```

`/healthz` ist in `web/xs-app.json` explizit `authenticationType: none` — bestätigt, dass Approuter → Backend durchreicht, Gin-Handler lebt und die Kette vollständig verdrahtet ist.

---

## Phase 6 — Post-Deploy-Konfiguration und End-to-End-Smoke (Issue #4, Sektionen 4a/5/7)

### 6.1 Sektion 4a — Redirect-URIs an XSUAA übermitteln

Approuter-Route aus Phase 5 ablesen:

```powershell
cf app go-btp-mwe-web
# routes: go-btp-mwe-web.cfapps.eu10.hana.ondemand.com
```

`xs-security.json` lokal um die URL ergänzen:

```json
"oauth2-configuration": {
  "redirect-uris": [
    "https://go-btp-mwe-web.cfapps.eu10.hana.ondemand.com/**"
  ]
}
```

An XSUAA schicken — kein Restage nötig, `redirect-uris` lebt in XSUAA, nicht in `VCAP_SERVICES`:

```powershell
cf update-service go-xsuaa -c xs-security.json
# → Update of service instance go-xsuaa complete.
```

Direkt danach `git restore xs-security.json`, damit die deploy-spezifische URL nicht aus Versehen committet wird.
Das Repo versendet `redirect-uris: []` — jede Person passt das lokal pro Deploy an.

### 6.2 Sektion 7 — JWT-Audience und -Issuer entsprechen nicht der Code-Erwartung

`GET /api/me` lieferte nach 4a direkt:

```json
{
  "error": "invalid token: token has invalid claims: token has invalid audience, token has invalid issuer"
}
```

Statt einen Debug-Push mit Claim-Logging einzuspielen (der Stager litt unter Netzwerk-/Memory-Limits, siehe unten), wurde die tatsächliche Token-Form **ohne** Redeploy ermittelt:

1. XSUAA-Binding aus `cf env go-btp-mwe` gelesen (`clientid`, `clientsecret`, `url`).
2. Direkt ein `client_credentials`-Token gezogen:

   ```powershell
   $pair = "$cid`:$sec"
   $b64  = [Convert]::ToBase64String([Text.Encoding]::ASCII.GetBytes($pair))
   Invoke-WebRequest -UseBasicParsing -Uri "$url/oauth/token" -Method POST `
     -Headers @{ Authorization = "Basic $b64"; 'Content-Type' = 'application/x-www-form-urlencoded' } `
     -Body 'grant_type=client_credentials'
   ```

3. JWT-Payload lokal base64url-dekodiert → die echten `iss`- und `aud`-Werte standen im Klartext vor einem.

Ergebnis:

| Claim | Code-Erwartung (alt)                                                           | XSUAA-Realität                                                                                                |
| ----- | ------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------- |
| `aud` | `xsuaa.XSAppName` — `go-btp-mwe!t7878`                                         | `["openid", "sb-go-btp-mwe!t7878"]` (= `ClientID`)                                                            |
| `iss` | `trimSlash(xsuaa.URL)` — `https://hf-cf.authentication.eu10.hana.ondemand.com` | `http://hf-cf.localhost:8080/uaa/oauth/token` — ein SAP-internes Literal, nicht aus `VCAP_SERVICES` ableitbar |

Fix in [PR #11](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/11): `jwt.WithAudience(xsuaa.ClientID)` und `WithIssuer` ganz fallen lassen.
Sicherheit bleibt erhalten, weil die JWKS-URL aus dem gebundenen `xsuaa.URL` abgeleitet wird — ein Token aus einem fremden XSUAA-Tenant scheitert schon an der Signaturprüfung.

### 6.3 Phase 5 — vollständiger Smoke durch alle drei Layer

Zum Deploy-Zeitpunkt existierten im `HF CloudFoundry`-Subaccount bereits mehrere Destinationen (on-prem und Internet) von anderen Projekten.
Es wurde keine neue Destination angelegt; der Go-Code verwendete eine bereits vorhandene on-prem Destination.

Die drei Smoke-Checks ergaben:

| Check                                 | URL                                                            | Ergebnis                                                                                                  |
| ------------------------------------- | -------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------- |
| `/healthz`                            | `https://go-btp-mwe-web.cfapps.eu10.hana.ondemand.com/healthz` | `200 ok` in <20 ms, kein Auth                                                                             |
| `/api/me`                             | `https://go-btp-mwe-web.cfapps.eu10.hana.ondemand.com/api/me`  | `200` + JSON mit `email`, `given_name`, `family_name`, `scope`, `xs.system.attributes.xs.rolecollections` |
| `/api/sap/HF_S4/sap/bc/adt/discovery` | auf derselben Host                                             | `200 application/atomsvc+xml`, 23 KB ADT-Service-Dokument aus dem on-prem S/4                             |

Der letzte Aufruf exerziert in einem Hop: Approuter → XSUAA → Go-Backend → Destination-Service → Connectivity-Service → Cloud-Connector-Tunnel → on-prem ABAP ADT.
`/sap/bc/adt/discovery` ist der Standard-CSRF-Preflight-Endpoint aus `Hochfrequenz/adtler` (`adt/client.go:267`) und verlangt nur authentifiziert-als-ADT-Entwickler-Rechte; damit als "erste Probe" für jede neue on-prem-Destination geeignet.

Ein vorheriger Versuch mit `/sap/public/info` lieferte `403` aus dem S/4, aber nicht aus Pipeline-Gründen — die Destination-Auth war erfolgreich (970 ms Latenz war der echte Netzwerk-Roundtrip), nur das Ziel-Endpoint verlangt eine Admin-Rolle, die der Destination-User nicht besitzt. Wichtig für die Wiederholung: `401` zählt bei SAP gegen Login-Lockout, `403` nicht — also nicht in Schleifen-Experimenten `401`-generierende Endpoints anpieken.

### 6.4 Deploy-Strategie: `binary_buildpack`-Override

Für den Fix-Deploy mit dem JWT-Patch scheiterte der klassische `go_buildpack` zweimal:

1. Zuerst zog der Stager via Go-Auto-Toolchain `Go 1.27` nach (go.mod deklariert das), dann wurde der Compile von `github.com/ugorji/go/codec` mit `signal: killed` abgebrochen — OOM im Staging-Container mit nur 128 MB.
2. Eine Erhöhung auf `memory: 512M` im Manifest war nicht durchsetzbar, weil der Org-Memory-Pool bei 2048 / 2048 MB voll war (9 laufende Apps in allen Spaces).

Workaround, der funktionierte:

```powershell
$env:GOOS='linux'; $env:GOARCH='amd64'; $env:CGO_ENABLED='0'
go build -tags cloudfoundry -o bin/server ./cmd/server
cf push go-btp-mwe -f manifest.yml --vars-file vars.yml -b binary_buildpack -c './bin/server'
```

Die `manifest.yml` zeigte zum Zeitpunkt dieses Deploys weiterhin auf `go_buildpack` — d. h. der nächste blanke `cf push` wäre wieder am Stager gescheitert.

> **Seither (PR [#32](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/32))** ist die `manifest.yml` dauerhaft auf `binary_buildpack` mit `command: ./bin/server` umgestellt; der Build läuft per `make build-linux` bzw. `scripts\build.ps1`, und die CD-Pipeline macht dasselbe. Ein blanker `cf push` funktioniert jetzt ohne `-b` / `-c`-Override — solange `./bin/server` vorher gebaut wurde.

---

## Aktueller Stand

- Phasen 0–6 abgeschlossen.
- Beide Apps laufen, `/healthz`, `/api/me` und `/api/adt-discovery` grün (der damalige transparente Proxy `/api/sap/<destination>/...` wurde in PR #42 durch typisierte Routen ersetzt).
- Sektion 4b (Role Collection für das benutzerdefinierte `User`-Scope) bleibt offen — blockiert durch fehlende Subaccount-Admin-Rechte, aber für den MWE nicht erforderlich, weil die Go-Middleware keine Scopes prüft.
- Sektion 4c (Neue Destination `HfSap`) wurde bewusst übersprungen — die bestehende Destination `HF_S4` funktioniert für unseren Testzweck.
- CD-Pipeline als langfristiges Ziel in #10 getrackt.

---

## Beobachtete Stolpersteine (Zusammenfassung)

Die folgenden Punkte sind bei einer Reproduktion auf einer leeren Windows-Entwicklermaschine nicht trivial und lohnen das Aufschreiben:

1. **Richtiger winget-Paketname für die CF-CLI.** `CloudFoundry.CloudFoundryCLI` existiert nicht — korrekt ist `CloudFoundry.CLI.v8`.
2. **PATH wird erst in frischen Shells sichtbar.** Terminal schließen und neu öffnen, nicht im selben Fenster weiterarbeiten.
3. **EMEA-Cockpit-URL hat sich geändert.** Nicht mehr `cockpit.eu10.hana.ondemand.com`, sondern `emea.cockpit.btp.cloud.sap`. Der generische Einstieg `account.hana.ondemand.com` bleibt stabil und ist der sicherste Ausgangspunkt.
4. **Zwei Subaccounts im HF Dev Account.** Nur `HF CloudFoundry` ist relevant; der zweite (Neo) ist ein toter Pfad für dieses Projekt.
5. **`cf routes` zeigt nur den aktuellen Space, das Routen-Kontingent gilt org-weit.** Vor jedem `cf push` org-weit gegen das Kontingent prüfen, sonst schlägt der Push fehl, bevor Staging überhaupt startet.
6. **Das klassische `go_buildpack` erkennt `cmd/server` nicht automatisch.** `GO_INSTALL_PACKAGE_SPEC: ./cmd/server` ist Pflicht, nicht optional. (Fix in PR #8.)
7. **Das Cockpit zeigt für Cloud Connectors keinen farbigen "Connected (grün)"-Status pro Zeile.** Stattdessen: oben `Aktive Verbindungen: N`, unten die Liste der aktiven Location-IDs. Erscheint die Location-ID, gilt der CC als verbunden.
8. **Das eu10-Buildpack ist auf Go 1.23.12 eingefroren.** Go 1.23 ist EOL. Deploys funktionieren heute noch, aber sobald Code post-1.23-Features nutzt, wird der Build brechen.
9. **Stager-OOM bei großen Dep-Trees.** Der `go_buildpack` zieht via Auto-Toolchain nachträglich `go 1.27` — der Compile von `ugorji/go/codec` sprengte den 128-MB-Stager-Container. Erhöhung der App-Memory half nur, solange der Org-Pool es hergibt; ist er voll, hilft nur lokales Cross-Compile plus `cf push -b binary_buildpack -c './bin/server'`.
10. **Org-Memory-Quota ist org-weit und limitiert auch den Stager.** Sobald die laufenden Apps die Org-Quota ausreizen, kann keine einzelne App mehr mehr RAM anfordern, weder im Runtime noch im Staging.
11. **XSUAA `iss` ist ein internes Literal.** Tokens tragen `iss = http://<zone>.localhost:8080/uaa/oauth/token`, nicht aus `VCAP_SERVICES` ableitbar. Entweder nicht prüfen (so der Code hier) oder explizit diesen Pattern hardcoden. `aud` ist `[..., sb-<xsappname>!t<tenant>]` — also `ClientID`, nicht `XSAppName`.
12. **Claim-Formen lassen sich ohne Debug-Push ermitteln.** `cf env` liefert das XSUAA-Binding, ein `client_credentials`-Token-Request vom Entwickler-Rechner aus liefert einen JWT mit denselben `iss`/`aud`-Konventionen wie der User-Context-Token. Spart einen Redeploy auf Kosten von einmal "trust the pattern".
13. **`/sap/public/info` eignet sich nicht als erste Destination-Probe.** Verlangt Admin-Rollen, liefert sonst `403`. `/sap/bc/adt/discovery` ist besser — reicht an ADT-Entwickler-Rechte aus und ist der Standard-CSRF-Preflight-Endpoint aus `adtler`.

---

## Seit dem ersten Deploy gelandete Follow-ups

Dieses Walkthrough ist als chronologisches Protokoll bewusst nicht umgeschrieben worden, aber die folgenden Punkte aus der "Stolpersteine"-Liste sind in späteren PRs adressiert worden und gelten heute nicht mehr wie hier beschrieben:

- **`go_buildpack` ist nicht mehr der Default** (PR [#32](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/32)) — `manifest.yml` verwendet `binary_buildpack` + `command: ./bin/server`; `make build-linux` / `scripts\build.ps1` bauen die Linux-Binary.
- **CSRF / POST-Handshake ist eingebaut** (PR [#38](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/38)) — `svc.CallOnPremiseMutating` macht Fetch → Attach → Retry transparent; der Template-Showcase nutzt es in `examples/adtcheckrun/`.
- **Transparenter `/api/sap/<destination>/*` wurde entfernt** (PR [#42](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/42)) — Typisierung an der Gin-Grenze und eine Catch-all-Route sind logisch unverträglich, und der Tunnel gab jedem SSO-authentifizierten User die technische-User-Autorität auf allen SAP-Pfaden. Der 6.3-Smoke-Check `/api/sap/HF_S4/sap/bc/adt/discovery` ist im heutigen Deploy durch `/api/adt-discovery` ersetzt (typisiertes JSON statt XML-Passthrough). `svc.ProxyHandler` bleibt als Methode auf `*btp.Service` erhalten — Forks, die eine transparente Route wirklich wollen, verdrahten sie selbst hinter `btp.RequireScope`.
- **CD-Pipeline läuft** (`.github/workflows/deploy.yml`) — getriggert durch Release-Publishing, baut lokal, pusht, curlt `/healthz` als Smoke-Test.
- **Typisierter API-Error-Envelope** (PR [#29](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/29)) — kein `err.Error()`-Leak mehr in Responses; `btp.AbortError` ist der einzige gesegnete Writer.
- **RequestID + RequireScope-Middleware** (PR [#31](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/31)) — Access-Log ohne PII / Claims; Envelope trägt die Request-ID.
- **`/api/adt-discovery` braucht expliziten `Accept`-Header** (PR [#67](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/67)) — der Re-Deploy am 2026-04-28 fing das ein: `/healthz` und `/api/me` grün, `/api/adt-discovery` aber `502` mit Backend-Log `"adt-discovery on-premise non-2xx" status=400`. Ursache: der Handler übergab `nil` als Header an `svc.CallOnPremise`, also kein `Accept` an SAP — und SAPs ICF antwortet auf `/sap/bc/adt/discovery` ohne `Accept` mit `400`. Genau die Falle, die `internal/btp/service.go:451-454` für den CSRF-Fetch-Pfad bereits dokumentiert (`Accept: */*`); im typisierten Discovery-Handler ist `application/atomsvc+xml` (das tatsächliche Discovery-Doc-Medium) die präzise Variante. `examples/adtcheckrun/` war von Anfang an korrekt — setzt sowohl `Content-Type` als auch `Accept`.
- **Typed (kind, detail)-Klassifikator für on-prem Fehler** (PR [#69](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/69), Issue [#66](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/66)) — Folge des #67-Befundes: der huma-Envelope schickte vorher `detail: "on-premise call failed"` für jede `err`-Variante aus `svc.CallOnPremise`, was die Diagnose unnötig erschwerte. `btp.ClassifyOnPremError(err) (kind, detail)` ordnet jetzt `ErrDestinationNotFound` / `ErrOnPremResponseTooLarge` / `context.DeadlineExceeded` / `context.Canceled` typisierten Kinds zu (`destination_not_found`, `response_too_large`, `timeout`, `canceled`) plus `transport_error` als Fallback; der `examples/adtdiscovery`-Handler nutzt den Helper, slog bekommt `kind=` zusätzlich zum rohen `err`. Wire-Format ist Teil des öffentlichen API-Surfaces in `internal/btp/doc.go`.
- **SAP-HTTP-Status sichtbar im non-2xx-Detail** (PR [#70](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/70), Issue [#68](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/68)) — direkter Komplement zu #69 für den anderen Fehlerpfad: wenn `svc.CallOnPremise` ohne Fehler zurückkommt, aber SAP einen non-2xx-Status liefert, schickte der Envelope vorher `"on-premise call returned non-2xx"` — der konkrete Status musste aus den Backend-Logs gegraben werden (genau das Debug-Pain aus #67). `btp.OnPremNon2xxDetail(status)` rendert jetzt `"on-premise system returned HTTP <status>"`; sowohl `examples/adtdiscovery` (huma-Pfad) als auch `examples/adtcheckrun` (gin/`AbortError`-Pfad) nutzen den Helper. Body und Reason-Phrase bleiben bewusst draußen (Body kann interne SAP-Details leaken; Reason ist clientseitig aus dem Status ableitbar).
- **CI-Gate gegen das `git restore xs-security.json`-Vergessen** (PR [#74](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/74), Issue [#72](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/72)) — Sektion 6.1 (Schritt 4a) verlangt, `xs-security.json` lokal zu editieren, an XSUAA zu senden und sofort `git restore` zu rufen. Wer das `git restore` vergisst, committet eine deploy-spezifische Approuter-URL in den canonical Tree — und jeder Downstream-Fork startet ab dann tainted. Der neue Step in `template-guards.yml` parsed `xs-security.json` mit `jq` und schlägt CI fehl, wenn `oauth2-configuration.redirect-uris` nicht leer ist; Fehler-Message nennt das Fix-Kommando explizit. README §5a hat eine Safety-Net-Notiz, die auf das Gate verweist.
- **Destination-Name wird jetzt von `apply-config` umgeschrieben** (PR [#75](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/75), Issue [#71](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/71)) — vorher leakte das Literal `"HF_S4"` in 3 Beispiel-Handler + 3 Tests, ohne dass `apply-config` das mitbekam. Erster Deploy eines Forks wäre auf jedem Endpoint mit `upstream_unreachable` gestorben, weil die Handler eine HF-spezifische Destination angefragt haben, die im Fork-Subaccount nicht existiert. Jetzt: `config.yml` hat einen `examples:`-Block mit `destination_name`, ein neuer Walker (`planExamplesDestination` — gleiche Form wie `planGoImports`) findet das aktuelle Literal und ersetzt es im ganzen `examples/**/*.go`-Teilbaum. Default ist weiterhin `"HF_S4"` für Backward-Compat; bestehende Forks bleiben unangetastet.
- **README-Subsection "Not rewritten — manual fork chores" + Bit-Rot-Gate** (PR [#76](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/76), Issue [#73](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/73)) — Komplement zu #71: die Dinge, die `apply-config` _nicht_ anfasst (LICENSE-Copyright, CODEOWNERS-Team, README-Prosa, Walkthrough), bekommen eine eigene Tabelle in der README direkt nach den Rewriter-Properties, jeweils mit dem `rg`-Kommando zum Auffinden. `template-guards.yml` lässt jeden dokumentierten `rg`-Pattern auf dem upstream-Tree laufen und schlägt CI fehl, sobald ein Pattern keine Treffer mehr liefert (Bit-Rot-Signal — Item entfernt, Doku stale). Aktuell gegated: LICENSE-Copyright und CODEOWNERS-Team; README- und Walkthrough-Zeilen sind reine Doku (ihr Fehlen würde unabhängig viel kaputtmachen, das Gate brächte keinen zusätzlichen Signal-Wert).
- **`CLAUDE.md` als AI-Orientierungs-Einstieg** (PR [#79](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/79), Issue [#77](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/77)) — neue Datei am Repo-Root mit Regeln + Pointern, die ein AI-Assistent (Claude Code, Cursor, …) bei jedem Prompt einliest, um auf Schiene zu bleiben: Handler-Platzierung, verbotene Patterns mit Bezug auf die jeweiligen CI-Gates, Projektstruktur, Anlaufstellen wenn man stecken bleibt. Zielgruppe besonders Fork-Authors, die mit AI-Hilfe eine Go-Lücke überbrücken (z. B. ABAP-Devs). README §"Using this repo as a template" hat einen Callout, der AI-Nutzer auf `CLAUDE.md` schickt. `template-guards.yml` schlägt CI fehl, falls die Datei jemals aus `main` verschwindet — bit-rot-Schutz analog zum manual-fork-chores-Gate.
- **Decision-Table für huma-vs-gin Handler-Stil** (PR [#80](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/80), Issue [#78](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/78)) — Komplement zu #77: ersetzt die alte Prosa-Erklärung in README §"OpenAPI 3.1 + Swagger UI via huma" durch eine 4-zeilige Entscheidungstabelle (GET + OpenAPI-Wert → huma; mutating + Claim-Zugriff → gin; mutating ohne Claims → gin Default; unentschieden → gin als Tie-Breaker), plus eine "verbotene Patterns"-Zeile gegen Mischung beider Stile. CLAUDE.md Schritt 1 zeigt jetzt direkt auf diese Tabelle, statt einen Platzhalter "see issue #78" zu tragen.
- **On-Prem-Request an Destination-Scheme+Host gepinnt** (PR [#102](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/102)) — CodeQL `go/request-forgery` (kritisch) hat `internal/btp/service.go` `callOnce` markiert: die Ziel-URL wurde durch String-Konkatenation des user-beeinflussten `pathSuffix` an die Destination-Basis-URL gebaut und direkt an `http.NewRequestWithContext` gegeben, ohne Host-Gleichheits-Guard (genau die Sanitiser-Form, die die Query erwartet). Praktisch war das Risiko gering — `dest.URL` kommt operator-getrusted aus dem SAP-Destination-Service, und `CallOnPremise` lehnt `..` und `%` im `pathSuffix` bereits ab — aber es fehlte das Defense-in-Depth-Pinning. Jetzt: Basis-URL via `net/url` parsen, nach dem Request-Bau `req.URL.Scheme`/`Host` gegen die Basis prüfen und sonst fail-closed; eine nicht-parsebare Destination-URL wählt nicht mehr ein unerwartetes Ziel an, sondern liefert einen Fehler. Coverage des `internal/btp`-Layers bleibt bei 92,4 % (über dem 90-%-Gate).
- **On-Prem-Redirects nur noch same-origin** (PR [#131](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/131)) — der Pin aus #102 sah nur den ersten Request; der On-Prem-`http.Client` hatte kein `CheckRedirect` und folgte einem 3xx-`Location` zu beliebigem Scheme/Host durch denselben Connectivity-Transport (frische `Proxy-Authorization`; bei gleichem Hostnamen mit anderem Port/Scheme oder Subdomain auch die Basic-`Authorization` des technischen Users). Jetzt: gefolgt wird nur, solange Scheme+Host (case-insensitiv, Port inklusive) gleich bleiben, max. 10 Hops; sonst `ErrOnPremCrossOriginRedirect` → `transport_error` (502). Fail-closed: eine Destination, die auf einen solchen Redirect angewiesen ist, muss auf die End-URL zeigen. Außerdem wird der Pin nach `DestinationAuthenticator.Apply` erneut geprüft, damit ein eigener Authenticator den Request nicht umlenken kann.
- **ABAP-Backend-Playbook** (PR [#134](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/134), Issue [#133](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/133)) — `docs/abap-backend-playbook.md` für Forks, die neben der Go-App eine eigene ABAP-HTTP-API bauen: gemeinsame Konventionen beider Hälften, SAP-Fallstricke jeweils mit Symptom zuerst, und kopierbarer ABAP-Referenzcode (7.40 SP08, namespace-neutral). Ersetzt die Idee eines ABAP-Template-Repos (#132).
- **`internal/btp` durch `github.com/hochfrequenz/btpingo` ersetzt** (PR [#135](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/135), Issue [#130](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/130), Schritt 3) — die BTP-Plumbing (XSUAA-Validierung, Destination/Connectivity/Cloud-Connector-Calls, Error-Envelope, CSRF-Handshake) ist kein Template-internes Package mehr, sondern eine versionierte externe Dependency: `btpingo` (framework-neutral) plus `btpingo/ginpingo` für die Gin-Adapter (`JWT`, `RequestID`, `MaxBodySize`, `RequireScope`, `AbortError`, `ProxyHandler`). Für Fork-Nutzer ändert sich dadurch Verhalten, das vorher Template-spezifisch war: Destination-Lookups werden jetzt 5 Minuten gecacht (`btpingo.WithDestinationCacheTTL`), ein eingehender `X-Request-Id`, der nicht auf `^[A-Za-z0-9._-]{1,64}$` passt, wird verworfen und durch eine neu generierte ID ersetzt, es gibt einen zusätzlichen `CodeMethodNotAllowed`-Fehlercode, JWTs mit einem in der Zukunft liegenden `iat` werden abgelehnt, und für https-Ziele wird `Proxy-Authorization` nur noch beim CONNECT-Tunnel gesendet, nicht mehr im Request an den SAP-Origin; außerdem liegen Scopes jetzt zusätzlich im `context.Context` (`btpingo.HasScope`) für Handler ohne `*gin.Context`. Die same-origin-Redirect-Prüfung aus #131 und das Destination-Host-Pinning aus #102 sind Teil des importierten `btpingo`-Codes und verhalten sich unverändert. Ein Fork, der einen eigenen `User-Agent` setzen will, ruft `btpingo.WithUserAgent(...)` — `cmd/server/main.go` tut das bereits über `buildUserAgent()`.
- **OpenAPI-Titel/-Version pro Fork + `bearerAuth` im Spec** (PR [#129](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/129), Issue [#127](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/127)) — `app.title`/`app.version` in `config.yml` (Titel fällt auf `app.name` zurück), von `apply-config` in `huma.DefaultConfig(...)` geschrieben; der Spec deklariert global `bearerAuth` (HTTP bearer, JWT) und dokumentiert damit nur, was die `/api`-Middleware ohnehin erzwingt. `/api/docs` ist Stoplight Elements, nicht Swagger UI. Der Spec bekommt außerdem einen `servers`-Eintrag (`/api`) — ohne den zeigten die relativ zur `api`-Gin-Group registrierten Operationspfade (z. B. `/adt-discovery` statt `/api/adt-discovery`) nirgendwohin, und ein generierter Client oder der "Try it"-Button auf `/api/docs` liefen gegen den unpräfixierten Pfad ins 404. Nebenbei: `apply-config` verlor bei Dateien, die zwei Rewriter anfassen, eine der Änderungen — behoben.
- **Release-Hygiene: einheitliche Build-Info, Lint auf `main`, `btpingotest`-Beispiel** PR [#172](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/172) — `.github/scripts/build-info.sh` liefert `version`/`commit`/`branch`/`build_date` für `make build-linux` und `deploy.yml` nach einer Regel: `commit` ist die Kurz-SHA, `branch` ist der PR-Head-Ref bzw. der ausgecheckte Branch, bei detached Checkout (Release-Tag) der Default-Branch des Repos (`DEFAULT_BRANCH`, Fallback `main`), wenn der Commit in `origin/<Default-Branch>` liegt (deshalb `fetch-depth: 0`), sonst `detached` — nie `HEAD`, nie eine SHA; `version` ist der Release-Tag (`TAG` aus dem Release-Event, nur als Argument, nicht aus der Umgebung), sonst `git describe`. Der `/version`-Smoke-Test schlägt jetzt auch fehl, wenn `branch` `HEAD` oder eine SHA ist oder `version` nicht dem Release-Tag entspricht. `goproxy-warmup.yml` ist entfernt (ein privater Fork kann den Proxy ohnehin nicht warmen; ein öffentlicher Fork macht es per `GOPROXY=proxy.golang.org go list -m <module>@<tag>`, siehe README §Continuous deployment). `golangci-lint.yml` läuft zusätzlich auf Push nach `main` und per `workflow_dispatch`. btpingo ist auf v0.5.0, dessen `btpingotest` (`HandlerCaller`, Mock-XSUAA) hier in `examples/adtdiscovery/handler_test.go` gezeigt wird: Handler-Tests laufen über den echten Service-Code (CSRF, 401-Retry, Größenlimit, Redirect-Policy) ohne SAP; die Ein-Methoden-Fakes bleiben der Standard für reine Handler-Logik.
- **Release-Checkliste, Rollback und authentifiziertes Smoke-Skript** (PR [#173](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/173)) — README §"Release and rollback" beschreibt, wie ein Release geschnitten wird (`gh release create vX.Y.Z --target main --generate-notes`, als Nutzer, denn ein mit `GITHUB_TOKEN` erzeugtes Release löst keine Workflows aus), was danach zu prüfen ist (Deploy-Workflow samt Smoke-Step, `/healthz`, `/version` = Tag) und wie man zurückrollt: `gh workflow run deploy.yml --ref vVORHERIGER`. Dafür setzt `deploy.yml` `TAG` jetzt auch bei `workflow_dispatch` von einem Tag-Ref auf den Tag-Namen, sodass der Smoke-Test bei einem Rollback auf einen nach diesem PR geschnittenen Tag ebenfalls prüft, dass `/version` den Tag meldet (bei älteren Tags: `scripts/smoke-btp.py --expect-version vVORHERIGER`); `deploy.yml` serialisiert Deploys per `concurrency`-Gruppe `deploy`. Neu: `scripts/smoke-btp.py` (nur Python-Stdlib) liest die XSUAA-Credentials per `cf env` nur im Speicher, holt ein `client_credentials`-Token und ruft `/healthz`, `/version` und `/api/me` je einmal auf; `--with-sap` ergänzt `/api/adt-discovery`, den einzigen Aufruf, der SAP erreicht. Einmal pro Deploy, nie in einer Schleife: ein `--with-sap`-Aufruf meldet sich mit dem technischen User an und kann bei falschem Passwort zwei fehlgeschlagene Logons kosten (btpingo liest die Destination neu und wiederholt einmal bei 401), wiederholte Fehlversuche können ihn sperren. Das Default-`--app` (`DEFAULT_APP`) schreibt `apply-config` aus `app.name` um (neuer Rewriter samt Tests; `template-guards.yml` prüft das Ergebnis). Außerdem dokumentiert die README, dass `btpingo` v0.5.0 `aud` nur gegen die eigene Client-ID prüft und Tokens fremder XSUAA-Clients (`grant-as-authority-to-apps`) daher vermutlich ablehnt (noch nicht gemessen, btpingo#27 / #30).
- **Router- und OpenAPI-Defaults, Handler-Regeln für huma** (PR [#190](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/190), Issues [#177](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/177) und [#178](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/178)) — Ein falsches Verb auf einem existierenden Pfad antwortet jetzt 405 mit `Allow` statt 404, unbekannte Pfade antworten mit einem JSON-404 im Error-Envelope (beide mit `request_id` und Access-Log-Zeile); gin leitet abschließende Slashes nicht mehr um; `/healthz` und `/version` beantworten auch `HEAD`. `info.version` im OpenAPI-Dokument ist die per `-ldflags` injizierte Release-Version, `app.version` ist aus `config.yml` und `apply-config` verschwunden. huma's `CreateHooks` sind geleert: kein `$schema` und kein `Link`-Header mehr in Antworten. CLAUDE.md und README: huma validiert mit eigenen Tags (422), `binding:`/`validate:` sind dort wirkungslos; `pattern` ist ECMA-262 und wird mit `^…$` verankert; eine POST-Lese-Anfrage läuft über `OnPremCaller`; die README beschreibt Pfadparameter mit `/` und die `:`-Falle.
- **Deploy-Pipeline: fünf Entscheidungen aus Issue [#180](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/180)** — `deploy.yml` hat kein `workflow_dispatch` mehr: Deployt wird nur über ein veröffentlichtes Release; Rollback ist ein Re-Run des alten Release-Runs (bis 30 Tage danach) oder ein neues Patch-Release. Jedes `uses:` ist auf einen Commit-SHA mit `# vX.Y.Z`-Kommentar gepinnt, die `cf`-CLI auf eine exakte Version, deren Archiv per `sha256sum -c .github/cf-cli.sha256` geprüft wird (Version und Prüfsumme immer zusammen anheben). Dependabot-PRs werden weiterhin alle automatisch gemergt, Majors eingeschlossen, weil die Tests uns schützen; das setzt die als Pflicht konfigurierten CI-Checks auf `main` voraus. Nach dem Push ruft der Deploy `/readyz` genau einmal auf und meldet das Ergebnis als Notice oder Warning, ohne den Run scheitern zu lassen (jeder Aufruf mit falschem Passwort kostet einen Fehlversuch am SAP-User). Der technische SAP-ID-User ist Schritt 1 des CD-Setups, ein persönlicher Account nur noch für einen lokalen Einmal-Test.
- **btpingo v0.8.0: Logon-Breaker, `/readyz`, einheitlicher Error-Envelope für huma** (PR [#188](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/188)) — `cmd/server/main.go` installiert `btpingo.NewLogonBreaker` per `WithLogonBreaker`: Hat SAP den Logon des Destination-Users abgelehnt, gehen keine weiteren Aufrufe mehr raus, damit ein falsches oder rotiertes Passwort den technischen User nicht sperrt (SAP sperrt nach `login/fails_to_user_lock` Fehlversuchen, Default 5). Das schaltet die Wiederholung nach einem 401 ab; abgelehnte Aufrufe beantworten die Beispiele mit 503 `sap_logon_rejected`. Neu ist `/readyz` (`btpingo.NewReadiness`, GET/HEAD, ohne Auth, auch über den Approuter), das ADT-Discovery durch denselben Service prüft und per `WithReadinessGate(breaker.Gate)` nicht probt, solange der Breaker Aufrufe ablehnt. `humapingo.Install()` läuft in `buildRouter` vor dem ersten `huma.Register`: huma-Fehler (auch huma's 422) kommen jetzt als `btpingo.ErrorEnvelope` mit `request_id` statt als `application/problem+json`. README-Abschnitte zu Breaker (Fehlversuchs-Schranken gegen den Default 5), `/readyz` und `WithSAPClient`.
- **CI-Guards aufgeteilt, Lücken geschlossen** (PR [#187](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/187), Issue [#179](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/179)) — die Gates, die einen laufenden Service schützen, stehen jetzt in `.github/workflows/product-guards.yml` (GOMEMLIMIT, kein WARN-Logging, kein `*btpingo.Service`, keine handgebauten Fehler-Bodies, `manifest.yml`-Variablen vs. `vars.example.yml`/`deploy.yml`, eine golangci-lint-Version, leere `redirect-uris`, `CLAUDE.md`); `template-guards.yml` behält nur die Fork-Zeit-Checks (`apply-config`-Smoke, Modulpfad, `./cmd/server`, Chores-Tabelle). Ein Fork, der `apply-config` nach dem Konfigurieren löscht, löscht nur `template-guards.yml`. Neu: das WARN-Gate sieht auch `slog.WarnContext` und `slog.LevelWarn`; ein Fehler-Body-Gate (PCRE2, mehrzeilig) für `gin.H{"error":…}`, `http.Error`, `AbortWithStatusJSON`, `.Error()` in einem Response-Writer und Fehlerwerte als zusätzliche Argumente an huma-Fehlerkonstruktoren (Ausnahmen: `&huma.ErrorDetail{…}`; Validator-Meldungen mit `// product-guards: validator-message`); jedes Gate, das bei einem Treffer fehlschlägt, prüft vorher per Positivkontrolle, dass sein Muster noch greift, und dass sein Scope Dateien enthält. Die Go-Gates scannen alle `*.go`-Dateien statt einer Verzeichnisliste, also auch `internal/`.
- **ABAP-Playbook: Korrekturen und Ergänzungen aus zwei Downstream-Produkten** (PR [#186](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/186), Issues [#181](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/181), [#182](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/182)) — `docs/abap-backend-playbook.md` korrigiert: `X-Request-Id` wird weitergereicht und als externe ID im Anwendungslog abgelegt; die entscheidende Berechtigungsprüfung gehört nach ABAP (`VIEW_AUTHORITY_CHECK` reicht nicht); die Statuscode-Tabelle unterscheidet 403 mit und ohne JSON und kennt den `S_ICF`-500 ohne `WWW-Authenticate`; das Feld _SAP Authorization_ eines ICF-Knotens wird von abapGit serialisiert. Neu u. a.: `GET /system` meldet den laufenden Code-Stand, ICF-Elternknoten, Zeilenenden und Originalsprache beim Export, abaplint als gepinnte CLI auf Node 22 mit `check_syntax`/`unknown_types` und `abaplint/deps`, `RAISING cx_root` vor 7.55, Laufzeitfallen (dynamisches `SELECT`, unmögliche Datumswerte, Dumps als Kopie des Requests, Anwendungslog), ein injektionssicheres dynamisches `WHERE` und generisches Paging. Jede Aussage nennt, ob sie gemessen (mit Release, meist mit Datum) oder aus Quelltext bzw. Überlegung abgeleitet ist.
- **`CLAUDE.md`: Abschnitt "How a change lands"** (PR [#185](https://github.com/Hochfrequenz/go-sap-btp-cf-template/pull/185), Issue [#183](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/183)) — Prozessregeln, die ein Downstream-Produkt nach konkreten Fehlern einführen musste: Review mit unabhängigem Kontext (nie die Session des Autors; eigene Tests oder Mutation-Tests ersetzen kein Review), "gemessen" vs. "angenommen" bei Aussagen über SAP, BTP und Performance, exakte `owner/repo#N`-Referenzen und Closing-Keywords nur bei wirklich erledigten Issues, Performance-Änderungen nur mit Messung vorher/nachher, und kein "keep in sync"-Kommentar ohne Test oder CI-Guard. Die zwei optionalen Punkte aus #183 (Handover-Hinweis, Guard gegen unauflösbare Verweise) sind offen.
- **ABAP-Playbook: Wire-Goldens als Vertrag des Go-Mocks, Erweiterbarkeit** (Issue [#182](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/182), die zwei optionalen Punkte) — `docs/abap-backend-playbook.md`: Antworten des echten ICF-Knotens aufzeichnen und als Vertrag des Mocks nutzen (Struktur statt Werte; ein Downstream-Produkt hat das teilweise, und mit benannten Lücken, gemessen am 2026-12-07/08 auf SAP_BASIS 750 und 816). Neuer Abschnitt "Extensibility": BAdI-Gateway, das jede Ausnahme in einen eigenen Code verpackt, und Tabellenprotokollierung für Customizing-Tabellen; beides ist Überlegung, nicht gemessen. Nachprüfbar ist nur, dass die beiden Pflegetabellen des Downstream-Produkts `PROTOKOLL = X` serialisieren.
- **Destination und SAP-Mandant kommen aus der Umgebung** (Issue [#184](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/184), erster Teil) — `SAP_DESTINATION` ist Pflicht, `SAP_CLIENT` optional (genau drei Ziffern; leer sendet kein `sap-client`, es gilt der Standardmandant des SAP-Systems, also das bisherige Verhalten). `LoadConfig(getenv)` in `cmd/server/config.go` prüft beides beim Start und meldet alle Fehler in einer Meldung. Der Client geht über `btpingo.WithSAPClient` an jeden On-Prem-Aufruf. Der Literal `"HF_S4"` ist aus den Beispielen verschwunden, die Handler bekommen den Destination-Namen als Parameter, und `apply-config` hat den Destination-Walker und `examples.destination_name` nicht mehr. Der eigene Deploy setzt `SAP_DESTINATION=HF_S4` im `env:`-Block von `deploy.yml` und lässt `SAP_CLIENT` leer. Welcher Mandant dort tatsächlich greift, entscheidet das SAP-System, nicht das Repo. Forks müssen `SAP_DESTINATION` setzen, sonst startet die App nicht.
- **`apply-config` entfernt die Demo-Routen und -Pakete** (Issue [#155](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/155)) — Standard bei jedem Lauf im Fork: `examples/adtdiscovery` und `examples/adtcheckrun` werden gelöscht, `cmd/server/demos.go` (Routen und Readiness-Probe) und `demos_test.go` (Allow-List) werden durch Stubs ersetzt, die Tests mit Demo-Route (`cmd/server/demo_*_test.go`) gelöscht. Die Probe fragt danach SAPs Standard-Ping `/sap/bc/ping` (aus der Dokumentation abgeleitet, nicht gemessen). `--keep-demos` behält alles; das Template selbst läuft mit `--keep-demos`. Der Smoke-Job in `template-guards.yml` fährt beide Varianten gegen eine Kopie.
- **Alle `/api`-Routen auf huma; `adtcheckrun` als Beispiel migriert** (Issue [#169](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/169)) — das OpenAPI-Dokument ist damit vollständig (`POST /api/adt-checkrun` und `GET /api/me` stehen drin). Die Claims des Aufrufers erreichen huma-Handler über den Request-Kontext: `callerContext` in `cmd/server` kopiert sie nach `internal/caller`, `caller.UserName(ctx)` liest sie. Ein Test (`Test_EveryAPIRouteIsInTheOpenAPIDocument`) lässt jede `/api`-Route durchfallen, die weder huma-Operation noch mit Begründung in `ginOnlyAPIRoutes` gelistet ist; gin bleibt die begründete Ausnahme, etwa für Streams. Am Checkrun ändert sich dadurch das Verhalten: Validierungsfehler sind jetzt 422 statt 400 (huma-Schema statt `binding`-Tags), unbekannte Felder im Body sind 422 statt ignoriert (das Schema hat `additionalProperties: false`), und ein getrennter Client bekommt beim 499 einen Fehlerbody statt keinem. Stolperstein: huma benennt Schemas nach dem Go-Typnamen, zwei Handler-Pakete mit einem `Response` lassen die Registrierung panicken; `adtcheckrun.Response` heißt deshalb `CheckRunResponse` (und `Request`/`adtdiscovery.Response` entsprechend `CheckRunRequest`/`DiscoveryResponse`).
- **Optionaler Scope-Check auf `/api`** (Issue [#166](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/166), Option C) — `XSUAA_REQUIRED_SCOPE` (qualifizierter Scope, z. B. `go-btp-mwe!t1234.User`); **leer heißt aus, und aus ist der Standard** (auch im eigenen Deploy; dort bleibt die Variable leer). Gesetzt, sitzt `ginpingo.RequireScope` direkt hinter der JWT-Middleware (`apiGuard` in `cmd/server/main.go`), vor allem anderen, Dokument und Docs-Seite eingeschlossen; `Test_buildRouter_ScopeGateCoversEveryAPIRoute` läuft über die echte Routentabelle. `xs-security.json` bekommt `"authorities": ["$XSAPPNAME.User"]`, damit der `client_credentials`-Token der Instanz den Scope trägt (nach `cf update-service` bzw. Redeploy). Der Rat, Nicht-JSON-Routen auf `r.Group("/api", authMW)` zu legen, war falsch geworden: eine Geschwistergruppe erbt nichts und hätte den Scope-Check nicht; jetzt `authChain(authMW, requiredScope)`. Die Messungen der Downstream-Produkte stehen im README mit Datum.
- **Deploy-Matrix über Legs, mit Prüfung über Legs hinweg** (Issue [#184](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/184), zweiter Teil) — `deploy.yml` hat einen `plan`-Job vor `deploy`: der Default-Leg ist der `env:`-Block des Workflows (der eigene Deploy, unverändert), weitere Legs kommen aus der Repository-Variable `EXTRA_DEPLOYMENTS` (JSON-Array, nur Klartextwerte). `.github/scripts/plan-deployments.sh` prüft vor jedem `cf auth` Form und Kollisionen über Legs hinweg (gleicher App-Name überschreibt eine App, gleiche Destination vergleicht ein System mit sich selbst, App-Name gleich dem Approuter `<host>-web` eines anderen Legs); das Produkt-Vorbild hat diese Prüfung nicht. `plan-deployments.test.sh` plant jeden Fehler ein und läuft in `product-guards.yml`. Alle Legs binden die Service-Instanzen aus `manifest.yml`, also teilen sie sich eine XSUAA-Instanz. Gemessen sind nur das Planungsskript und sein Selbsttest (lokal, bash und jq); die `fromJSON`-Matrix und die Job-`env`-Überschreibungen sind aus der GitHub-Dokumentation abgeleitet und laufen erstmals beim nächsten Release.
- **Deploy-Matrix über Legs, mit Prüfung über Legs hinweg** (Issue [#184](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/184), zweiter Teil) — `deploy.yml` hat einen `plan`-Job vor `deploy`: der Default-Leg ist der `env:`-Block des Workflows (der eigene Deploy, unverändert), weitere Legs kommen aus der Repository-Variable `EXTRA_DEPLOYMENTS` (JSON-Array, nur Klartextwerte). `.github/scripts/plan-deployments.sh` prüft vor jedem `cf auth` Form und Kollisionen über Legs hinweg (gleicher App-Name überschreibt eine App, gleiche Destination vergleicht ein System mit sich selbst, App-Name gleich dem Approuter `<host>-web` eines anderen Legs); das Produkt-Vorbild hat diese Prüfung nicht. `plan-deployments.test.sh` plant jeden Fehler ein und läuft in `product-guards.yml`. Alle Legs binden die Service-Instanzen aus `manifest.yml`, also teilen sie sich eine XSUAA-Instanz. Die Matrix selbst ist bislang nur mit dem einen Default-Leg gelaufen.
- **Release-Assets** (Issue [#184](https://github.com/Hochfrequenz/go-sap-btp-cf-template/issues/184), dritter Teil) — `.github/workflows/release-assets.yml` hängt bei jedem veröffentlichten Release `server` (statisches linux/amd64-Binary), `manifest.yml`, `xs-security.json`, `vars.example.yml` und `SHA256SUMS` an; `cf push` braucht dann weder Go noch einen Checkout. `SHA256SUMS` liegt im selben Release wie die Dateien und erkennt Beschädigung, keine Manipulation. Das Binary baut dasselbe Skript wie der Deploy (`.github/scripts/build-binary.sh`, aus `deploy.yml` herausgezogen), damit die beiden Builds nicht auseinanderlaufen; `template-guards.yml` baut und sammelt die Assets bei jedem PR. Der Workflow selbst läuft erst beim Release.

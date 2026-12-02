# HSP-Ring

Ring-Plugin für HomeSphere (**inoffiziell**). Es bindet Ring-Türklingeln, -Kameras und -Gongs über die Cloud-Schnittstelle an, die auch die
Ring-App nutzt. Plugin-ID: `ring`.

> **Inoffiziell:** Ring bietet keine unterstützte Schnittstelle für Dritte. Das Plugin ist eine eigene Implementierung nach dem
> öffentlich beschriebenen Verhalten der App-Schnittstelle (Anmeldung per OAuth mit Bestätigungscode, REST-Abfragen). Ring kann sie
> jederzeit ändern oder Anmeldungen begrenzen; die Nutzung geschieht auf eigene Verantwortung.

## Was es kann

Je Gerät aus dem Konto legt das Plugin ein HomeSphere-Gerät an:

| Funktion | Art | Gilt für |
|---|---|---|
| **Online** | Binärsensor (Konnektivität) | alle |
| **Batterie** | Sensor (%) | Geräte mit Akku |
| **WLAN-Signal** (dBm) | Sensor, Diagnose (standardmäßig deaktiviert) | alle |
| **Klingeln** | Ereignis (`press`) | Türklingeln |
| **Bewegung** | Ereignis (`motion`) | Türklingeln, Kameras |
| **Kamera** | Standbild (Snapshot) | Türklingeln, Kameras |
| **Licht** | Schalter | Kameras mit Flutlicht/Spotlight |
| **Sirene** | Schalter (30 s) | Kameras mit Sirene |
| **Klingelton abspielen** | Taste | Gongs |

Die Namen folgen der Systemsprache (de/en). Ereignisse kommen durch Abfrage der aktiven „Dings“ (alle 5 s, einstellbar 3–60 s);
Gerätezustand, Akku und Online-Status alle 60 s (30–3600 s), das WLAN-Signal alle 5 Minuten.

## Geräte hinzufügen

**Verwaltung → Geräte & Dienste → Integrationen → Gerät hinzufügen → „Ring-Geräte hinzufügen“:**

1. E-Mail-Adresse und Passwort des Ring-Kontos eingeben, **Anmelden**.
2. Ring verlangt einen Bestätigungscode (SMS oder Authenticator-App); eingeben, **Bestätigen**.
3. Die Geräte des Kontos erscheinen als Liste: **Alle hinzufügen** oder einzelne ankreuzen. Nichts muss getippt werden.

Mehrere Konten sind möglich. Weitere Geräte eines schon verbundenen Kontos lassen sich ohne neue Anmeldung hinzufügen („Bereits verbundene
Konten → Geräte anzeigen“). Die Übersicht (Seite **Ring**) listet Konten und Geräte nach Name; **Entfernen** nimmt ein Gerät (oder das
Konto mit allen Geräten) wieder heraus.

## Sicherheit

- Das **Passwort** wird nur für die Anmeldung verwendet. Es wird weder gespeichert noch protokolliert noch zurückgegeben; im Speicher
  bleibt es nur zwischen Anmeldung und Bestätigungscode (höchstens 10 Minuten) und wird nach erfolgreicher Anmeldung gelöscht.
- Gespeichert wird nur das **Refresh-Token** (Ring dreht es bei jeder Erneuerung weiter) in `accounts.json` im Datenverzeichnis des
  Plugins, atomar geschrieben, Modus 0600, zusammen mit E-Mail-Adresse, einer zufälligen Hardware-ID und den gewählten Geräten. Tokens
  erscheinen nie in Logs, Fehlern, Zuständen oder Aktionsergebnissen.
- HTTP: Zeitlimit je Anfrage, Größenlimit der Antworten, TLS-Prüfung an, keine Weiterleitungen (das Token verlässt nie den Ring-Host).
- Läuft die Anmeldung ab oder wird sie widerrufen (z. B. Passwortwechsel), werden die Geräte „nicht verfügbar“ mit Hinweis; das Konto muss
  über „Gerät hinzufügen“ neu verbunden werden.

## Geprüft und angenommen

**Getestet** (nur gegen lokale Fakes, nie gegen Ring): Anmeldung mit und ohne Bestätigungscode, falsches Passwort/Code, Ratenbegrenzung,
Token-Erneuerung samt Rotation und Speicherung, Gerätezuordnung, Ereignisse, Befehle, Snapshot, Ausfall/Wiederkehr (je Zustandswechsel
eine Warnung), Hinzufügen/Entfernen/Neustart, Sandbox-Regeln der Seiten, Übersetzungen.

**Nicht gegen echte Ring-Geräte oder die echte Cloud geprüft.** Aus dem Gedächtnis des beschriebenen Verhaltens angenommen: die
Endpunkte (`/oauth/token`, `/clients_api/ring_devices`, `dings/active`, `…/health`, Licht/Sirene/Gong, `snapshots/update_all` und
`snapshots/image/<id>`), die Felder der Antworten und die Erkennung von Licht/Sirene über `led_status`/`siren_status`. Abweichungen zeigen
sich als fehlende Fähigkeiten oder Fehler „Ring nicht erreichbar“.

## Grenzen

- **Kein Live-Video.** Ring liefert Video über WebRTC mit eigener Signalisierung; das lässt sich nicht einfach an die Stream-Schnittstelle
  des Kerns anbinden. Es gibt Standbilder (Snapshot); auf Akku-Geräten und ohne Ring-Abo können sie fehlen oder alt sein.
- **Alarmanlage (Ring Alarm, Basisstation)** ist nicht unterstützt (braucht eine WebSocket-Verbindung).
- Ereignisse haben bis zu das Abfrageintervall Verzögerung; sehr kurze Bewegungen zwischen zwei Abfragen können fehlen.
- Neue Geräte im Konto werden nicht selbst übernommen, sondern über „Gerät hinzufügen“.

## Docker

Das Plugin braucht nur ausgehende HTTPS-Verbindungen zu `oauth.ring.com` und `api.ring.com`; Host-Netzwerk ist nicht nötig.

## Installation

In HomeSphere unter **Verwaltung → Erweiterungen → Plugins → Von GitHub installieren** die Repo-URL
`https://github.com/Code-Sphere-Development/HSP-Ring` eintragen (Pakete für linux/amd64, linux/arm64, darwin/arm64; nicht signiert).

## Entwicklung

`make build`, `go test ./...`, `make check SMARTHOME=<pfad/zu/smarthome>`, `make package`.

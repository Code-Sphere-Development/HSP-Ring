# HSP-Ring

Ring-Plugin für HomeSphere (**inoffiziell**). Es bindet Ring-Türklingeln, -Kameras, -Gongs und die Ring Intercom über die Cloud-Schnittstelle an, die auch die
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
| **Tür öffnen** | Taste (`press`) | Intercom |
| **Es hat geklingelt** | Ereignis (`press`), als Automations-Auslöser nutzbar | Intercom |
| **Letztes Klingeln** | Sensor (Zeitstempel) | Intercom |
| **Firmware** | Sensor, Diagnose (standardmäßig deaktiviert) | Intercom |
| **Klingel-Lautstärke** | Regler 0–8 (schreibbar) | Intercom, wenn Ring `settings.doorbell_volume` liefert |
| **Mikrofon-Lautstärke** | Regler 0–11 (schreibbar) | Intercom, wenn Ring `settings.mic_volume` liefert |
| **Sprach-Lautstärke** | Regler 0–11 (schreibbar) | Intercom, wenn Ring `settings.voice_volume` liefert |
| **Öffnungsdauer** | Sensor (s), nur lesen | Intercom, aus `settings.intercom_settings.config` (`analog.unlock_duration`) |
| **WLAN-Qualität** | Sensor (gut/mittel/schlecht), Diagnose (standardmäßig deaktiviert) | Intercom, aus dem Health-Endpunkt (`latest_signal_category` oder `wifi_signal_category`) |
| **Ring-Abo** | Binärsensor, Diagnose (standardmäßig deaktiviert) | Intercom, aus `features.show_recordings` |

Eine Fähigkeit entsteht nur, wenn Ring das Feld wirklich liefert; fehlt es, gibt es sie nicht. Alle Fähigkeiten tragen eine **Gruppe** für die
Geräteseite (Status, Ereignisse, Aktionen, Kamera, Einstellungen, Diagnose); hervorgehoben werden „Letztes Klingeln“ und die Batterie.

Die Namen folgen der Systemsprache (de/en). Ereignisse kommen durch Abfrage der aktiven „Dings“ (alle 5 s, einstellbar 3–60 s);
Gerätezustand, Akku und Online-Status alle 60 s (30–3600 s), das WLAN-Signal alle 5 Minuten.

## Ring Intercom

Die Ring Intercom (Nachrüstgerät für Haus-Gegensprechanlagen, Typ `intercom_handset_audio`/`intercom_handset_video`, in der Geräteliste
unter „other“) wird mit den anderen Geräten über „Gerät hinzufügen“ übernommen.

- **Tür öffnen** ist eine **Taste**, kein Schloss: Der Türöffner ist ein kurzer Impuls ohne Zustand. Ein Schloss müsste „verriegelt/entriegelt“
  anzeigen und ein automatisches Wiederverriegeln kennen, was die Cloud nicht liefert; eine Taste sagt ehrlich, dass nur ein Impuls gesendet
  wird. Der Befehl ist eine Geräte-RPC (`PUT https://api.ring.com/commands/v1/devices/<id>/device_rpc`, JSON-RPC-Methode `unlock_door`,
  Tür 0, Benutzer 0) und wird bei bekannt offline stehendem Gerät nicht gesendet. Die Taste ist als **sicherheitsrelevant** markiert: Ab Kern v0.8.5
  verlangt HomeSphere vor jedem Druck eine Bestätigung (wie bei Schlössern); in älteren Kernen dies unter Verwaltung → Geräte → Fähigkeit
  von Hand einschalten (dort lässt sich zusätzlich eine PIN verlangen). In Automationen und Dashboards sollte die Taste nur mit
  Bestätigung bzw. bewusst vergebenen Rechten benutzt werden.
- **Klingeln:** Die offizielle App bekommt Intercom-Klingeln per Push (Firebase Cloud Messaging), den das Plugin nicht implementiert. Ersatz:
  alle `event_seconds` (Standard 5 s) liest das Plugin den **Ereignisverlauf** des Geräts (`GET …/doorbots/<id>/history`, Art `ding`) und
  zusätzlich `dings/active`; beide teilen sich eine Entdoppelung über die Ereignis-ID. Der erste Abruf nach dem Start (und Einträge, die
  älter als 10 Minuten sind) lösen kein Ereignis aus; sie setzen nur „Letztes Klingeln“. Zusätzlich meldet das Plugin das Konto einmalig für
  die Klingel-Ereignisse des Geräts an (`POST …/doorbots/<id>/subscribe`), falls es dort nicht schon angemeldet ist – wie die Referenz.
- **Batterie/Online/Firmware** kommen aus der Geräteliste (`battery_life`, `alerts.connection`, `firmware_version`). Die Intercom hängt meist an
  der Anlage; ohne `battery_life` gibt es keinen Batteriesensor.
- **Lautstärken** werden bei Ring geschrieben: die Klingel-Lautstärke als Formular-Parameter
  (`PUT …/clients_api/doorbots/<id>`, `doorbot[settings][doorbell_volume]=<0–8>`), Mikrofon- und Sprach-Lautstärke als JSON
  (`PATCH …/devices/v1/devices/<id>/settings`, `{"volume_settings":{"mic_volume":<0–11>}}`, ebenso `voice_volume`). Werte außerhalb des
  Bereichs oder keine ganze Zahl lehnt das Plugin mit `invalid_args` ab, ohne Ring zu fragen. Nach dem Schreiben meldet es den geschriebenen Wert
  und liest das Gerät sofort neu: hat Ring den Wert ignoriert, steht gleich wieder der echte Wert da.
- **Öffnungsdauer** liest das Plugin nur; Ring liefert die Konfiguration als JSON-Text, ein kaputter Text ergibt keine Fähigkeit.
- **Tür wurde geöffnet** gibt es erst mit dem Push-Kanal (FCM), den das Plugin noch nicht hat; bis dahin meldet die Intercom nur Klingeln aus dem Verlauf.
- **Kein Gegensprechen:** Audio zur Intercom (Sprechen und Hören) ist nicht möglich; auch `ring-client-api` kann für Intercoms kein Audio.

**Nichts davon ist gegen eine echte Intercom geprüft.** Angenommen nach `ring-client-api` (MIT, `ring-intercom.ts`): Gerätetyp, RPC-Pfad und
-Body, Subscribe-Aufruf. Reine Annahme (nicht aus der Referenz): dass der Verlaufs-Endpunkt `doorbots/<id>/history` für Intercoms Klingeln
(`kind: ding`, `created_at`) liefert und dass `dings/active` sie ebenfalls enthalten kann. Fehlen die Einträge, kommt kein Klingel-Ereignis; Tür
öffnen funktioniert davon unabhängig.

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
Token-Erneuerung samt Rotation und Speicherung, Gerätezuordnung, Ereignisse, Befehle, Snapshot, Intercom (Zuordnung, Entriegelungs-RPC samt Fehlerzweigen, Klingel-Entdoppelung aus Verlauf und `dings/active`, Batterie, Offline), Ausfall/Wiederkehr (je Zustandswechsel
eine Warnung), Hinzufügen/Entfernen/Neustart, Sandbox-Regeln der Seiten, Übersetzungen.

**Nicht gegen echte Ring-Geräte oder die echte Cloud geprüft.** Aus dem Gedächtnis des beschriebenen Verhaltens angenommen: die
Endpunkte (`/oauth/token`, `/clients_api/ring_devices`, `dings/active`, `…/health`, Licht/Sirene/Gong, `snapshots/update_all` und
`snapshots/image/<id>`), die Felder der Antworten und die Erkennung von Licht/Sirene über `led_status`/`siren_status`. Abweichungen zeigen
sich als fehlende Fähigkeiten oder Fehler „Ring nicht erreichbar“.

## Grenzen

- **Kein Live-Video.** Ring liefert Video über WebRTC mit eigener Signalisierung; das lässt sich nicht einfach an die Stream-Schnittstelle
  des Kerns anbinden. Es gibt Standbilder (Snapshot); auf Akku-Geräten und ohne Ring-Abo können sie fehlen oder alt sein.
- **Alarmanlage (Ring Alarm, Basisstation)** ist nicht unterstützt (braucht eine WebSocket-Verbindung).
- Intercom-Klingeln kommen nur über die Verlaufsabfrage (kein Push); sie haben bis zu das Abfrageintervall Verzögerung. Ereignisse haben bis zu das Abfrageintervall Verzögerung; sehr kurze Bewegungen zwischen zwei Abfragen können fehlen.
- Neue Geräte im Konto werden nicht selbst übernommen, sondern über „Gerät hinzufügen“.

## Docker

Das Plugin braucht nur ausgehende HTTPS-Verbindungen zu `oauth.ring.com` und `api.ring.com`; Host-Netzwerk ist nicht nötig.

## Installation

In HomeSphere unter **Verwaltung → Erweiterungen → Plugins → Von GitHub installieren** die Repo-URL
`https://github.com/Code-Sphere-Development/HSP-Ring` eintragen (Pakete für linux/amd64, linux/arm64, darwin/arm64; nicht signiert).

## Entwicklung

`make build`, `go test ./...`, `make check SMARTHOME=<pfad/zu/smarthome>`, `make package`.

## Logo

Das Logo (`plugin/ui/logo.svg`) stammt von [Simple Icons](https://simpleicons.org) (CC0). Die Marke gehört ihrem jeweiligen Inhaber; die Nutzung des Logos bedeutet keine Verbindung zum Inhaber.

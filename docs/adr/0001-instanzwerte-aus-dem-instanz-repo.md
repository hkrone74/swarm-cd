# ADR 0001 — Instanzwerte aus dem Instanz-Repo, Stacks von einem Tag

**Status:** angenommen, 28.12.2026 — Redmine #865, Untersuchung #862; ergänzt 30.12.2026 um
Punkt 6 — Redmine #866
**Konzept:** http://redmine.ssk.internal/projects/board/wiki/Plattform-Bausteine, Grundsatz 1, *H7 Werte und Secrets*, *P3 Ausrollen*
**Datenschutzrelevanz:** keine

## Kontext

Nach dem Konzept sind Stack-Dateien in allen Instanzen gleich (Grundsatz 1). Was sich je Site
oder Cluster unterscheidet, etwa Domains, Empfänger von Alarmen oder Secret-Namen, steht in
einer `values`-Datei im Instanz-Repo der Site. Die Stack-Dateien kommen aus dem Produkt-Repo,
und zwar von einem Tag statt von `main`.

Der Fork konnte das nicht. Er checkte nur `refs/remotes/origin/<branch>` aus, las
`values_file` nur aus demselben Repo wie die Stack-Datei und setzte die Werte nur in die
Compose-Datei ein, nicht in `file:`-Configs. Ein fehlender Wert wurde stillschweigend zu
`<no value>`, und eine kaputte `values`-Datei fiel nicht auf.

#862 hat die Erweiterung in einem Wegwerf-Swarm erprobt (`pruefstand/pruefen-862.sh`).

Dazu kam, dass swarm-cd `stacks.yaml` nur beim Start las. Die Datei ist eine Swarm-Config mit
handgezähltem Namen. Jeder neue Tag eines Stacks hieß deshalb: `tag` ändern, Config-Namen
hochzählen, `cd` von Hand ausrollen. Renovate konnte Tags nicht hochziehen, ohne dass ein
Mensch nachrollt.

## Entscheidung

1. **Ein Stack folgt einem Branch oder einem Tag** (`branch` oder `tag` in `stacks.yaml`,
   genau eins davon). swarm-cd holt in jeder Runde alle Branches und Tags, Tags mit force,
   und checkt den aufgelösten Commit aus. Annotierte Tags werden auf ihren Commit aufgelöst,
   ein verschobener Tag wird nachgezogen.
2. **`values` können aus einem anderen Repo kommen** (`values_repo`, `values_branch`,
   Vorgabe `main`). swarm-cd holt jedes Values-Repo einmal je Runde, bevor die Worker
   beginnen, und liest die Dateien aus dem Commit, ohne den Worktree anzufassen. Stacks an
   einem gemeinsamen Instanz-Repo laufen damit parallel und sehen in einer Runde denselben
   Stand. Die Revision eines Stacks lautet `<stack-commit>+<values-commit>`.
3. **`file:`-Configs werden nur auf Markierung gerendert**, mit `x-values: true` oder
   `x-values: {delims: [open, close]}`, und zwar vor `auto_rotate`. Damit geht der gerenderte
   Inhalt in die Prüfsumme ein, und eine geänderte Config bekommt von selbst einen neuen
   Namen. Den Schlüssel entfernt swarm-cd vor dem Deploy.
4. **Secrets sind `external`, ihr Name ist ein Wert** (`name: "{{ .Values.secrets.… }}"`).
   Erneuert wird ein Secret, indem man es unter neuem Namen anlegt und den Namen in `values`
   ändert. swarm-cd selbst rendert keine `file:`-Secrets.
5. **Ein fehlender Wert ist ein Fehler** (`missingkey=error`), ebenso eine `values`-Datei, die
   sich nicht lesen oder parsen lässt. Der Stack läuft im alten Stand weiter, und
   `swarmcd_stack_failing` zeigt den Fehler.
6. **`stacks.yaml` kann aus einem Repo kommen** (`stacks_from` in `config.yaml`: `repo`,
   `branch`, Vorgabe `main`, `file`). swarm-cd liest die Datei zu Beginn jeder Runde aus dem
   Commit, ohne den Worktree anzufassen, und gleicht sie mit den verwalteten Stacks ab. Ein
   neuer Eintrag kommt dazu, ein geänderter gilt ab dieser Runde. Ein gestrichener wird nicht
   mehr verwaltet, läuft aber im Swarm weiter. `stacks_from` und `stacks.yaml` bzw. `stacks:`
   schließen sich aus. Geprüft wird **je Eintrag**: Ein ungültiger Eintrag behält seinen letzten
   gültigen Stand, die übrigen gelten. Ist die ganze Datei kaputt, bleibt der letzte gültige
   Satz. Beides zeigt `swarmcd_stacks_file_failing`. `config.yaml` und `repos.yaml` bleiben fest.
   Ist das Repo mit `stacks.yaml` zugleich Values-Repo, wird es einmal je Runde geholt.

## Verworfen

- **Alle `file:`-Configs rendern.** Regeldateien von Prometheus, `alertmanager.yml`, die
  Alloy-Konfigurationen und Grafana-Dashboards enthalten eigene `{{ }}` und brächen daran.
  Deshalb die Markierung, und für Dateien, die beides brauchen, andere Trennzeichen.
- **Values-Repo je Stack sperren** (so der Prototyp in #862). Holen alle Stacks eines Clusters
  ihre Werte aus demselben Repo, laufen sie damit nacheinander, und `concurrency` ist
  wirkungslos.
- **Mehrere Stack-Dateien je Stack**, um Instanzunterschiede abzubilden: mit `values` unnötig.
- **sops:** Secrets bleiben im Vault und kommen als Swarm-Secrets.
- **Die ganze `stacks.yaml` verwerfen, sobald ein Eintrag ungültig ist.** Das ist einfacher,
  aber dann hält ein Tippfehler in einem Stack auch den Versionssprung aller anderen auf.
  Deshalb wird je Eintrag geprüft. Ganz verworfen wird die Datei nur, wenn sie sich nicht lesen
  oder als YAML-Map parsen lässt.
- **Gestrichene Stacks aus dem Swarm entfernen.** Ein versehentlich gelöschter Eintrag nähme
  sonst den Dienst mit. Wie bisher beim Streichen aus `stacks.yaml` entfernt man den Stack von
  Hand.
- **Auch `repos.yaml` und `config.yaml` aus dem Repo lesen.** Sie tragen Zugangsdaten und die
  Einstellungen des Dienstes selbst, darunter `stacks_from`. Ein neues Repo braucht deshalb
  weiterhin ein Neu-Ausrollen von `cd`.

## Folgen

- Ein Fehler im Instanz-Repo trifft alle Stacks, die daraus lesen, auf einmal. Sie laufen im
  alten Stand weiter.
- Mit `values_file` ist die ganze Compose-Datei eine Vorlage, Kommentare eingeschlossen. Ein
  `{{` in einem Kommentar oder ein Swarm-Platzhalter wie `{{.Node.Hostname}}` muss maskiert
  werden (`{{"{{"}}`).
- `auto_rotate` legt neue Configs an und räumt alte nicht ab. Mit `values` geschieht das
  häufiger. Alte Configs und Secrets entfernt man von Hand.
- Ohne `stacks_from` liest swarm-cd `stacks.yaml` nur beim Start, ein neuer Tag wirkt dann erst
  nach einem Neustart. Mit `stacks_from` ist ein neuer Tag ein Commit im Instanz-Repo, und
  Renovate kann ihn vorschlagen.
- Mit `stacks_from` startet swarm-cd ohne Stacks und bekommt sie mit der ersten Runde. Ist das
  Repo dann nicht erreichbar, verwaltet swarm-cd bis zur nächsten erfolgreichen Runde nichts.
  Mit `deploy_only_on_change` und `state_file` rollt ein Neustart nichts neu aus.
- Ein gestrichener Stack läuft unbeobachtet weiter, bis ihn jemand mit `docker stack rm`
  entfernt. Das Log nennt ihn einmal, in der Runde, in der er verschwindet.
- Stacks ohne `tag` und `values_repo` verhalten sich wie zuvor. Ausnahme: Ein fehlender Wert
  in einer `values_file` war bisher `<no value>` und ist jetzt ein Fehler.

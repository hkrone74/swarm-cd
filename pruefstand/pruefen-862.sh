#!/bin/sh
# Prüfstand für Redmine #862/#865: Tag als Ref, values aus einem zweiten Repo, Einsetzen in
# file:-Configs vor auto_rotate (auch mit eigenen Trennzeichen), Secret-Name als Wert, zwei
# Stacks an einem Instanz-Repo. Läuft IM Wegwerf-Swarm (docker:dind),
# aufgerufen von start.sh:
#
#   SKRIPT=pruefen-862.sh pruefstand/start.sh
#
# Zwei Repos wie in [[board:Plattform-Bausteine]]: `produkt` trägt Stack-Datei und Configs und
# wird über Tags ausgerollt, `instanz` trägt die values des Clusters auf main.
set -u
ABBILD=${1:?Abbild von swarm-cd fehlt}
INTERVALL=10
FEHLER=0
PRODUKT=/work/produkt
INSTANZ=/work/instanz
CONF=/srv/scd/conf

log() { printf '\n== %s\n' "$*"; }
ok() { printf 'BESTANDEN      %s\n' "$*"; }
nok() { printf 'NICHT BESTANDEN %s\n' "$*"; FEHLER=$((FEHLER + 1)); }
warte() {
  t=$1; shift
  while [ "$t" -gt 0 ]; do "$@" >/dev/null 2>&1 && return 0; sleep 2; t=$((t - 2)); done
  return 1
}
metrik() { curl -sf localhost:8080/metrics | awk -v m="$1" '$1 == m {print $2}'; }
ist() { [ "$(metrik "$1")" = "$2" ]; }
deploys() { metrik "swarmcd_stack_deploys_total{stack=\"$1\"}"; }
revision() { curl -sf localhost:8080/metrics | sed -n "s/^swarmcd_stack_deployed_info{revision=\"\([^\"]*\)\",stack=\"$1\"} 1/\1/p"; }
ausgerollt() { [ "$(revision "$1")" = "$2" ]; }
# Revision der letzten Prüfung (auch ohne Ausrollen), aus /stacks
geprueft() { curl -sf localhost:8080/stacks | grep -o "\"Name\":\"$1\"[^}]*" | sed 's/.*"Revision":"\([^"]*\)".*/\1/'; }
runde() {
  a=$(metrik "swarmcd_stack_last_check_timestamp_seconds{stack=\"$1\"}"); i=0
  while [ $i -lt 30 ]; do
    sleep 2; ist "swarmcd_stack_last_check_timestamp_seconds{stack=\"$1\"}" "$a" || return 0; i=$((i + 1))
  done
  return 1
}
aufgaben() { docker service ps "$1" -q --filter desired-state=running; }
laeuft() { [ -n "$(aufgaben "$1")" ]; }
container() { docker ps -q -f name="$1". | head -1; }
liest() { c=$(container "$1") && [ -n "$c" ] && docker exec "$c" cat "$2" 2>/dev/null | grep -q "$3"; }
env_hat() { docker service inspect "$1" --format '{{.Spec.TaskTemplate.ContainerSpec.Env}}' | grep -q "$2"; }
config_name() { docker service inspect "$1" --format '{{range .Spec.TaskTemplate.ContainerSpec.Configs}}{{.ConfigName}} {{end}}'; }
secret_name() { docker service inspect "$1" --format '{{range .Spec.TaskTemplate.ContainerSpec.Secrets}}{{.SecretName}} {{end}}'; }
kurz() { (cd "$1" && git rev-parse --short=8 HEAD); }
commit() { (cd "$1" && git add -A && git commit -qm "$2" && git push -q origin main) && kurz "$1"; }
# Tag-Commit, auf den ein Tag zeigt (annotierte Tags auf ihren Commit)
tagcommit() { (cd $PRODUKT && git rev-parse --short=8 "$1^{commit}"); }
# swarm-cd liest stacks.yaml nur beim Start: neue Konfiguration heißt Neustart des Dienstes
neustart() { docker service update -q --force swarm-cd </dev/null >/dev/null; warte 60 curl -sf localhost:8080/metrics; }

# --- Aufbau -----------------------------------------------------------------------------------
log "Aufbau"
docker network create -d overlay --attachable scd >/dev/null 2>&1
docker service create -d -q --name registry -p 5000:5000 registry:2 </dev/null >/dev/null
warte 60 curl -sf localhost:5000/v2/ || { echo "Registry kommt nicht hoch"; exit 2; }
if docker image inspect "$ABBILD" >/dev/null 2>&1; then
  docker tag "$ABBILD" localhost:5000/swarm-cd:pruefstand
  docker push -q localhost:5000/swarm-cd:pruefstand >/dev/null
  ABBILD=localhost:5000/swarm-cd:pruefstand
fi
echo "swarm-cd: $ABBILD"

mkdir -p /b/gith
cat > /b/gith/lighttpd.conf <<'EOF'
server.document-root = "/srv/git"
server.port = 80
server.modules = ("mod_cgi", "mod_alias", "mod_setenv")
alias.url = ("/git/" => "/usr/libexec/git-core/git-http-backend/")
setenv.add-environment = ("GIT_PROJECT_ROOT" => "/srv/git", "GIT_HTTP_EXPORT_ALL" => "1")
cgi.assign = ("" => "")
EOF
cat > /b/gith/Dockerfile <<'EOF'
FROM alpine:3.22
RUN apk add --no-cache git git-daemon lighttpd && git config --system --add safe.directory '*'
COPY lighttpd.conf /etc/lighttpd/lighttpd.conf
CMD ["lighttpd", "-D", "-f", "/etc/lighttpd/lighttpd.conf"]
EOF
docker build -q -t localhost:5000/gith /b/gith >/dev/null && docker push -q localhost:5000/gith >/dev/null
docker pull -q busybox:1.37 >/dev/null

mkdir -p /srv/git
git init -q --bare -b main /srv/git/produkt.git
git init -q --bare -b main /srv/git/instanz.git
docker service create -d -q --name git --network scd \
  --mount type=bind,src=/srv/git,dst=/srv/git localhost:5000/gith </dev/null >/dev/null

git config --global user.email pruefstand@example.invalid
git config --global user.name pruefstand
git config --global --add safe.directory '*'
mkdir -p /work
git clone -q /srv/git/produkt.git $PRODUKT 2>/dev/null
git clone -q /srv/git/instanz.git $INSTANZ 2>/dev/null

# Produkt: eine Stack-Datei für alle Instanzen. gruss.txt ist eine Vorlage (x-values),
# regeln.yml enthält eigene {{ }} und bleibt unberührt. Das Secret ist external, sein Name ein Wert.
mkdir -p $PRODUKT/st
cat > $PRODUKT/st/app.yml <<'EOF'
services:
  app:
    image: busybox:1.37
    command: ["sleep", "infinity"]
    environment:
      SITE: "{{ .Values.site }}"
      PRODUKT_STAND: "1"
    configs:
      - source: gruss
        target: /gruss.txt
      - source: regeln
        target: /regeln.yml
    secrets:
      - source: token
        target: token
configs:
  gruss:
    file: ./gruss.txt
    x-values: true
  regeln:
    file: ./regeln.yml
secrets:
  token:
    external: true
    name: "{{ .Values.secrets.token }}"
EOF
printf 'Gruss an {{ .Values.site }}: {{ .Values.gruss }}\n' > $PRODUKT/st/gruss.txt
# zweiter Stack am selben Instanz-Repo; seine Config hat eigene {{ }} und nimmt [[ ]] für Werte
cat > $PRODUKT/st/neben.yml <<'NEBEN'
services:
  neben:
    image: busybox:1.37
    command: ["sleep", "infinity"]
    environment:
      SITE: "{{ .Values.site }}"
    configs:
      - source: alarm
        target: /alarm.yml
configs:
  alarm:
    file: ./alarm.yml
    x-values:
      delims: ["[[", "]]"]
NEBEN
printf "to: '[[ .Values.mail ]]'\ntext: '{{ .CommonLabels.alertname }}'\n" > $PRODUKT/st/alarm.yml
printf "summary: '{{ \$labels.instance }} ist weg'\n" > $PRODUKT/st/regeln.yml
commit $PRODUKT "v1.0.0" >/dev/null
(cd $PRODUKT && git tag v1.0.0 && git push -q origin v1.0.0)
V100=$(tagcommit v1.0.0)

mkdir -p $INSTANZ/cluster
cat > $INSTANZ/cluster/values.yaml <<'EOF'
site: ssk
gruss: hallo
mail: betrieb@example.invalid
secrets:
  token: app_token_a
EOF
echo "Instanz-Repo" > $INSTANZ/README.md
INST=$(commit $INSTANZ "values")

printf 'geheim-a' | docker secret create app_token_a - >/dev/null
printf 'geheim-b' | docker secret create app_token_b - >/dev/null

mkdir -p $CONF
cat > $CONF/config.yaml <<EOF
update_interval: $INTERVALL
concurrency: 2
auto_rotate: true
always_pull_containers: false
deploy_only_on_change: true
state_file: /data/state.json
repos_path: /data/repos
EOF
cat > $CONF/repos.yaml <<'EOF'
produkt:
  url: http://git/git/produkt.git
instanz:
  url: http://git/git/instanz.git
EOF
stacks() {  # stacks <tag>
  cat > $CONF/stacks.yaml <<EOF
app:
  repo: produkt
  tag: $1
  compose_file: st/app.yml
  values_repo: instanz
  values_file: cluster/values.yaml
neben:
  repo: produkt
  tag: $1
  compose_file: st/neben.yml
  values_repo: instanz
  values_file: cluster/values.yaml
EOF
}
stacks v1.0.0
docker service create -d -q --name swarm-cd --network scd -p 8080:8080 \
  --mount type=bind,src=/var/run/docker.sock,dst=/var/run/docker.sock \
  --mount type=bind,src=$CONF,dst=/conf \
  --mount type=volume,src=scd_data,dst=/data \
  -e CONFIGS_PATH=/conf -e LOG_LEVEL=debug "$ABBILD" </dev/null >/dev/null

# --- 1: Tag als Ref ----------------------------------------------------------------------------
log "1 · Stack von Tag v1.0.0, values aus dem Instanz-Repo"
if warte 120 ausgerollt app "$V100+$INST" && warte 60 laeuft app_app; then
  ok "app ausgerollt mit Revision $V100+$INST (Produkt-Tag + Instanz-Commit)"
else
  nok "app nicht ausgerollt; Revision: '$(revision app)'"; docker service logs --raw --tail 30 swarm-cd; exit 2
fi
if env_hat app_app SITE=ssk && warte 30 liest app_app /gruss.txt "Gruss an ssk: hallo"; then
  ok "Compose und file:-Config gerendert: SITE=ssk, /gruss.txt = 'Gruss an ssk: hallo'"
else
  nok "Werte fehlen im Dienst"
fi
if liest app_app /regeln.yml 'instance }} ist weg'; then
  ok "unmarkierte Config regeln.yml bleibt wörtlich ({{ \$labels.instance }})"
else
  nok "regeln.yml verändert"
fi
if liest app_app /run/secrets/token geheim-a && [ "$(secret_name app_app)" = "app_token_a " ]; then
  ok "external Secret app_token_a (Name aus values) eingehängt, Inhalt geheim-a"
else
  nok "Secret: '$(secret_name app_app)'"
fi

log "2 · Commit auf main ohne neuen Tag rollt nicht aus"
vorher=$(deploys app)
sed -i 's/PRODUKT_STAND: "1"/PRODUKT_STAND: "2"/' $PRODUKT/st/app.yml
MAIN=$(commit $PRODUKT "Arbeit auf main, noch kein Tag")
runde app; runde app
if [ "$(deploys app)" = "$vorher" ] && env_hat app_app PRODUKT_STAND=1; then
  ok "main steht auf $MAIN, app bleibt auf v1.0.0 (PRODUKT_STAND=1, deploys_total $vorher)"
else
  nok "app hat main ausgerollt"
fi

log "3 · neuer Tag v1.1.0 (annotiert): stacks.yaml ändern, swarm-cd neu starten"
(cd $PRODUKT && git tag -a v1.1.0 -m v1.1.0 && git push -q origin v1.1.0)
V110=$(tagcommit v1.1.0)
runde app
if env_hat app_app PRODUKT_STAND=1; then
  ok "Tag allein ändert nichts, solange stacks.yaml auf v1.0.0 steht"
else
  nok "v1.1.0 ohne Änderung an stacks.yaml ausgerollt"
fi
stacks v1.1.0; neustart
if warte 60 ausgerollt app "$V110+$INST" && warte 60 env_hat app_app PRODUKT_STAND=2; then
  ok "nach Neustart mit tag: v1.1.0 ausgerollt: $V110+$INST, PRODUKT_STAND=2"
else
  nok "v1.1.0 nicht ausgerollt; Revision '$(revision app)'"
fi

# --- 4: nur das Instanz-Repo ändert sich -------------------------------------------------------
log "4 · nur values ändern: neue Config, neue Task"
cfg_vorher=$(config_name app_app); task_vorher=$(aufgaben app_app)
sed -i 's/gruss: hallo/gruss: servus/' $INSTANZ/cluster/values.yaml
INST=$(commit $INSTANZ "gruss geändert")
if warte 60 ausgerollt app "$V110+$INST" && warte 60 liest app_app /gruss.txt "Gruss an ssk: servus"; then
  ok "ausgerollt mit $V110+$INST, /gruss.txt = 'servus'"
else
  nok "Wertänderung nicht angekommen"
fi
cfg_nachher=$(config_name app_app)
gruss_vorher=$(echo "$cfg_vorher" | tr ' ' '\n' | grep gruss); gruss_nachher=$(echo "$cfg_nachher" | tr ' ' '\n' | grep gruss)
regeln_vorher=$(echo "$cfg_vorher" | tr ' ' '\n' | grep regeln); regeln_nachher=$(echo "$cfg_nachher" | tr ' ' '\n' | grep regeln)
if [ "$gruss_vorher" != "$gruss_nachher" ] && [ "$regeln_vorher" = "$regeln_nachher" ] && [ "$(aufgaben app_app)" != "$task_vorher" ]; then
  ok "Config $gruss_vorher → $gruss_nachher, $regeln_nachher bleibt, neue Task"
else
  nok "Configs: $cfg_vorher → $cfg_nachher; Task $task_vorher → $(aufgaben app_app)"
fi

log "5 · Commit im Instanz-Repo, der die values nicht ändert, rollt nicht aus"
vorher=$(deploys app)
echo "mehr" >> $INSTANZ/README.md; INST2=$(commit $INSTANZ "nur README")
runde app; runde app
if [ "$(deploys app)" = "$vorher" ]; then
  ok "Instanz-Commit $INST2 ohne Wirkung auf den Stack: deploys_total bleibt $vorher (Revision bleibt $(revision app))"
else
  nok "deploys_total $vorher → $(deploys app)"
fi

# --- 6: Secret erneuern über den Namen in values -----------------------------------------------
log "6 · Secret erneuern: Name in values von app_token_a auf app_token_b"
sed -i 's/token: app_token_a/token: app_token_b/' $INSTANZ/cluster/values.yaml
INST=$(commit $INSTANZ "Secret erneuert")
if warte 60 ausgerollt app "$V110+$INST" && warte 60 liest app_app /run/secrets/token geheim-b; then
  ok "app_app hängt $(secret_name app_app)ein, liest geheim-b"
else
  nok "Secret nicht gewechselt: $(secret_name app_app)"
fi

# --- 7: fehlender Wert -------------------------------------------------------------------------
log "7 · fehlender Wert ist ein Fehler, der laufende Stand bleibt"
sed -i 's/^gruss: servus$/gruß: servus/' $INSTANZ/cluster/values.yaml
commit $INSTANZ "Tippfehler im Schlüssel" >/dev/null
if warte 60 ist 'swarmcd_stack_failing{stack="app"}' 1; then
  ok "failing = 1: $(docker service logs --raw --since 30s swarm-cd 2>&1 | grep -o 'map has no entry for key[^"]*' | head -1)"
else
  nok "kein Fehler bei fehlendem Wert"
fi
if liest app_app /gruss.txt "servus"; then ok "app läuft weiter mit dem letzten Stand"; else nok "app verändert"; fi
sed -i 's/^gruß: servus$/gruss: servus/' $INSTANZ/cluster/values.yaml
commit $INSTANZ "Tippfehler behoben" >/dev/null
warte 60 ist 'swarmcd_stack_failing{stack="app"}' 0 && ok "nach Korrektur failing = 0" || nok "failing bleibt"

# --- 8: verschobener Tag -----------------------------------------------------------------------
log "8 · Tag v1.1.0 wird verschoben (force push)"
sed -i 's/PRODUKT_STAND: "2"/PRODUKT_STAND: "3"/' $PRODUKT/st/app.yml
commit $PRODUKT "nachgeschoben" >/dev/null
(cd $PRODUKT && git tag -f -a v1.1.0 -m "v1.1.0 verschoben" && git push -q -f origin v1.1.0)
if warte 60 env_hat app_app PRODUKT_STAND=3; then
  ok "verschobener Tag wird nachgezogen (Revision $(revision app))"
else
  nok "verschobener Tag nicht nachgezogen: $(revision app)"
fi

# --- 9: eigene Trennzeichen --------------------------------------------------------------------
log "9 · Config mit x-values: {delims: [\"[[\", \"]]\"]}"
if warte 60 laeuft neben_neben && warte 30 liest neben_neben /alarm.yml "to: 'betrieb@example.invalid'" \
  && liest neben_neben /alarm.yml "text: '{{ .CommonLabels.alertname }}'"; then
  ok "/alarm.yml: Wert aus [[ ]] eingesetzt, eigenes {{ .CommonLabels.alertname }} wörtlich"
else
  nok "alarm.yml: $(docker exec "$(container neben_neben)" cat /alarm.yml 2>&1 | tr '\n' ' ')"
fi
sed -i 's/mail: betrieb@example.invalid/mail: alarm@example.invalid/' $INSTANZ/cluster/values.yaml
INST=$(commit $INSTANZ "mail geändert")
if warte 60 liest neben_neben /alarm.yml "to: 'alarm@example.invalid'"; then
  ok "Wertänderung kommt über [[ ]] an: $(config_name neben_neben)"
else
  nok "mail-Änderung nicht angekommen"
fi

# --- 10: ein Instanz-Repo, einmal je Runde -----------------------------------------------------
log "10 · zwei Stacks am Instanz-Repo: einmal holen je Runde, dieselbe Revision"
sleep $((INTERVALL * 3))
seit=$((INTERVALL * 3))s
runden=$(docker service logs --raw --since $seit swarm-cd 2>&1 | grep -c 'starting update loop')
holen=$(docker service logs --raw --since $seit swarm-cd 2>&1 | grep -c 'fetching values...')
if [ "$runden" -ge 2 ] && [ "$holen" -le "$((runden + 1))" ]; then
  ok "in $seit: $runden Runden, $holen × 'fetching values...' (einmal je Runde, nicht je Stack)"
else
  nok "$runden Runden, $holen × fetching values"
fi
# Geprüft (/stacks) haben beide denselben Instanz-Commit; ausgerollt hat ihn nur neben, denn
# app nutzt mail nicht und bleibt auf seinem Stand (deployed_info)
ga=$(geprueft app); gn=$(geprueft neben)
if [ "${ga#*+}" = "$INST" ] && [ "${gn#*+}" = "$INST" ]; then
  ok "geprüft: app $ga, neben $gn, beide mit Instanz-Commit $INST"
else
  nok "geprüft: app $ga, neben $gn, erwartet +$INST"
fi
if [ "$(revision neben)" = "$gn" ] && [ "$(revision app)" != "$ga" ]; then
  ok "ausgerollt: neben $(revision neben), app bleibt $(revision app) (mail ändert app nicht)"
else
  nok "ausgerollt: neben $(revision neben), app $(revision app)"
fi

log "Kennzahlen am Ende"
curl -sf localhost:8080/metrics | grep '^swarmcd_stack_' | sort
echo
if [ $FEHLER -eq 0 ]; then echo "URTEIL: BESTANDEN"; else echo "URTEIL: NICHT BESTANDEN ($FEHLER Punkte)"; fi
exit $FEHLER

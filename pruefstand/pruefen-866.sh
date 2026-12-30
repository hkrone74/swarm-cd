#!/bin/sh
# Prüfstand für Redmine #866: stacks.yaml in jeder Runde aus dem Instanz-Repo (`stacks_from`).
# Läuft IM Wegwerf-Swarm (docker:dind), aufgerufen von start.sh:
#
#   SKRIPT=pruefen-866.sh pruefstand/start.sh
#
# Zwei Repos wie in pruefen-862.sh: `produkt` trägt die Stack-Dateien und wird über Tags
# ausgerollt, `instanz` trägt values und stacks.yaml auf main. swarm-cd wird kein einziges Mal
# neu gestartet, außer in Punkt 7, der genau das prüft.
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

# Task von swarm-cd: bleibt sie gleich, ist swarm-cd nicht neu gestartet
scd_task() { docker service ps swarm-cd -q --filter desired-state=running; }
# Log der laufenden swarm-cd-Task seit einer Marke (Zeilenzahl beim Merken)
logzeilen() { docker service logs --raw swarm-cd 2>&1 | wc -l; }
log_seit() { docker service logs --raw swarm-cd 2>&1 | tail -n +"$(($1 + 1))"; }
datei_failing() { metrik swarmcd_stacks_file_failing; }
datei_rev() { curl -sf localhost:8080/metrics | sed -n 's/^swarmcd_stacks_file_info{revision="\([^"]*\)"} 1/\1/p'; }
datei_gelesen() { [ "$(datei_rev)" = "$1" ]; }
im_status() { curl -sf localhost:8080/stacks | grep -q "\"Name\":\"$1\""; }
hat_metrik() { curl -sf localhost:8080/metrics | grep -q "stack=\"$1\""; }

# Produkt: zwei Stack-Dateien, eine Umgebungsvariable zeigt den Stand
mkdir -p $PRODUKT/st
for s in app neben; do
  cat > $PRODUKT/st/$s.yml <<EOF
services:
  $s:
    image: busybox:1.37
    command: ["sleep", "infinity"]
    environment:
      SITE: "{{ .Values.site }}"
      STAND: "1"
EOF
done
commit $PRODUKT "Stand 1" >/dev/null
(cd $PRODUKT && git tag v1.0.0 && git push -q origin v1.0.0)
V100=$(tagcommit v1.0.0)
sed -i 's/STAND: "1"/STAND: "2"/' $PRODUKT/st/app.yml
commit $PRODUKT "Stand 2" >/dev/null
(cd $PRODUKT && git tag -a v1.1.0 -m v1.1.0 && git push -q origin v1.1.0)
V110=$(tagcommit v1.1.0)

eintrag() {  # eintrag <stack> <tag>
  printf '%s:\n  repo: produkt\n  tag: %s\n  compose_file: st/%s.yml\n  values_repo: instanz\n  values_file: cluster/values.yaml\n' "$1" "$2" "$1"
}
mkdir -p $INSTANZ/cluster
printf 'site: ssk\n' > $INSTANZ/cluster/values.yaml
eintrag app v1.0.0 > $INSTANZ/cluster/stacks.yaml
INST=$(commit $INSTANZ "app auf v1.0.0")

mkdir -p $CONF
cat > $CONF/config.yaml <<EOF
update_interval: $INTERVALL
concurrency: 2
auto_rotate: true
always_pull_containers: false
deploy_only_on_change: true
state_file: /data/state.json
repos_path: /data/repos
stacks_from:
  repo: instanz
  branch: main
  file: cluster/stacks.yaml
EOF
cat > $CONF/repos.yaml <<'EOF'
produkt:
  url: http://git/git/produkt.git
instanz:
  url: http://git/git/instanz.git
EOF

# --- 0: stacks_from und stacks.yaml zugleich ---------------------------------------------------
log "0 · stacks_from und eingehängte stacks.yaml zugleich: Fehler beim Start"
mkdir -p /srv/scd/beides && cp $CONF/config.yaml $CONF/repos.yaml /srv/scd/beides/
eintrag app v1.0.0 > /srv/scd/beides/stacks.yaml
docker run -d --name scd-beides -v /srv/scd/beides:/conf -e CONFIGS_PATH=/conf "$ABBILD" >/dev/null
rc=$(docker wait scd-beides); ausgabe=$(docker logs scd-beides 2>&1 | tail -1); docker rm -f scd-beides >/dev/null
if [ "$rc" != 0 ] && echo "$ausgabe" | grep -q 'exclude each other'; then
  ok "beendet mit $rc: $ausgabe"
else
  nok "rc $rc, Ausgabe: $ausgabe"
fi

docker service create -d -q --name swarm-cd --network scd -p 8080:8080 \
  --mount type=bind,src=/var/run/docker.sock,dst=/var/run/docker.sock \
  --mount type=bind,src=$CONF,dst=/conf \
  --mount type=volume,src=scd_data,dst=/data \
  -e CONFIGS_PATH=/conf -e LOG_LEVEL=debug "$ABBILD" </dev/null >/dev/null

# --- 1: Stacks aus dem Instanz-Repo ------------------------------------------------------------
log "1 · app kommt aus cluster/stacks.yaml im Instanz-Repo"
if warte 120 ausgerollt app "$V100+$INST" && warte 60 laeuft app_app; then
  ok "app ausgerollt mit $V100+$INST"
else
  nok "app nicht ausgerollt; Revision: '$(revision app)'"; docker service logs --raw --tail 30 swarm-cd; exit 2
fi
if [ "$(datei_failing)" = 0 ] && datei_gelesen "$INST"; then
  ok "swarmcd_stacks_file_failing 0, swarmcd_stacks_file_info{revision=\"$INST\"}"
else
  nok "stacks_file: failing '$(datei_failing)', revision '$(datei_rev)'"
fi
TASK=$(scd_task)

# --- 2: neuer Tag ist ein Commit ---------------------------------------------------------------
log "2 · tag von app in stacks.yaml auf v1.1.0: nächste Runde, ohne Neustart"
eintrag app v1.1.0 > $INSTANZ/cluster/stacks.yaml
INST=$(commit $INSTANZ "app auf v1.1.0")
if warte 60 ausgerollt app "$V110+$INST" && warte 60 env_hat app_app STAND=2; then
  ok "app auf $V110+$INST, STAND=2"
else
  nok "v1.1.0 nicht ausgerollt; Revision '$(revision app)'"
fi
if [ "$(scd_task)" = "$TASK" ]; then ok "swarm-cd-Task $TASK unverändert: kein Neustart"; else nok "swarm-cd neu gestartet"; fi

# --- 3: neuer Stack ----------------------------------------------------------------------------
log "3 · neben wird in stacks.yaml eingetragen"
marke=$(logzeilen)
{ eintrag app v1.1.0; eintrag neben v1.0.0; } > $INSTANZ/cluster/stacks.yaml
INST=$(commit $INSTANZ "neben dazu")
if warte 60 ausgerollt neben "$V100+$INST" && warte 60 laeuft neben_neben; then
  ok "neben ausgerollt mit $V100+$INST"
else
  nok "neben nicht ausgerollt; Revision '$(revision neben)'"
fi
if log_seit "$marke" | grep -q 'neben stack added from the stacks file'; then
  ok "Log: 'neben stack added from the stacks file'"
else
  nok "Log nennt neben nicht"
fi

# --- 4: Stack entfernt -------------------------------------------------------------------------
log "4 · neben wird aus stacks.yaml gestrichen: läuft weiter, wird nicht mehr geprüft"
marke=$(logzeilen)
eintrag app v1.1.0 > $INSTANZ/cluster/stacks.yaml
INST=$(commit $INSTANZ "neben gestrichen")
warte 60 datei_gelesen "$INST"
runde app; runde app
gestrichen=$(log_seit "$marke" | grep -o 'msg="neben stack removed[^"]*"')
nach=$(log_seit "$marke" | sed -n '/neben stack removed/,$p' | grep -c 'stack=neben')
if [ -n "$gestrichen" ]; then ok "Log: $gestrichen"; else nok "Log nennt das Streichen nicht"; fi
if laeuft neben_neben; then ok "neben_neben läuft weiter im Swarm"; else nok "neben_neben ist weg"; fi
if ! hat_metrik neben && ! im_status neben && [ "$nach" = 0 ]; then
  ok "keine Kennzahlen, kein Eintrag in /stacks, nach dem Streichen 0 Logzeilen mit stack=neben"
else
  nok "neben noch sichtbar: Kennzahlen $(hat_metrik neben && echo ja), /stacks $(im_status neben && echo ja), $nach Logzeilen"
fi

# --- 5: kaputte Datei --------------------------------------------------------------------------
log "5 · stacks.yaml kaputt (YAML): letzter gültiger Satz bleibt, Fehler sichtbar"
marke=$(logzeilen)
printf 'app:\n  repo: produkt\n  tag: [v1.2.0\n' > $INSTANZ/cluster/stacks.yaml
KAPUTT=$(commit $INSTANZ "kaputt")
if warte 60 ist swarmcd_stacks_file_failing 1 && datei_gelesen "$KAPUTT"; then
  ok "swarmcd_stacks_file_failing 1, Revision $KAPUTT"
else
  nok "failing '$(datei_failing)', Revision '$(datei_rev)'"
fi
fehler=$(log_seit "$marke" | grep -o 'msg="could not parse stacks file[^"]*' | head -1)
if [ -n "$fehler" ]; then ok "Log: ${fehler#msg=\"}"; else nok "kein Fehler im Log"; fi
vorher=$(deploys app)
if runde app && laeuft app_app && env_hat app_app STAND=2 && [ "$(deploys app)" = "$vorher" ]; then
  ok "app wird weiter geprüft und bleibt auf v1.1.0"
else
  nok "app verändert oder nicht geprüft"
fi
eintrag app v1.1.0 > $INSTANZ/cluster/stacks.yaml
INST=$(commit $INSTANZ "repariert")
if warte 60 ist swarmcd_stacks_file_failing 0 && datei_gelesen "$INST"; then
  ok "nach der Korrektur failing 0"
else
  nok "failing bleibt '$(datei_failing)'"
fi

# --- 6: ungültiger Eintrag ---------------------------------------------------------------------
log "6 · ein ungültiger Eintrag reißt die anderen nicht mit"
marke=$(logzeilen)
{ eintrag app v1.1.0
  printf 'kaputt:\n  repo: gibtsnicht\n  branch: main\n  compose_file: st/app.yml\n'
  eintrag neben v1.1.0
  printf 'zwei:\n  repo: produkt\n  branch: main\n  tag: v1.0.0\n  compose_file: st/app.yml\n'
} > $INSTANZ/cluster/stacks.yaml
INST=$(commit $INSTANZ "neben wieder, dazu zwei ungültige")
# neben.yml ist in v1.0.0 und v1.1.0 gleich: mit dem Eintrag aus state.json wird neben wieder
# verwaltet und geprüft, aber nicht neu ausgerollt
neben_geprueft() { [ "$(geprueft neben)" = "$1" ]; }
if warte 60 neben_geprueft "$V110+$INST" && laeuft neben_neben; then
  ok "neben wieder verwaltet, geprüft mit $V110+$INST trotz ungültiger Einträge (ausgerollt bleibt $(revision neben), Inhalt gleich)"
else
  nok "neben nicht geprüft: '$(geprueft neben)'"
fi
if ist swarmcd_stacks_file_failing 1 && ! laeuft kaputt_app && ! laeuft zwei_app; then
  ok "swarmcd_stacks_file_failing 1; kaputt und zwei nicht ausgerollt"
else
  nok "failing '$(datei_failing)'"
fi
for s in kaputt zwei; do
  z=$(log_seit "$marke" | grep -o "msg=\"stacks file [^\"]*invalid entry for $s stack[^\"]*" | head -1)
  if [ -n "$z" ]; then ok "Log: ${z#msg=\"}"; else nok "Log nennt $s nicht"; fi
done
{ eintrag app v1.1.0; eintrag neben v1.1.0; } > $INSTANZ/cluster/stacks.yaml
INST=$(commit $INSTANZ "ungültige Einträge entfernt")
warte 60 ist swarmcd_stacks_file_failing 0 && ok "nach der Korrektur failing 0" || nok "failing bleibt"

# --- 7: Neustart -------------------------------------------------------------------------------
log "7 · Neustart von swarm-cd mit stacks_from rollt nichts aus (state_file)"
runde app
zeit() { sed -n "/\"$1\"/,/}/s/.*deployed_at\": \"\(.*\)\".*/\1/p" /var/lib/docker/volumes/scd_data/_data/state.json; }
vorher_app=$(zeit app); vorher_neben=$(zeit neben)
docker service update -q --force swarm-cd </dev/null >/dev/null
neu_task=$(scd_task)
warte 60 curl -sf localhost:8080/metrics
warte 60 hat_metrik app
runde app; runde app
neu_log=$(docker service logs --raw "$neu_task" 2>&1)
if [ "$neu_task" != "$TASK" ] && [ "$(zeit app)" = "$vorher_app" ] && [ "$(zeit neben)" = "$vorher_neben" ] \
  && echo "$neu_log" | grep -q 'skipping.*stack=app' && echo "$neu_log" | grep -q 'skipping.*stack=neben' \
  && ! echo "$neu_log" | grep -q 'deploying stack'; then
  ok "neue Task $neu_task: app und neben nur 'skipping', kein 'deploying stack'"
else
  nok "nach Neustart: deployed_at app $vorher_app → $(zeit app), neben $vorher_neben → $(zeit neben); $(echo "$neu_log" | grep -c 'deploying stack') × deploying"
fi

# --- 8: Instanz-Repo einmal je Runde -----------------------------------------------------------
log "8 · Instanz-Repo trägt stacks.yaml und values: einmal holen je Runde"
sleep $((INTERVALL * 3))
seit=$((INTERVALL * 3))s
l=$(docker service logs --raw --since $seit swarm-cd 2>&1)
runden=$(echo "$l" | grep -c 'starting update loop')
stacksholen=$(echo "$l" | grep -c 'fetching stacks file')
valuesholen=$(echo "$l" | grep -c 'fetching values...')
if [ "$runden" -ge 2 ] && [ "$stacksholen" -le "$((runden + 1))" ] && [ "$valuesholen" = 0 ]; then
  ok "in $seit: $runden Runden, $stacksholen × 'fetching stacks file', $valuesholen × 'fetching values...'"
else
  nok "$runden Runden, $stacksholen × stacks file, $valuesholen × values"
fi

log "Kennzahlen am Ende"
curl -sf localhost:8080/metrics | grep -E '^swarmcd_(stack|stacks_file)_' | sort
echo
if [ $FEHLER -eq 0 ]; then echo "URTEIL: BESTANDEN"; else echo "URTEIL: NICHT BESTANDEN ($FEHLER Punkte)"; fi
exit $FEHLER

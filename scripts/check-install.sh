#!/usr/bin/env bash
# Rehearses install.sh, the commands that go through the service, `homelab self-update` and --remove with the real systemd, Docker and git, and an app that is up.
# GitHub and Bitwarden are stand-ins, and every secret has the same mark, so that a leak is easy to find.
#
# Usage: scripts/check-install.sh --throwaway
# It installs the service for real, so run it only on a machine that can be thrown away, as a user with free sudo.
set -euo pipefail
cd "$(dirname "$0")/.."

[ "${1:-}" = --throwaway ] || { echo "uso: $0 --throwaway, e so numa maquina descartavel"; exit 2; }
UNIT=/etc/systemd/system/homelabd.service
SHORTCUT=/usr/local/bin/homelab
for file in "$UNIT" "$SHORTCUT"; do
  [ ! -e "$file" ] || { echo "$file ja existe, entao esta maquina nao e descartavel"; exit 2; }
done

MARK=m4rk3d
work=$(mktemp -d "${WORK_BASE:-/tmp}/homelab-install.XXXXXX")
chmod 755 "$work"
export HOME="$work/home"
fakes="$work/fakes" origin="$work/origin" root="$work/root" credential="$work/token.cred"
mkdir -p "$HOME" "$fakes" "$origin" "$root"
export PATH="$fakes:$PATH"

ok() { echo "ok: $*"; }
has() { [[ "$2" == *"$1"* ]]; }
journal() { sudo journalctl --unit homelabd.service --output cat --no-pager "$@"; }
bad() {
  echo "FALHOU: $*"
  echo '--- install'
  tail -n 40 "$work/out" 2>/dev/null || true
  echo '--- journal'
  journal --lines 60
  exit 1
}
# shellcheck disable=SC2329 # called by the trap
clean_up() {
  if [ -e "$UNIT" ]; then sudo systemctl disable --now homelabd.service >/dev/null 2>&1 || true; fi
  sudo rm -f "${UNIT:?}" "${SHORTCUT:?}"
  sudo systemctl daemon-reload || true
  for app in demo fresh hand; do docker compose -p "$app" down --volumes --remove-orphans --timeout 0 >/dev/null 2>&1 || true; done
}
trap clean_up EXIT

# --- The stand-ins ---

git config --global user.name tester
git config --global user.email tester@example.test
git config --global init.defaultBranch main
git config --global "url.file://$origin/.insteadOf" https://github.com/

cat >"$fakes/gh" <<GH
#!/usr/bin/env bash
if [ "\$1 \$2" = 'auth git-credential' ]; then exit 0; fi
for arg in "\$@"; do
  path=\${arg%%\?*}
  case "\$path" in
  user) echo '{"login":"someone"}' ;;
  repos/*/git/ref/heads/main)
    repo=\${path#repos/}
    printf '{"object":{"sha":"%s"}}\n' "\$(git --git-dir="$origin/\${repo%/git/ref/heads/main}.git" rev-parse main)"
    ;;
  repos/*/actions/runs) echo '{"workflow_runs":[{"name":"ci","status":"completed","conclusion":"success"}]}' ;;
  repos/*/check-runs) echo '{"check_runs":[]}' ;;
  repos/*/status) echo '{"statuses":[]}' ;;
  repos/*/variables) ;;
  repos/*/contents/*)
    repo=\${path#repos/}
    git --git-dir="$origin/\${repo%%/contents/*}.git" show "main:\${path#*/contents/}"
    ;;
  repos/*/*) echo '{}' ;;
  esac
done
GH
cat >"$fakes/bws" <<BWS
#!/usr/bin/env bash
[ "\$BWS_ACCESS_TOKEN" = $MARK-token ] || { echo 'wrong token' >&2; exit 1; }
case "\$1" in
project) echo '[{"id":"00000000-0000-0000-0000-000000000002","name":"One place"}]' ;;
secret) echo '[{"key":"DEMO","value":"$MARK-secret"},{"key":"FRESH__DEMO","value":"$MARK-secret"},{"key":"HAND__DEMO","value":"$MARK-secret"}]' ;;
esac
BWS
chmod +x "$fakes"/*

# new_repo <owner/name>: a bare repo that stands for GitHub, and a clone of it to commit in.
new_repo() {
  git init --quiet --bare "$origin/$1.git"
  git init --quiet "$work/${1#*/}"
  git -C "$work/${1#*/}" remote add origin "https://github.com/$1.git"
}
push() {
  git -C "$work/$1" add --all
  git -C "$work/$1" commit --quiet --message change
  git -C "$work/$1" push --quiet origin main
  git -C "$work/$1" rev-parse HEAD
}

new_repo SamuelDenani/homelab
git archive HEAD | tar -x -C "$work/homelab"
A=$(push homelab)
git clone --quiet "file://$origin/SamuelDenani/homelab.git" "$work/clone"
echo 'another version' >>"$work/homelab/README.md"
B=$(push homelab)

new_repo someone/list
cat >"$work/list/apps.yml" <<'APPS'
domain: example.test
secrets_projects:
  core: { id: 00000000-0000-0000-0000-000000000001 }
  shared: { name: One place, prefixed: true }
apps:
  demo: { repo: someone/demo, secrets_project: core }
  fresh: { repo: someone/fresh, secrets_project: shared }
  hand: { repo: someone/hand, secrets_project: shared }
APPS
push list >/dev/null

new_repo someone/demo
new_repo someone/fresh
new_repo someone/hand
# merge <app> <version> <seconds until it is healthy>
merge() {
  printf 'FROM alpine:3.22\nRUN echo %s > /version\n' "$2" >"$work/$1/Dockerfile"
  cat >"$work/$1/compose.yaml" <<COMPOSE
name: $1
x-homelab: { version: 1, title: Demo, secrets: [DEMO] }
services:
  app:
    build: .
    init: true
    command: [sh, -c, "sleep $3; touch /tmp/ready; sleep 100000"]
    environment: [DEMO]
    stop_grace_period: 0s
    healthcheck: { test: [CMD, test, -f, /tmp/ready], interval: 1s, retries: 1000 }
COMPOSE
  push "$1"
}
demo() { merge demo "$@"; }
demo v1 0 >/dev/null

container() { docker ps --quiet --no-trunc --filter "label=com.docker.compose.project=${1:-demo}"; }
up() { docker exec "$(container "${1:-demo}")" cat /version 2>/dev/null || true; }
wait_for() {
  local what=$1
  shift
  for ((i = 0; i < 240; i++)); do
    if "$@"; then return 0; fi
    sleep 0.5
  done
  bad "esperei 2 minutos: $what"
}
is_up() { [ "$(up "${2:-demo}")" = "$1" ]; }
pid() { systemctl show --property=MainPID --value homelabd.service; }
runs() { has "o servico: $1, e leu a credencial do Bitwarden" "$(homelab version)"; }
install() { "$work/clone/install.sh" --root "$root" --credential "$credential" --list someone/list --list-path apps.yml >"$work/out" 2>&1; }
# Nothing started by it can become root, whatever sudo says.
without_root() { setpriv --no-new-privs "$@" >"$work/out" 2>&1; }

if without_root sudo true; then bad 'o sudo funcionou onde devia estar bloqueado'; fi

# --- What stops an install, on the real machine ---

nothing_changed() {
  [ ! -e "$UNIT" ] && [ ! -e "$SHORTCUT" ] && [ -z "$(ls -A "$root")" ] || bad "$1: mudou algo"
  grep -q "$2" "$work/out" || bad "$1: faltou dizer $2"
  ok "recusa: $1"
}
if install; then bad 'instalou sem credencial'; fi
nothing_changed 'sem a credencial' 'nao achei a credencial'
printf '%s' "$MARK-token" | sudo systemd-creds encrypt --name=another-name - "$credential" 2>/dev/null
if install; then bad 'instalou com a credencial de outro nome'; fi
nothing_changed 'credencial de outro nome' 'nao decifrou'
sudo rm -f "${credential:?}"
printf '%s' "$MARK-token" | sudo systemd-creds encrypt --name=bws-access-token - "$credential" 2>/dev/null
sudo chmod 600 "$credential"

mv "$fakes/bws" "$work/bws"
sudo mkdir -p /mnt/homelab-check
sudo cp "$work/bws" /mnt/homelab-check/bws
if PATH="/mnt/homelab-check:$PATH" install; then bad 'instalou com o bws do Windows'; fi
nothing_changed 'bws so em /mnt' 'falta o comando bws'
sudo rm -r /mnt/homelab-check
mv "$work/bws" "$fakes/bws"

sudo touch "$SHORTCUT"
if install; then bad 'instalou por cima do comando de outro'; fi
grep -q 'nao foi feito por este instalador' "$work/out" || bad 'nao disse que o atalho e de outro'
[ ! -e "$UNIT" ] && [ ! -s "$SHORTCUT" ] || bad 'mexeu no comando de outro'
if "$work/clone/install.sh" --remove >"$work/out" 2>&1 || [ ! -e "$SHORTCUT" ]; then bad 'tirou o comando de outro'; fi
sudo rm "$SHORTCUT"
ok 'recusa: o atalho e de outro programa'
if root=/var/lib/homelab install; then bad 'instalou numa pasta onde nao escreve'; fi
nothing_changed 'pasta sem permissao' 'nao escreve em /var/lib'

# --- An app that was up before the service ---

docker build --quiet --build-arg "COMMIT=$A" --output "type=local,dest=$work/by-hand" "$work/clone" >/dev/null
mkdir "$work/creds"
printf '%s' "$MARK-token" >"$work/creds/bws-access-token"
CREDENTIALS_DIRECTORY="$work/creds" HOMELAB_ROOT="$root" "$work/by-hand/homelab" deploy demo --apps "$work/list/apps.yml" >"$work/out" 2>&1 || bad 'o app nao subiu a mao'
app=$(container)
is_up v1 || bad 'o app nao esta no ar'

# --- Install ---

install || bad 'nao instalou'
[[ "$(tail -n 1 "$work/out")" == 'ok: '* ]] || bad 'a ultima linha nao e ok'
runs "$A" || bad 'o servico nao respondeu com o commit e a credencial'
[ "$(container)" = "$app" ] || bad 'o container do app mudou'
[ "$(stat -c '%a %U' "$UNIT")" = '644 root' ] || bad 'a unit nao esta 0644 do root'
systemd-analyze verify "$UNIT" || bad 'o systemd nao gostou da unit'
[ "$(ps -o user= -p "$(pid)")" = "$(id -un)" ] || bad 'o servico nao roda com o meu usuario'
ok 'instalou, o servico responde com o commit certo e leu a credencial, e o container do app e o mesmo'

first=$(pid)
install || bad 'instalar de novo falhou'
[ "$(pid)" = "$first" ] || bad 'instalar de novo reiniciou o servico a toa'
without_root "$work/clone/install.sh" --root "$root" --credential "$credential" --list someone/list --list-path apps.yml || bad 'instalar de novo pediu sudo'
ok 'instalar de novo nao mexe em nada, nem pede senha'

# --- How the apps are ---

catalog="$root/catalog/catalog.json"
told() { jq --exit-status "$1" "$catalog" >/dev/null 2>&1; }
wait_for 'o catalogo dizer que o app esta no ar' told '.apps[] | select(.name == "demo") | .state == "running" and .up and .title == "Demo"'
[ "$(stat -c %a "$catalog")$(stat -c %a "${catalog%/*}")" = 644755 ] || bad 'outro usuario nao le o catalogo'
docker stop --time 0 "$app" >/dev/null
wait_for 'o catalogo dizer que o app caiu' told '.apps[] | select(.name == "demo") | .state == "failed" and (.up | not)'
[ "$(docker inspect --format '{{.State.Running}}' "$app")" = false ] || bad 'o servico ligou o que foi parado a mao'
has 'demo: fora do ar' "$(homelab status)" || bad 'o status nao diz que o app caiu'
docker start "$app" >/dev/null
has 'demo: no ar' "$(homelab status)" || bad 'o status nao diz que o app voltou'
ok 'o catalogo acompanha o app, e o status diz o mesmo na hora'

# --- What somebody asks for by hand ---

merge fresh v1 0 >/dev/null
if homelab deploy fresh --apps "$work/list/apps.yml" >"$work/out" 2>&1; then bad 'subiu um app com segredo fora do servico'; fi
grep -q 'sobe pelo servico' "$work/out" || bad 'nao disse que o segredo e so do servico'
[ -z "$(container fresh)" ] || bad 'algo do app ficou no ar'
homelab deploy fresh >"$work/out" 2>&1 || bad 'o deploy pelo servico falhou'
is_up v1 fresh || bad 'o app novo nao esta no ar'
docker exec "$(container fresh)" sh -c 'test "$DEMO" = '"$MARK-secret" || bad 'o app novo nao recebeu o segredo'
grep -q 'fresh: versao .* no ar' "$work/out" || bad 'a saida do servico nao apareceu'
ok 'app com segredo, que nunca subiu: sobe pelo servico, e com --apps recusa'

# Up, and with no command on it: resume does nothing here, but it is refused while there is one.
settled() { [ "$(docker inspect --format '{{.State.Health.Status}}' "$(container fresh)")" = healthy ] && homelab resume fresh >/dev/null 2>&1; }
merge fresh v2 8 >/dev/null
homelab deploy fresh >"$work/out" 2>&1 &
client=$!
wait_for 'a v2 comecar' is_up v2 fresh
kill -KILL "$client"
wait "$client" 2>/dev/null || true
wait_for 'o deploy terminar sem quem pediu' settled
is_up v2 fresh || bad 'o deploy nao terminou'
ok 'quem pediu some no meio: o deploy termina'

merge fresh v3 100000 >/dev/null
# A shell that is not interactive starts what is in the background deaf to Ctrl+C.
env --default-signal=INT homelab deploy fresh >"$work/out" 2>&1 &
client=$!
wait_for 'a v3 comecar' is_up v3 fresh
if homelab deploy fresh >"$work/second" 2>&1 || ! grep -q 'ja esta mexendo no app fresh' "$work/second"; then bad 'o segundo pedido nao foi recusado'; fi
kill -INT "$client"
if wait "$client"; then bad 'o Ctrl+C terminou bem'; fi
is_up v2 fresh || bad 'a v2 nao tinha voltado quando o comando saiu'
grep -q 'Voltou para a versao' "$work/out" || bad 'nao disse que voltou'
ok 'Ctrl+C: o comando so sai com a versao anterior de volta, e um segundo pedido e recusado na hora'

merge fresh v4 100000 >/dev/null
homelab deploy fresh >"$work/out" 2>&1 &
client=$!
wait_for 'a v4 comecar' is_up v4 fresh
sudo systemctl kill --signal=KILL homelabd.service
if wait "$client"; then bad 'o servico morreu e o comando terminou bem'; fi
grep -q 'o servico parou no meio' "$work/out" || bad 'nao disse que o servico parou'
wait_for 'a v2 voltar sozinha' is_up v2 fresh
wait_for 'o app ficar livre' settled
has 'fresh: desligado' "$(homelab follow)" || bad 'o app passou a ser seguido'
ok 'servico que morre no meio: o comando da erro, e ao voltar ele desfaz a troca de um app que ninguem segue'

# --- An app that somebody already ran ---

merge hand v1 0 >/dev/null
DEMO="$MARK-secret" docker compose --project-directory "$work/hand" up --detach --build --wait >"$work/out" 2>&1 || bad 'o docker compose up falhou'
before=$(container hand)
if homelab deploy hand >"$work/out" 2>&1 || ! grep -q 'homelab adopt hand' "$work/out"; then bad 'o deploy nao mandou adotar antes'; fi
homelab adopt hand >"$work/out" 2>&1 || bad 'a comparacao falhou'
grep -q 'Nada mudou' "$work/out" || bad 'nao disse que nada mudou'
[ ! -e "$root/state/hand.json" ] || bad 'a comparacao gravou o app'
homelab adopt hand --yes >"$work/out" 2>&1 || bad 'nao adotou'
[ "$(container hand)" = "$before" ] || bad 'adotar mexeu no container'
merge hand v2 0 >/dev/null
homelab deploy hand >"$work/out" 2>&1 || bad 'o deploy depois de adotar falhou'
is_up v2 hand || bad 'a v2 nao subiu'
before=$(container hand)
homelab adopt hand --undo >"$work/out" 2>&1 || bad 'nao esqueceu'
[ "$(container hand)" = "$before" ] || bad 'esquecer mexeu no container'
if has 'hand' "$(homelab follow 2>/dev/null | grep 'no ar')"; then bad 'o app ainda aparece'; fi
ok 'app que ja rodava: adota pelo servico sem tocar no container, troca de versao e esquece'

# --- Update, without root ---

homelab follow demo >"$work/out" 2>&1 || bad 'o follow nao ligou'
without_root homelab self-update || bad 'o self-update falhou'
runs "$B" || bad 'o servico nao foi para a main'
ok 'self-update para a main'
without_root homelab self-update --previous || bad 'o --previous falhou'
runs "$A" || bad 'o servico nao voltou'
ok 'self-update --previous'
without_root homelab self-update "$B" || bad 'o self-update para um commit falhou'
runs "$B" || bad 'o servico nao foi para o commit'
ok 'self-update para um commit'
cp "$root/apps.yml" "$work/list-of-today"
echo 'from_the_future: true' >>"$root/apps.yml"
if without_root homelab self-update --previous; then bad 'voltou para um homelab que nao le a lista'; fi
grep -q 'from_the_future: campo desconhecido' "$work/out" || bad 'nao disse por que nao trocou'
grep -q 'nada mudou' "$work/out" || bad 'nao disse que nada mudou'
runs "$B" || bad 'o servico mudou'
cp "$work/list-of-today" "$root/apps.yml"
ok 'self-update para um homelab que nao le a lista daqui: recusa, e nada muda'

sed -i 's/^func runDaemon(.*{$/&\n\tif true { panic("broken on purpose") }/' "$work/homelab/cmd/homelab/daemon.go"
broken=$(push homelab)
if without_root homelab self-update; then bad 'o binario quebrado ficou'; fi
grep -q "Voltou para ${B:0:12}" "$work/out" || bad 'nao disse que voltou'
has 'broken on purpose' "$(journal)" || bad 'o binario quebrado nem rodou'
runs "$B" || bad 'o anterior nao voltou'
[ "$(readlink "$root/bin/homelab")" = "homelab-$B" ] || bad 'o link nao voltou'
[ -e "$root/bin/homelab-$broken" ] || bad 'o binario quebrado sumiu antes da hora'
[ "$(container)" = "$app" ] || bad 'o container do app mudou'
ok 'binario que quebra na partida: o anterior volta sozinho, sem sudo'

# --- While an app goes up ---

demo v2 20 >/dev/null
sudo systemctl restart homelabd.service # does a round at once
wait_for 'a v2 comecar' is_up v2
if without_root homelab self-update "$A"; then bad 'atualizou no meio de um deploy'; fi
grep -q 'ja esta mexendo no app demo' "$work/out" || bad 'nao disse qual app esta ocupado'
runs "$B" || bad 'o servico mudou'
deployed() { [ "$(docker inspect --format '{{.State.Health.Status}}' "$(container)")" = healthy ] && has "demo: ligado, no ar $1" "$(homelab follow)"; }
wait_for 'o deploy da v2 terminar' deployed "$(git -C "$work/demo" rev-parse --short=12 HEAD)"
is_up v2 || bad 'a v2 nao ficou'
ok 'self-update durante um deploy: recusa, e o deploy termina'

demo v3 100000 >/dev/null
sudo systemctl restart homelabd.service
wait_for 'a v3 comecar' is_up v3
old=$(pid)
sudo systemctl restart homelabd.service
is_up v2 || bad 'a v2 nao voltou'
# Said by the process that was leaving, and not by the one that came after it.
has 'a troca em curso foi desfeita' "$(journal "_PID=$old")" || bad 'quem saiu nao desfez a troca'
ok 'restart no meio de um deploy: a versao anterior volta antes de o processo sair'

# The commit was only interrupted, so it may be on its way up again. Another one ends that.
demo v4 0 >/dev/null
sudo systemctl restart homelabd.service
wait_for 'a v4 ficar no ar' deployed "$(git -C "$work/demo" rev-parse --short=12 HEAD)"
app=$(container)

# --- Nothing marked where somebody else could read it ---

environment=$(sudo cat "/proc/$(pid)/environ" | tr '\0' '\n')
has CREDENTIALS_DIRECTORY= "$environment" || bad 'nao li o ambiente do servico'
if has "$MARK" "$environment"; then bad 'segredo no ambiente do servico'; fi
if has "$MARK" "$(journal)"; then bad 'segredo no journal'; fi
if grep -q "$MARK" "$UNIT" "$SHORTCUT" "$work/out"; then bad 'segredo na unit, no atalho ou na saida'; fi
if grep -rq --exclude-dir=bin "$MARK" "$root"; then bad 'segredo na raiz'; fi
docker exec "$(container)" sh -c 'test "$DEMO" = '"$MARK-secret" || bad 'o app nao recebeu o segredo'
ok 'nenhum segredo na saida, no journal, na unit, no atalho, na raiz nem no ambiente do servico'

# --- An app that leaves ---

homelab remove fresh >"$work/out" 2>&1 || bad 'nao disse o que sairia'
is_up v2 fresh || bad 'perguntar tirou o app'
homelab remove fresh --yes >"$work/out" 2>&1 || bad 'nao tirou o app'
[ -z "$(docker ps --all --quiet --filter label=com.docker.compose.project=fresh)" ] || bad 'sobrou container'
wait_for 'o catalogo dizer que o app saiu' told '.apps[] | select(.name == "fresh") | .state == "waiting"'
merge fresh v5 0 >/dev/null
homelab deploy fresh >"$work/out" 2>&1 || bad 'o app nao voltou'
is_up v5 fresh || bad 'o app que voltou nao esta no ar'
ok 'remove de um app: sai com o servico no ar, e o deploy traz de volta'

# --- Remove ---

kept() { find "$root" -not -path "$root/bin/.lock" -printf '%P %y %s\n' | sort; }
sudo systemctl stop homelabd.service
kept >"$work/before"
"$work/clone/install.sh" --remove >"$work/out" 2>&1 || bad 'nao removeu'
kept | diff "$work/before" - || bad 'a raiz mudou'
[ ! -e "$UNIT" ] && [ ! -e "$SHORTCUT" ] || bad 'sobrou a unit ou o atalho'
sudo test -f "$credential" || bad 'a credencial sumiu'
[ "$(systemctl show --property=LoadState --value homelabd.service)" = not-found ] || bad 'o systemd ainda conhece o servico'
[ "$(container)" = "$app" ] || bad 'o app saiu do ar'
has 'ok: ' "$("$work/clone/install.sh" --remove)" || bad 'remover de novo falhou'
ok 'remove: o app segue no ar, e a raiz e a credencial ficam inteiras'

# --- An install that does not work ---

git -C "$work/clone" fetch --quiet
git -C "$work/clone" checkout --quiet "$broken"
if install; then bad 'instalou um binario quebrado'; fi
grep -q 'foi desfeito' "$work/out" || bad 'nao disse que desfez'
[ ! -e "$UNIT" ] && [ ! -e "$SHORTCUT" ] && [ "$(readlink "$root/bin/homelab")" = "homelab-$B" ] || bad 'nao desfez tudo'
[ "$(container)" = "$app" ] || bad 'o app saiu do ar'
ok 'instalacao que nao responde e desfeita'

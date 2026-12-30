#!/usr/bin/env bash
# Installs `homelab daemon` as a systemd service, from the commit this folder is at. No app changes: the service follows
# none until somebody runs `homelab follow <app>`. Running it again is safe, and asks for nothing when all is in place.
#
# Usage: ./install.sh --root <folder> --credential <file.cred> --list <owner/repo> --list-path <file>
#        ./install.sh --remove   takes out the service and the shortcut; apps, data and credential stay
#
# Everything is checked and built before the only password (sudo) is asked for. When the service does not answer in a
# minute, what this run did is undone. The last line is `ok: ...` or `ERRO: ...`.
set -euo pipefail
umask 022 # an app that does not run as root reads files from the root folder
cd "$(dirname "$0")"

UNIT=/etc/systemd/system/homelabd.service
SHORTCUT=/usr/local/bin/homelab
MARK='Feito pelo install.sh do homelab'
CREDENTIAL_NAME=bws-access-token # what the daemon asks systemd for

told=''
undo=''
tmp=$(mktemp -d)
fail() {
  told=1
  local undone=''
  if [ -n "$undo" ]; then
    undo_install
    undone='. O que esta instalacao fez foi desfeito'
  fi
  echo "ERRO: $*$undone"
  exit 1
}
# shellcheck disable=SC2329 # called by the trap
finish() {
  local status=$?
  if [ -n "$undo" ]; then undo_install; fi
  if [ "$status" != 0 ] && [ -z "$told" ]; then echo 'ERRO: parou no meio, e o que tinha comecado foi desfeito. Pode rodar de novo'; fi
  rm -rf "${tmp:?}"
}
trap finish EXIT
trap 'exit 130' INT TERM HUP

usage() { fail 'uso: ./install.sh --root <pasta> --credential <arquivo.cred> --list <dono/repo> --list-path <arquivo>, ou ./install.sh --remove'; }
ask_password() {
  sudo -n true 2>/dev/null || echo 'a senha do sudo e pedida uma vez so'
  sudo -v || fail 'sem o sudo nao da. Nada mudou'
}
# What is there and was not made by this script stays as it is.
is_ours() { [ ! -e "$1" ] || grep -qF "$MARK" "$1" 2>/dev/null; }

# --- The machine ---

root=/var/lib/homelab credential='' list='' list_path='' remove=''
while [ "$#" -gt 0 ]; do
  case "$1" in
  --remove)
    remove=1
    shift
    continue
    ;;
  --root | --credential | --list | --list-path) [ -n "${2:-}" ] || usage ;;
  *) usage ;;
  esac
  case "$1" in
  --root) root=$2 ;;
  --credential) credential=$2 ;;
  --list) list=$2 ;;
  --list-path) list_path=$2 ;;
  esac
  shift 2
done

[ "$(uname -s)" = Linux ] || fail 'so funciona no Linux. Nada mudou'
[ "$(id -u)" != 0 ] || fail 'rode com o teu usuario, sem sudo: e com ele que o servico roda. Nada mudou'
[ "$(ps -o comm= -p 1)" = systemd ] || fail 'o systemd nao e o processo 1 desta maquina. No WSL, ligue com systemd=true em /etc/wsl.conf. Nada mudou'
systemd=$(systemctl --version | awk 'NR == 1 {print $2}')
[[ "$systemd" =~ ^[0-9]+$ && "$systemd" -ge 250 ]] || fail "o systemd e o ${systemd:-de versao desconhecida}, e a credencial cifrada precisa do 250 ou mais novo. Nada mudou"
for file in "$UNIT" "$SHORTCUT"; do
  is_ours "$file" || fail "$file ja existe e nao foi feito por este instalador. Nada mudou"
done

if [ -n "$remove" ]; then
  [ "$credential$list$list_path" = '' ] || usage
  if [ ! -e "$UNIT" ] && [ ! -e "$SHORTCUT" ]; then
    echo 'ok: o servico nao estava instalado'
    exit 0
  fi
  ask_password
  if [ -e "$UNIT" ]; then
    echo 'parando o servico. Se houver um deploy em curso, a versao anterior volta antes'
    sudo systemctl disable --now homelabd.service || fail 'o systemd nao parou o servico, e o resto ficou como estava'
  fi
  sudo rm -f "${UNIT:?}" "${SHORTCUT:?}"
  sudo systemctl daemon-reload
  echo 'ok: o servico e o atalho sairam. Os apps continuam no ar, e os dados, as copias e a credencial ficaram'
  exit 0
fi

# --- The arguments ---

[ -n "$credential" ] && [ -n "$list" ] && [ -n "$list_path" ] || usage
[[ "$list" =~ ^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$ ]] || fail '--list precisa ser dono/repo. Nada mudou'
[[ "$list_path" != /* && "/$list_path/" != */../* ]] || fail '--list-path precisa ser o caminho do arquivo dentro do repo. Nada mudou'
[[ "$root" == /* && "$credential" == /* ]] || fail '--root e --credential precisam de um caminho que comeca com /. Nada mudou'
root=$(realpath -ms "$root")
[ "$root" != / ] || fail '--root precisa ser uma pasta propria. Nada mudou'
user=$(id -un)

# --- The tools, as the service will see them ---

IFS=: read -ra folders <<<"$PATH"
needed=:
for tool in docker git gh bws; do
  found=''
  for folder in "${folders[@]}"; do
    [[ "$folder" == /* && "$folder" != /mnt/* ]] || continue # in WSL, /mnt has the programs of Windows
    if [ -f "$folder/$tool" ] && [ -x "$folder/$tool" ]; then
      found=$folder
      break
    fi
  done
  [ -n "$found" ] || fail "falta o comando $tool (o do Windows, em /mnt, nao serve). Nada mudou"
  needed+="$found:"
done
# In the order of this shell, so that the service gets the same program when two folders have one.
path=''
for folder in "${folders[@]}" /usr/local/bin /usr/bin /bin; do
  case "$folder" in
  /usr/local/bin | /usr/bin | /bin) ;;
  *) [[ "$needed" == *":$folder:"* ]] || continue ;;
  esac
  [[ ":$path:" == *":$folder:"* ]] || path+="${path:+:}$folder"
done

# A unit gives these signs a meaning of their own.
for value in "$user" "$HOME" "$path" "$root" "$credential" "$list" "$list_path"; do
  [[ "$value" != *[[:space:][:cntrl:]\"\'\\%\$]* ]] || fail "o servico nao aceita espaco, aspas, barra invertida, % ou \$ em $value. Nada mudou"
done

as_service() { env -i HOME="$HOME" PATH="$path" "$@" </dev/null; }
as_service docker info >/dev/null 2>&1 || fail 'o Docker nao respondeu sem sudo. Nada mudou'
as_service gh api user >/dev/null 2>&1 || fail 'o gh nao esta com login feito, ou o login so vale dentro da tua sessao, e o servico nao enxerga. Confira com: gh auth status. Nada mudou'
as_service gh api "repos/$list" >/dev/null 2>&1 || fail "o login do gh nao abre o repo $list. Nada mudou"

above=$root
while [ ! -e "$above" ]; do above=$(dirname "$above"); done
[ -d "$above" ] && [ -w "$above" ] || fail "o teu usuario nao escreve em $above. Para criar a pasta: sudo install -d -o $user $root. Nada mudou"

# --- The binary, still in a temporary folder ---

commit=$(git rev-parse --verify 'HEAD^{commit}' 2>/dev/null) || fail 'esta pasta nao e um clone do homelab. Nada mudou'
binary="$root/bin/homelab-$commit"
if [ -x "$binary" ]; then
  new=$binary
else
  echo "construindo o homelab ${commit:0:12}"
  new="$tmp/homelab"
  git archive "$commit" | docker build --quiet --build-arg "COMMIT=$commit" --output "type=local,dest=$tmp" - >/dev/null 2>"$tmp/build.log" && [ -x "$new" ] ||
    fail "o homelab nao foi construido, e nada mudou: $(tail -n 5 "$tmp/build.log")"
fi

as_service gh api --method GET --header 'Accept: application/vnd.github.raw+json' "repos/$list/contents/$list_path?ref=main" >"$tmp/apps.yml" 2>/dev/null ||
  fail "nao achei $list_path na main de $list. Nada mudou"
said=$("$new" check --apps "$tmp/apps.yml") || fail "a lista $list_path de $list tem erro, e nada mudou: $said"

# --- What goes where only root writes ---

unit=$(<deploy/homelabd.service)
unit=${unit//@MARK@/$MARK}
unit=${unit//@USER@/$user}
unit=${unit//@HOME@/$HOME}
unit=${unit//@PATH@/$path}
unit=${unit//@ROOT@/$root}
unit=${unit//@CREDENTIAL@/$credential}
unit=${unit//@LIST_PATH@/$list_path}
unit=${unit//@LIST@/$list}
printf '%s\n' "$unit" >"$tmp/unit"
cat >"$tmp/shortcut" <<SHORTCUT
#!/bin/sh
export HOMELAB_ROOT='$root'; exec '$root/bin/homelab' "\$@" # $MARK
SHORTCUT

pid() { systemctl show --property=MainPID --value homelabd.service; }
answers() { [[ "$("$new" version)" == *"o servico: $commit, ${1:-e leu} a credencial do Bitwarden" ]]; }
done_well() {
  echo "ok: o servico homelabd esta no ar em ${commit:0:12}, e nenhum app mudou. Para seguir a main de um: homelab follow <app>"
  exit 0
}

link() { readlink "$root/bin/$1" 2>/dev/null || true; }
# In one step, so that systemd never finds the link missing.
point() { ln -sfn "$2" "$root/bin/.link" && mv -T "$root/bin/.link" "$root/bin/$1"; }
before=$(link homelab)
if [ "$before" = "homelab-$commit" ] && cmp -s "$tmp/unit" "$UNIT" && cmp -s "$tmp/shortcut" "$SHORTCUT" &&
  systemctl is-enabled --quiet homelabd.service && answers; then
  done_well
fi

ask_password
sudo test -f "$credential" || fail "nao achei a credencial $credential. Nada mudou"
sudo systemd-creds decrypt --name="$CREDENTIAL_NAME" "$credential" - >/dev/null 2>&1 || fail "o systemd nao decifrou $credential com o nome $CREDENTIAL_NAME. Nada mudou"

# --- From here on, whatever ends the script undoes it ---

had_unit='' had_shortcut='' was_active='' placed=''
if [ -e "$UNIT" ]; then cp "$UNIT" "$tmp/unit.before" && had_unit=1; fi
if [ -e "$SHORTCUT" ]; then cp "$SHORTCUT" "$tmp/shortcut.before" && had_shortcut=1; fi
if [ "$(systemctl show --property=ActiveState --value homelabd.service)" != inactive ]; then was_active=1; fi

put() { sudo install -o root -g root -m "$1" "$2" "$3"; }
undo_install() {
  undo=''
  set +e
  if [ -z "$had_unit" ]; then
    sudo systemctl disable --now homelabd.service 2>/dev/null
    sudo rm -f "${UNIT:?}"
  else
    put 0644 "$tmp/unit.before" "$UNIT"
  fi
  if [ -n "$had_shortcut" ]; then put 0755 "$tmp/shortcut.before" "$SHORTCUT"; else sudo rm -f "${SHORTCUT:?}"; fi
  if [ -n "$before" ]; then point homelab "$before"; else rm -f "${root:?}/bin/homelab"; fi
  if [ -n "$placed" ]; then rm -f "${binary:?}"; fi
  sudo systemctl daemon-reload
  if [ -n "$had_unit" ] && [ -n "$was_active" ]; then sudo systemctl restart homelabd.service; fi
  set -e
}
undo=1

mkdir -p "$root/bin"
if [ "$new" != "$binary" ]; then
  placed=1
  install -m 0755 "$new" "$binary.new"
  mv -T "$binary.new" "$binary"
fi
point homelab "homelab-$commit"
put 0644 "$tmp/unit" "$UNIT"
put 0755 "$tmp/shortcut" "$SHORTCUT"
since=$(date +%s)
sudo systemctl daemon-reload
sudo systemctl enable --quiet homelabd.service
if [ -n "$was_active" ]; then echo 'reiniciando o servico. Se houver um deploy em curso, a versao anterior volta antes'; fi
sudo systemctl restart homelabd.service || true # why it did not start is said below

# Active is not enough: a binary that breaks shows up as active for an instant in each try.
steady=''
for ((i = 0; ; i++)); do
  now=$(pid)
  if [ "$now" != 0 ] && [ "$now" = "$steady" ] && answers; then break; fi
  steady=''
  if [ "$now" != 0 ] && answers; then steady=$now; fi
  # What systemd says of the credential is not enough: in some containers it names a folder that is not there.
  if answers sem; then fail 'o servico subiu, mas nao leu a credencial'; fi
  if [ "$i" -ge 20 ]; then
    if [ "$(systemctl show --property=ExecMainStatus --value homelabd.service)" = 243 ]; then
      fail 'o systemd nao entregou a credencial ao servico'
    fi
    said=$(sudo journalctl --unit homelabd.service --since "@$since" --lines 1 --output cat 2>/dev/null || true)
    fail "o servico nao respondeu em 60 s. A ultima linha dele: ${said%.}"
  fi
  sleep 3
done
if [ -n "$before" ] && [ "$before" != "homelab-$commit" ]; then point previous "$before"; fi
undo=''
done_well

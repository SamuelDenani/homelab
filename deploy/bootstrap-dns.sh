#!/usr/bin/env bash
# Libera a porta 53/UDP para o dnsmasq e sobe o dnsmasq.
#
# No Debian 13 (e em qualquer Debian/Ubuntu com systemd-resolved ativo) a
# porta 53 ja esta ocupada pelo stub listener do systemd-resolved
# (127.0.0.53:53) antes mesmo do dnsmasq tentar subir -- ele falha com
# "failed to create listening socket for port 53: Address already in use".
# Isso NAO acontece no Pi OS Lite de fabrica (resolved normalmente vem
# desabilitado la), mas o Debian 13 e o ambiente de dev deste projeto de
# proposito, entao o artefato de deploy tem que tratar os dois casos --
# nunca assumir um ou o outro.
#
# Por isso este script DETECTA em vez de assumir: so mexe no
# systemd-resolved se ele estiver realmente com a porta 53 ocupada. Nao o
# desliga -- ele continua util como cliente DNS para o resto do sistema, so
# o stub listener e desligado (DNSStubListener=no via drop-in), liberando a
# porta 53 de verdade (todas as interfaces) para o dnsmasq.
#
# Isto e setup de maquina, nao verificacao -- por isso vive em deploy/ e
# nao em test/e2e_test.sh. O e2e_test.sh deliberadamente NAO reproduz esta
# logica: se o dnsmasq nao estiver escutando quando o e2e rodar, isso e
# exatamente o tipo de defeito de deploy que o e2e existe para acusar (via
# o passo 8b), nao para consertar por baixo do pano.
#
# Idempotente: pode rodar de novo (por exemplo, depois de reinstalar o
# dnsmasq) sem piorar nada.
set -euo pipefail

[ "$(id -u)" = 0 ] || { echo "rode como root" >&2; exit 1; }

port53=$(ss -lunp 2>/dev/null | awk '$5 ~ /:53$/' || true)

if [ -z "$port53" ]; then
  echo "porta 53 livre -- nada a liberar"
elif echo "$port53" | grep -q '"dnsmasq"'; then
  echo "porta 53 ja esta com o dnsmasq -- nada a liberar (idempotente)"
elif echo "$port53" | grep -q 'systemd-resolve'; then
  echo "systemd-resolved esta ocupando a porta 53 (stub listener) -- liberando"

  mkdir -p /etc/systemd/resolved.conf.d
  printf '[Resolve]\nDNSStubListener=no\n' > /etc/systemd/resolved.conf.d/homelab.conf
  systemctl restart systemd-resolved

  # O dnsmasq precisa de upstream proprio: sem isso ele leria
  # /etc/resolv.conf, que depois deste script aponta para ele mesmo
  # (127.0.0.1), e entraria em laco. Captura o upstream real do
  # systemd-resolved em vez de fixar um IP -- o upstream muda conforme a
  # rede (DHCP, VPN, etc), e um IP fixo aqui quebraria em outra rede.
  up=$(grep -m2 '^nameserver' /run/systemd/resolve/resolv.conf 2>/dev/null | awk '{print $2}' || true)
  if [ -z "$up" ]; then
    echo "aviso: nao consegui capturar upstream de /run/systemd/resolve/resolv.conf -- dnsmasq vai usar o resolv.conf padrao dele, que pode nao existir mais depois deste script" >&2
  else
    { echo no-resolv; for s in $up; do echo "server=$s"; done; } > /etc/dnsmasq.d/upstream.conf
  fi

  rm -f /etc/resolv.conf
  printf 'nameserver 127.0.0.1\n' > /etc/resolv.conf
else
  echo "porta 53 ocupada por outro processo, nem systemd-resolved nem dnsmasq -- resolva a mao antes de continuar:" >&2
  echo "$port53" >&2
  exit 1
fi

systemctl restart dnsmasq
echo "dnsmasq no ar na porta 53"

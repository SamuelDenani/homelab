#!/usr/bin/env bash
# Verificacao end-to-end na VM (ou no Pi). Roda de dentro da maquina alvo,
# como root, depois que os artefatos de deploy/ ja foram instalados em
# /etc/homelab e /etc/systemd/system (ver deploy/README.md para o
# procedimento completo de instalacao).
#
# Este script e auto-contido de proposito: ele mesmo sobe o homelabd (nao
# depende de um humano ter rodado `systemctl enable --now homelabd` antes,
# numa ordem particular). Isso corrige um defeito real do plano original:
# o passo que testava o socket unix do homelabd dependia de o daemon ja
# estar rodando, mas nada nesta suite o subia -- so um passo manual
# *depois* dela, na sequencia de instalacao. Assim, rodado na ordem
# documentada, o teste original falharia sempre no passo do socket, mesmo
# com o sistema saudavel: um falso negativo permanente, tao ruim quanto o
# falso positivo que este script existe para evitar.
set -euo pipefail

# Senha de teste para os passos 14+ (Task 12 -- login e propagacao de
# identidade). O hash bcrypt correspondente e gravado em
# /etc/homelab/secrets.yml no preambulo deste script (logo abaixo, antes do
# passo 1 -- ver o comentario grande la para o motivo de ser antes de
# QUALQUER apply, nao so antes do primeiro login), sobrescrevendo qualquer
# credencial que ja estivesse la (a de deploy/README.md passo 4, por
# exemplo): esta suite e para a VM (ou um Pi so de teste), nunca para um Pi
# de producao com login de verdade em uso -- ver o cabecalho deste arquivo.
E2E_SENHA="senha-de-teste-do-e2e"

fail() { echo "FALHOU: $*" >&2; exit 1; }

SKIPPED=""
skip_note() { echo "  PULADO: $*"; SKIPPED="$SKIPPED\n  - $*"; }

# wait_for <timeout_s> <descricao> <comando...>
# Espera ate o comando ter sucesso (exit 0), verificando a cada 2s, ate
# <timeout_s>. Falha fechada: se o tempo esgotar, e FALHOU, nao "seguiu
# assim mesmo".
wait_for() {
  local timeout="$1" desc="$2"; shift 2
  local waited=0
  until "$@" >/dev/null 2>&1; do
    waited=$((waited + 2))
    if [ "$waited" -ge "$timeout" ]; then
      fail "timeout de ${timeout}s esperando: $desc"
    fi
    sleep 2
  done
}

# Hash bcrypt (cost 10, caro de verdade num Pi -- medido) reaproveitado para
# TODO usuario de teste deste e2e (samuel, fulano, visitante): a senha em si
# nao importa para o que os passos provam, so que ela seja conhecida, e
# gerar o hash uma unica vez em vez de tres poupa dois bcrypt inteiros.
hash=$(docker run --rm httpd:alpine htpasswd -nbB -C 10 samuel "$E2E_SENHA" | cut -d: -f2)

# secrets.yml e escrito AQUI, antes do passo 1, e nao no passo 14 (onde
# fulano de fato passa a existir) nem no passo 27 (onde visitante de fato
# passa a existir). A invariante que importa: em TODO ponto em que um apply
# pode rodar nesta suite -- o pre-apply do passo 2 (o PRIMEIRO apply de
# todos, doze passos antes do login), o apply de BOOT do proprio daemon
# logo depois, os applies manuais dos passos 5, 13, 14, 20 e 27, e qualquer
# auto_apply que o watcher dispare no meio de tudo isso -- secrets.yml
# precisa resolver TODA referencia !secret que homelab.yml carregar NAQUELE
# MOMENTO, inclusive uma referencia deixada por uma rodada ANTERIOR deste
# mesmo script.
#
# Isso importa porque este e2e e deliberadamente NAO idempotente-por-reset:
# o passo 27 acrescenta 'visitante' a /etc/homelab/homelab.yml e nunca
# remove (do mesmo jeito que o passo 14 faz com 'fulano') -- de proposito,
# para a suite continuar correta contra o que uma rodada anterior deixou
# para tras, em vez de exigir uma maquina recem-provisionada para passar
# (o mesmo principio que ja fez o passo 2 remover um container orfao em vez
# de resetar /run/homelab do zero). Numa segunda rodada nesta mesma VM,
# 'visitante' ja esta em homelab.yml MUITO antes do passo 27 rodar de novo
# -- inclusive no exato momento do pre-apply do passo 2, doze passos antes
# de o passo 27 sequer comecar. Escrever visitante_password so no passo 14
# (a primeira tentativa desta correcao) ainda deixava uma janela aberta
# entre o pre-apply do passo 2 e aquela escrita -- e foi exatamente nessa
# janela que o apply do passo 2 quebrou numa rodada real: "resolvendo a
# senha de visitante: segredo visitante_password nao existe em
# secrets.yml". Escrever aqui, antes de QUALQUER apply desta suite, fecha
# essa janela pela raiz -- nao ha apply nenhum que rode antes deste ponto.
#
# /etc/homelab e distinto de /run/homelab: escrever secrets.yml aqui nao
# depende de nada que /run/homelab fornece, e o passo 2 (logo abaixo) faz
# 'rm -rf /run/homelab' pouco depois disto -- sem problema nenhum, os dois
# caminhos nunca se cruzam. O 'homelab apply' que roda depois (no passo 2,
# e em todo apply subsequente) recria sozinho o que precisar dentro de
# /run/homelab: lockApply (internal/apply/apply.go) e Materialize
# (internal/config/secrets.go) fazem os proprios os.MkdirAll dos diretorios
# que usam (o pai do apply.lock, e o proprio SecretsDir) -- confirmado
# lendo os dois pontos do codigo, nao assumido -- entao um /run/homelab
# apagado momentos depois nao impede nada aqui.
{
  printf 'samuel_password: %s\n' "$hash"
  printf 'fulano_password: %s\n' "$hash"
  printf 'visitante_password: %s\n' "$hash"
  printf 'session_key: %s\n' "$(head -c 48 /dev/urandom | base64 | tr -d '\n')"
} > /etc/homelab/secrets.yml
chmod 0600 /etc/homelab/secrets.yml
# Isto sobrescreve qualquer credencial que o passo 4 de deploy/README.md
# tenha instalado -- de proposito, ver o comentario de E2E_SENHA no topo
# deste arquivo. samuel e o unico usuario que ja existe em homelab.yml
# neste ponto (fulano e visitante ainda nao foram inseridos, ver os passos
# 14 e 27) -- a senha dele esta pronta desde ja, mas as de fulano/visitante
# so passam a ser RESOLVIDAS de verdade quando cada usuario for inserido.

echo "1. cgroup de memoria esta ativo"
grep -q memory /sys/fs/cgroup/cgroup.controllers || fail "cgroup memory desligado"
got=$(docker run --rm --memory 128m alpine cat /sys/fs/cgroup/memory.max)
[ "$got" = "134217728" ] || fail "memory.max = $got, quer 134217728"

echo "2. RuntimeDirectory: /run/homelab tem que ficar 0750 mesmo se algo o criar errado antes"
# Reproduz de proposito o cenario que a Task 13 pediu para vigiar: se
# 'homelab apply' roda ANTES de o homelabd ter subido uma unica vez, o
# Materialize (internal/config/secrets.go) cria /run/homelab/secrets via
# os.MkdirAll, e como /run/homelab ainda nao existe, o MkdirAll cria o PAI
# tambem -- com o modo passado para a chamada (0700), nao com o
# RuntimeDirectoryMode=0750 que so o systemd sabe aplicar. Um 0700 ali tranca
# qualquer irmao de /run/homelab/secrets (por exemplo /run/homelab/portal.json
# ou o proprio homelabd.sock) para quem so tem acesso de grupo.
systemctl stop homelabd 2>/dev/null || true
rm -rf /run/homelab
# Se este script ja rodou nesta maquina antes (sem derrubar os containers
# entre uma rodada e outra), o container do portal que sobrou da rodada
# anterior ainda tem os bind mounts de /run/homelab/view e /run/homelab/sock
# presos aos INODES antigos -- um bind mount de DIRETORIO fica preso ao
# inode que existia no momento em que o container foi criado, nao ao
# caminho (a mesma familia de problema que o comentario de paths.SocketDir e
# o do mount do portal em deploy/compose.yml ja descrevem para o restart do
# homelabd). O 'rm -rf' logo acima apaga esses inodes; o 'docker compose up'
# que vem a seguir (tanto o 'homelab apply' manual logo abaixo quanto o boot
# do homelabd mais adiante neste passo) NAO recria um container cuja config
# nao mudou, entao o portal continuaria lendo os diretorios FANTASMA -- a
# view apareceria vazia para o PROCESSO, mesmo com o /run/homelab novo cheio
# no host, e /auth/verify responderia 503 (nao consegue ler view nenhuma) em
# vez de autorizar ou negar. Medido: foi exatamente isso que quebrou o passo
# 8 (zot devolvendo 503 em vez de 401) numa segunda rodada deste script na
# mesma VM, deixando a suite inteira nao-idempotente. So o portal bind-monta
# caminhos dentro de /run/homelab (ver deploy/compose.yml) -- se outro
# servico passar a montar algo la no futuro, ele precisa do mesmo
# tratamento aqui.
portal_orfao=$(docker compose -p homelab ps -q portal 2>/dev/null || true)
if [ -n "$portal_orfao" ]; then
  docker rm -f "$portal_orfao" >/dev/null || fail "nao consegui remover o container orfao do portal (preso aos inodes antigos de /run/homelab) antes de recriar /run/homelab"
  echo "  container antigo do portal removido -- estava preso a inodes de /run/homelab que acabaram de ser apagados"
fi
homelab apply >/tmp/e2e-preapply.log 2>&1 || fail "homelab apply (antes do homelabd subir) falhou -- ver /tmp/e2e-preapply.log"
premode=$(stat -c '%a' /run/homelab)
if [ "$premode" != "700" ]; then
  echo "  (nota: /run/homelab nasceu com modo $premode em vez do 700 esperado pelo MkdirAll cru -- seguindo mesmo assim, o que importa e o proximo passo)"
fi

# O apply MANUAL da CLI, na linha acima, ja escreveu portal.json uma vez --
# capturado AQUI, antes do homelabd subir, para o wait_for de mais abaixo
# ter uma linha de base para comparar. So checar "o arquivo existe" seria o
# MESMO erro que checar o socket (ver o comentario grande logo depois do
# proximo wait_for): o arquivo ja esta la desde este apply manual, entao
# "existe" seria verdade na hora, sem esperar o apply de BOOT do daemon
# terminar de verdade. portalview.Write instala por RENAME
# (internal/portalview/view.go), entao cada apply bem-sucedido troca o
# INODE do arquivo -- e o inode mudar, nao so o arquivo existir, e o unico
# sinal que distingue "o apply manual de acima ainda e o mais recente" de
# "o apply de BOOT tambem rodou e terminou".
view_inode_antes=$(stat -c '%i' /run/homelab/view/portal.json)

systemctl daemon-reload
systemctl enable homelabd >/dev/null
systemctl start homelabd
sleep 1
mode=$(stat -c '%a' /run/homelab)
[ "$mode" = "750" ] || fail "/run/homelab ficou com modo $mode (queria 750) depois do homelabd subir em cima de um /run/homelab que ja existia com $premode. RuntimeDirectoryMode nao corrigiu um diretorio pre-existente -- exatamente o risco que este passo existe para pegar."
echo "  /run/homelab = 0750, confirmado (mesmo tendo nascido $premode antes do systemd gerenciar)"

wait_for 60 "homelabd.sock aparecer" test -S /run/homelab/sock/homelabd.sock
echo "  homelabd rodando e servindo o socket"

# O socket sobe ANTES do apply de BOOT rodar -- deliberado (cmd/homelab/
# daemon.go: api.Listen roda antes de applier.Apply de proposito, para
# 'homelab status'/'homelab logs' continuarem disponiveis mesmo se o apply
# ficar preso num 'docker compose up --wait' longo). Isso quer dizer que o
# wait_for logo acima prova so que a API esta viva, NUNCA que o apply de
# boot terminou -- se o proximo passo (5) rodasse um 'homelab apply'
# manual agora, ele disputaria o lock nao-bloqueante de
# internal/apply/apply.go (lockApply) contra esse apply de boot ainda em
# voo, e perderia (lockApply falha rapido, nunca espera). Medido: com este
# milestone o apply de boot sobe CINCO containers com --wait, a chamada de
# compose sozinha pode levar dezenas de segundos, e o passo 5 comecou a
# falhar com "ja existe um apply em andamento" exatamente por essa corrida.
#
# portal.json e a ULTIMA coisa que Apply escreve, e so depois de Runner.Up
# + Rename + ReloadCaddy terem tido sucesso ("Written last, and only on
# success", internal/apply/apply.go) -- o INODE dele mudar (nao so o
# arquivo existir, ver o comentario acima de view_inode_antes) e o sinal
# certo de que o ciclo INTEIRO do apply de boot terminou, no lugar de so o
# binario ter comecado a escutar. NUNCA troque isto por um 'sleep': um
# tempo fixo que hoje basta na VM fica flaky no Pi de verdade, mais lento.
wait_for 120 "o apply de boot do homelabd terminar (inode de portal.json mudar)" \
  sh -c "[ \"\$(stat -c '%i' /run/homelab/view/portal.json 2>/dev/null)\" != \"$view_inode_antes\" ]"
echo "  apply de boot do homelabd concluido (portal.json reescrito, o lock de apply esta livre)"

echo "3. validate aceita a config de deploy"
homelab validate || fail "validate recusou a config de deploy"

echo "4. validate recusa uma label com typo"
# O homelabd continua rodando durante este passo, de proposito: a edicao e o
# fsnotify watcher (debounce de 2s, cmd/homelab/daemon.go) podem interagir,
# mas de forma inofensiva -- o pior caso e o daemon tentar um apply na
# versao com typo e falhar exatamente do mesmo jeito que 'homelab validate'
# abaixo, logando o erro sem tocar em containers nem em segredos (Apply so
# materializa segredos DEPOIS de validar). O revert que vem a seguir
# reescreve o arquivo de volta bem antes dos 2s de debounce vencerem em
# qualquer maquina razoavel.
cp /etc/homelab/compose.yml /tmp/compose.bak
sed -i 's/homelab.exposure/homelab.exposue/' /etc/homelab/compose.yml
if homelab validate 2>/dev/null; then
  cp /tmp/compose.bak /etc/homelab/compose.yml
  fail "validate aceitou label com typo — a falha fechada nao esta funcionando"
fi
cp /tmp/compose.bak /etc/homelab/compose.yml
# Da folga para o debounce do watcher assentar antes do proximo passo rodar
# 'homelab apply' manualmente -- evita duas invocacoes de 'docker compose up'
# do mesmo projeto se sobrepondo por acidente.
sleep 3

echo "5. apply (CLI, com o overlay de dev) reconcilia os containers"
# --dev, nao um 'homelab apply' puro: zot e private com auth: session desde a
# Task 11 (o forward-auth existe agora, entao a correcao do 6.5 -- exigir
# servico somente-leitura para auth: none -- deixou de ser a unica forma de
# proteger um registro OCI), entao zot GANHA bloco de site em producao pura
# tambem -- isso NAO e mais o motivo de precisar do overlay. O motivo agora e
# outro: zot exige sessao, e os passos 6-9 rodam ANTES de qualquer login ser
# possivel, entao precisam de um servico roteado que NAO exija sessao para
# continuar provando roteamento/allowlist/TLS isolados do forward-auth -- e
# isso que a sonda de roteamento (deploy/compose.dev.yml, homelab.auth: none)
# do overlay de dev fornece. Isso nao tira cobertura do caminho de producao: o
# boot do homelabd (passo 2, systemd nao passa --dev) ja rodou um apply SEM
# overlay antes deste, entao 'homelab apply' puro ja foi exercitado -- e ja
# reconciliou zot roteado e protegido por sessao, o que o passo 3 (validate)
# confirma sem erro. Nenhum arquivo muda entre aqui e o passo 12, entao a
# sonda e o canario ficam de pe ate la sem disputa com o proprio daemon (que
# so reaplica quando um arquivo muda).
homelab --dev apply || fail "apply falhou"
docker compose -p homelab ps --status running --format '{{.Service}}' | grep -q caddy || fail "caddy nao subiu"
docker compose -p homelab ps --status running --format '{{.Service}}' | grep -q zot || fail "zot nao subiu"

echo "6. o Caddyfile gerado e valido; zot tem forward_auth para o portal; a sonda de dev roteada sem sessao"
# Assercao do Marco 1 atualizada para o Marco 2 (ver "Assercoes do Marco 1
# atualizadas" no relatorio desta task). zot deixou de ser
# homelab.exposure: internal na Task 11: agora e private, auth: session,
# roles: admin -- o forward-auth existe de verdade, entao a precondicao do
# 6.5 (servico somente-leitura para dispensar autenticacao) deixou de ser a
# unica forma de proteger um registro OCI que aceita escrita. Isso significa
# que zot GANHA bloco de site agora, e esse bloco tem que trazer forward_auth
# apontando para o portal -- a asercao antiga (zot nunca pode ter bloco de
# site) media exatamente o oposto do que o sistema faz hoje.
grep -q ':443 {' /etc/homelab/caddy/Caddyfile || fail "falta o bloco catch-all"
grep -q 'probe.denanis.lan {' /etc/homelab/caddy/Caddyfile || fail "a sonda de roteamento do overlay de dev nao ganhou bloco de site"
grep -q 'request_header -X-Homelab-User' /etc/homelab/caddy/Caddyfile || fail "falta descartar header do cliente"

# Isolado por sed (do 'zot.denanis.lan {' ate a chave de fechamento do
# BLOCO DE SITE, sem indentacao -- a chave que fecha 'route {' tem uma tab
# na frente e nao bate com esse padrao) para a asercao de forward_auth valer
# so para o bloco de zot, nao para o arquivo inteiro: o overlay de dev tem
# outro servico auth: session (eco, da Task 12), e um grep sem escopo
# passaria mesmo que o forward_auth de zot estivesse ausente, contanto que o
# de eco existisse em algum lugar do arquivo.
zot_block=$(sed -n '/^zot\.denanis\.lan {$/,/^}$/p' /etc/homelab/caddy/Caddyfile)
[ -n "$zot_block" ] || fail "zot nao ganhou bloco de site no Caddyfile gerado -- zot e private com auth: session desde a Task 11, deveria ter rota"
echo "$zot_block" | grep -q 'forward_auth portal:8080' || fail "o bloco de zot.denanis.lan nao tem forward_auth apontando para portal:8080 -- zot e auth: session, o gerador deveria ter ligado o proxy ao portal para ele. Bloco: $zot_block"

# A sonda de roteamento e auth: none de proposito -- o oposto tem que ser
# verdade no bloco DELA: nenhum forward_auth, ou um servico auth: none
# passaria a exigir sessao por acidente.
probe_block=$(sed -n '/^probe\.denanis\.lan {$/,/^}$/p' /etc/homelab/caddy/Caddyfile)
[ -n "$probe_block" ] || fail "nao consegui isolar o bloco de site de probe.denanis.lan no Caddyfile gerado"
echo "$probe_block" | grep -q 'forward_auth' && fail "a sonda de roteamento (auth: none) ganhou forward_auth no bloco dela -- um servico auth: none nao deveria exigir sessao. Bloco: $probe_block"
echo "  zot roteado com forward_auth para o portal (auth: session); a sonda de dev roteada sem forward_auth (auth: none)"

echo "7. host desconhecido nao chega em backend"
# Medido: um host desconhecido nao completa nem o handshake TLS, porque o
# `tls internal` so emite certificado para os nomes presentes na config e nao ha
# emissao sob demanda. Entao o resultado esperado e falha de SSL (curl 35, code
# 000), NAO o 421 do bloco catch-all -- a propriedade que importa e satisfeita de
# forma mais forte do que o previsto. O 421 segue valendo para trafego que chegue
# com SNI de nome conhecido mas Host divergente, coberto logo abaixo.
code=$(curl -sk --resolve nao-existe.denanis.lan:443:127.0.0.1 -o /dev/null \
  -w '%{http_code}' https://nao-existe.denanis.lan/ 2>/dev/null || true)
code=${code:-000}
[ "$code" = "000" ] || [ "$code" = "421" ] || \
  fail "host desconhecido devolveu $code: quer falha de TLS (000) ou o catch-all (421), nunca resposta de backend"

# SNI de nome conhecido, Host divergente: aqui o handshake completa e quem tem de
# barrar e o bloco catch-all. Alvo mantido em probe.denanis.lan, nao movido de
# volta para zot.denanis.lan, mesmo que zot tenha ganhado bloco de site (e
# portanto certificado) de novo na Task 11 -- ver "Assercoes do Marco 1
# atualizadas" no relatorio desta task. Nao e mais porque zot carece de
# certificado (tem, agora): e que este teste e sobre o bloco catch-all barrar
# por Host divergente, um mecanismo de roteamento HTTP puro que decide ANTES
# de qualquer directive de dentro do bloco de um site rodar (forward_auth
# incluido) -- usar a sonda (auth: none) so mantem o alvo simples e sem
# nenhuma variavel de sessao no meio, nao muda o que este teste prova. Um 421
# em zot.denanis.lan provaria exatamente a mesma coisa, pelo mesmo motivo.
code=$(curl -sk --resolve probe.denanis.lan:443:127.0.0.1 -o /dev/null \
  -w '%{http_code}' -H 'Host: nao-existe.denanis.lan' https://probe.denanis.lan/ 2>/dev/null || true)
code=${code:-000}
[ "$code" = "421" ] || fail "Host divergente com SNI conhecido devolveu $code, quer 421 do catch-all"

echo "8. zot alcancavel dentro da rede do compose; pelo proxy, so com sessao; a sonda de dev roteada sem sessao"
# Titulo e corpo atualizados para o Marco 2 (ver "Assercoes do Marco 1
# atualizadas" no relatorio desta task). zot nao e mais homelab.exposure:
# internal desde a Task 11 -- e private com auth: session, e ganhou bloco de
# site (o passo 6 ja confere isso no Caddyfile, com forward_auth para o
# portal). A checagem de rede abaixo continua valendo por um motivo
# diferente do original: nao prova mais "exposure: internal", prova que zot
# de fato respondeu ao pedido do proprio Caddy dentro de net_registry -- um
# pre-requisito para o reverse_proxy funcionar (sem isto, um zot que nunca
# subiu passaria pelo passo 6, que so olha o texto do Caddyfile, e so
# estouraria em 502 aqui).
docker compose -p homelab exec -T caddy wget -qO- http://zot:5000/v2/_catalog \
  | grep -q '"repositories"' || fail "zot nao respondeu dentro da rede do compose (net_registry, que o caddy compartilha)"

# Novo nesta atualizacao: com zot roteado e auth: session, ha uma asercao bem
# mais forte disponivel do que so "esta na rede" -- que PELO PROXY, sem
# sessao, zot fica de fora. A Task 12 ja prova a invariante de propagacao de
# identidade contra a sonda sintetica 'eco', mas nunca contra um servico de
# producao de verdade; este passo fecha essa lacuna. Sem Accept: text/html
# (o caminho padrao do curl, igual a uma CLI/script), o esperado e 401 com
# X-Homelab-Login -- a mesma negociacao que internal/portal/verify.go faz
# para qualquer servico auth: session, confirmada aqui contra zot
# especificamente, nao so contra a sonda 'eco' da Task 12.
code=$(curl -sk --resolve zot.denanis.lan:443:127.0.0.1 -o /dev/null -w '%{http_code}' \
  https://zot.denanis.lan/v2/_catalog 2>/dev/null || true)
[ "${code:-000}" = "401" ] || fail "zot.denanis.lan sem sessao devolveu ${code:-000} pelo proxy, queria 401 -- zot e auth: session desde a Task 11, ninguem sem sessao deveria alcancar o registry pelo proxy"

# A sonda prova o outro lado: um servico private/auth:none continua sendo
# proxied de verdade pelo subdominio, com o Caddy real (nao so o texto que os
# golden files de internal/caddy verificam).
code=$(curl -sk --resolve probe.denanis.lan:443:127.0.0.1 -o /tmp/e2e-probe-body \
  -w '%{http_code}' https://probe.denanis.lan/ 2>/dev/null || true)
[ "$code" = "200" ] || fail "sonda de roteamento (dev) devolveu $code por subdominio, quer 200"
grep -q ok /tmp/e2e-probe-body || fail "corpo da sonda de roteamento nao veio dela mesma"

echo "8b. IPv6: dnsmasq nunca publica AAAA, e a allowlist so abre ::1/128 (nao LAN IPv6 real)"
# Duas metades da mesma decisao deliberada -- ver a nota grande em
# deploy/dnsmasq-homelab.conf e em deploy/homelab.yml. O risco real nao e o
# 403 em si: e alguem publicar um AAAA no futuro sem estender lan_cidrs, e
# todo cliente IPv6 passar a tomar 403 em silencio, sem ninguem perceber por
# que.
#
# Metade 1 (allowlist): direto no Caddyfile gerado, sem depender de
# ferramenta nenhuma. So ::1/128 pode aparecer como entrada IPv6; qualquer
# faixa IPv6 mais ampla aqui significaria LAN IPv6 real liberada sem ser
# uma decisao deliberada e documentada.
allow_line=$(grep -o '@fora not remote_ip .*' /etc/homelab/caddy/Caddyfile | head -1 || true)
[ -n "$allow_line" ] || fail "nao encontrei a linha da allowlist (@fora not remote_ip) no Caddyfile gerado"
if echo "$allow_line" | tr ' ' '\n' | grep -E ':' | grep -vx '::1/128' >/dev/null; then
  fail "allowlist do Caddyfile tem uma entrada IPv6 alem de ::1/128 -- LAN IPv6 real parece ter sido liberada sem decisao deliberada"
fi
echo "$allow_line" | grep -q '::1/128' || fail "allowlist do Caddyfile perdeu a excecao ::1/128 -- sondas locais por loopback IPv6 quebrariam"

# Metade 2 (DNS): confere que o dnsmasq de fato nunca sintetiza AAAA para o
# dominio. Precisa consultar a porta 53 crua com 'dig': 'getent ahostsv6'
# sozinho da FALSO POSITIVO aqui, porque a glibc sintetiza um endereco
# IPv4-mapeado (::ffff:a.b.c.d, via AI_V4MAPPED) para consultas v6 mesmo
# quando nao existe nenhum AAAA de verdade -- um detector ingenuo baseado
# em getent acusaria um sistema saudavel. 'dig' fala com a porta 53
# diretamente e nao tem esse problema.
if ! command -v dig >/dev/null 2>&1; then
  apt-get install -y dnsutils >/dev/null 2>&1 || apt-get install -y bind9-dnsutils >/dev/null 2>&1 || true
fi
if command -v dig >/dev/null 2>&1; then
  aaaa=$(dig +short AAAA zot.denanis.lan @127.0.0.1 2>/dev/null || true)
  [ -z "$aaaa" ] || fail "dnsmasq respondeu AAAA para zot.denanis.lan ($aaaa) -- isso abre um caminho IPv6 real sem allowlist correspondente"
  a=$(dig +short A zot.denanis.lan @127.0.0.1 2>/dev/null || true)
  [ -n "$a" ] || fail "dnsmasq nao respondeu A para zot.denanis.lan -- dnsmasq nao esta servindo o dominio (instalado? deploy/dnsmasq-homelab.conf em /etc/dnsmasq.d/? deploy/bootstrap-dns.sh rodou?)"
  echo "  confirmado (via dig): dnsmasq responde A ($a) e nunca AAAA para zot.denanis.lan"
else
  # Sem dig (apt-get install falhou -- rede indisponivel?), cai para
  # getent, mas filtrando o endereco IPv4-mapeado sintetico para nao
  # confundir ele com um AAAA de verdade.
  if getent ahostsv6 zot.denanis.lan 2>/dev/null | grep -qv '^::ffff:'; then
    fail "dnsmasq esta publicando AAAA para zot.denanis.lan (via getent, dig indisponivel) -- isso abre um caminho IPv6 real sem allowlist correspondente"
  fi
  getent ahostsv4 zot.denanis.lan >/dev/null 2>&1 || fail "dnsmasq nao respondeu A para zot.denanis.lan (via getent, dig indisponivel)"
  echo "  confirmado (via getent, dig indisponivel): sem AAAA real, A responde"
fi

echo "9. X-Forwarded-For nao muda o remote_ip que a allowlist usa"
# Alvo mantido em probe.denanis.lan, nao movido de volta para zot.denanis.lan
# -- ver "Assercoes do Marco 1 atualizadas" no relatorio desta task. Nao e
# mais porque zot carece de bloco de site (tem, e allowlist propria, agora):
# e que usar zot aqui exigiria interpretar DOIS resultados possiveis para o
# mesmo sucesso -- 401 (passou a allowlist, barrado so por falta de sessao) e
# 403 (a allowlist confiou no X-Forwarded-For forjado, a regressao real que
# este passo existe para pegar) -- em vez de um unico 200 limpo. probe e
# auth: none e mantem este teste medindo so a allowlist, sem misturar com a
# camada de sessao que a Task 12 ja cobre em outro lugar.
code=$(curl -sk --resolve probe.denanis.lan:443:127.0.0.1 -o /dev/null -w '%{http_code}' \
  -H 'X-Forwarded-For: 203.0.113.1' https://probe.denanis.lan/ 2>/dev/null || true)
code=${code:-000}
# 203.0.113.1 e TEST-NET-3, nunca esta em lan_cidrs. Se a allowlist confiasse
# no header, isso daria 403; como o remote_ip real da conexao TCP e
# 127.0.0.1 (que esta em lan_cidrs), o esperado e 200. Isto tem que ser uma
# asercao de verdade, nao so uma nota impressa: e o unico jeito de o script
# pegar uma regressao que passasse a confiar em X-Forwarded-For do cliente.
[ "$code" = "200" ] || fail "codigo $code, queria 200 -- ou a sonda de roteamento parou de responder, ou (bem mais grave) a allowlist passou a confiar em X-Forwarded-For do cliente"

echo "10. o socket do homelabd responde"
curl -s --unix-socket /run/homelab/sock/homelabd.sock http://homelabd/services | grep -q zot || fail "API nao listou o zot"

echo "11. OnUnhealthy: o homelabd reinicia container unhealthy (codigo NOSSO)"
# Trocado do teste anterior, que alegava exercitar `restart: always` do dockerd e
# nao exercitava. Medido: `docker kill` externo deixa o container em exited com
# zero restarts, porque o Docker trata kill explicito como parada manual e a
# politica nao dispara; e matar o PID 1 de dentro nao funciona, porque o kernel
# ignora SIGKILL ao init do proprio namespace. `restart: always` e feature do
# Docker, nao nossa, e e praticamente intestavel de fora.
#
# O que E nosso, e nao tinha cobertura nenhuma, e o OnUnhealthy: nem o Docker nem
# o Compose reiniciam container por healthcheck, so por exit code, e essa logica e
# a unica razao de o homelabd manter um stream de eventos aberto.
#
# O canario vive em compose.dev.yml e recria /tmp/ok a cada start; o healthcheck
# so olha se o arquivo existe. Apagar o arquivo -> unhealthy -> o homelabd
# reinicia -> o start recria o arquivo -> healthy de novo.
homelab --dev apply >/dev/null || fail "apply com o overlay de dev falhou"
wait_for 30 "canario ficar healthy" \
  sh -c "docker inspect homelab-canary-1 --format '{{.State.Health.Status}}' 2>/dev/null | grep -q healthy"
# StartedAt, nao RestartCount: o RestartCount so conta reinicio disparado pela
# POLITICA do Docker, e o homelabd reinicia com `docker restart`, que nao
# incrementa esse contador. Medido -- a primeira versao deste passo falhava
# mesmo com o homelabd funcionando, e o log dele provava o contrario.
antes=$(docker inspect homelab-canary-1 --format '{{.State.StartedAt}}')
docker exec homelab-canary-1 rm -f /tmp/ok
wait_for 45 "homelabd reiniciar o canario depois de ficar unhealthy" \
  sh -c "[ \"\$(docker inspect homelab-canary-1 --format '{{.State.StartedAt}}')\" != \"$antes\" ]"
wait_for 30 "canario voltar a healthy depois do restart" \
  sh -c "docker inspect homelab-canary-1 --format '{{.State.Health.Status}}' 2>/dev/null | grep -q healthy"
echo "  o homelabd detectou unhealthy e reiniciou (StartedAt mudou)"

echo '11b. o watcher RECONECTA: matar o docker events nao pode desligar o restart'
# Este passo existe porque a versao anterior do daemon chamava dockerevents.Watch
# uma unica vez: qualquer coisa que derrubasse o stream (apt upgrade docker-ce,
# editar daemon.json, crash do dockerd) desligava PERMANENTEMENTE o restart de
# unhealthy, e o sistema seguia parecendo saudavel -- o daemon nao saia, a API
# respondia, o apply funcionava.
#
# A correcao (watchEventsWithRetry) tem tres testes unitarios verdes, mas nenhum
# deles prova que o runDaemon a CHAMA -- verificado por mutacao: trocar a chamada
# por um Watch unico nao quebra teste nenhum. Este passo e a unica coisa que
# verifica a ligacao de verdade.
pkill -f "docker events" || fail 'nao achei o subprocesso docker events: o watcher nao estava rodando'
sleep 8   # folga para o backoff de reconexao
pgrep -f "docker events" >/dev/null || fail "o watcher NAO reconectou: o restart de unhealthy morreu em silencio"

antes=$(docker inspect homelab-canary-1 --format '{{.State.StartedAt}}')
docker exec homelab-canary-1 rm -f /tmp/ok
wait_for 45 "homelabd reiniciar o canario DEPOIS da reconexao" \
  sh -c "[ \"\$(docker inspect homelab-canary-1 --format '{{.State.StartedAt}}')\" != \"$antes\" ]"
echo "  o watcher reconectou e o restart de unhealthy continua funcionando"

echo "12. auto_apply: editar compose.yml e o daemon aplica sozinho, sem comando manual"
before=$(journalctl -u homelabd --no-pager -q | grep -c 'apply concluido' || true)
sed -i 's/Registry/Registry OCI/' /etc/homelab/compose.yml
ok=0
for _ in $(seq 1 15); do
  sleep 1
  after=$(journalctl -u homelabd --no-pager -q | grep -c 'apply concluido' || true)
  if [ "$after" -gt "$before" ]; then
    ok=1
    break
  fi
done
# Sempre desfaz a edicao, sucesso ou falha, para nao deixar /etc/homelab/compose.yml sujo.
sed -i 's/Registry OCI/Registry/' /etc/homelab/compose.yml
[ "$ok" = 1 ] || fail "homelabd nao aplicou sozinho a mudanca em compose.yml dentro de 15s -- auto_apply ou o watcher de arquivos esta quebrado"
echo "  auto_apply confirmado via journalctl"
# Da folga para o apply do revert (a linha 'sed' de volta acima tambem
# dispara o watcher) assentar antes do proximo passo mexer nos containers.
sleep 3

echo "13. ida-e-volta de imagem OCI: build minimo, export oci-archive, homelab image import, docker pull, comparar digest"
# O passo 12 disparou um apply SEM --dev (o daemon roda sem o overlay), e com
# isso a porta 5000 do zot deixou de ser publicada no host. O regctl fala com o
# registry direto, sem passar pelo Caddy, entao precisa da porta. Reaplicar com
# o overlay a devolve; o daemon so reaplica quando um arquivo muda, e aqui nada
# muda, entao nao ha corrida.
# O daemon roda SEM o overlay de dev, entao ele e este passo disputam o mesmo
# estado: qualquer reaplicacao dele despublica a porta 5000 no meio do caminho.
# Parar o daemon aqui elimina a disputa em vez de tentar vencer a corrida.
#
# Isto tambem exercita, de graca, a propriedade de que matar o homelabd NAO
# derruba os containers: eles seguem rodando enquanto ele esta parado.
# O daemon roda SEM o overlay de dev, entao ele e este passo disputam o mesmo
# estado: qualquer reaplicacao dele despublica a porta 5000. Parar o daemon
# elimina a disputa, mas nao basta parar cedo: o revert do sed no passo 12
# dispara o watcher, e o apply resultante pode ainda estar em voo. Por isso
# esperamos o lock ficar livre antes de aplicar com o overlay.
#
# E as etapas lentas -- baixar o regctl, buildar a imagem -- ficam ANTES de
# publicar a porta, para a janela entre publicar e usar ser a menor possivel.
systemctl stop homelabd
docker compose -p homelab ps --status running --format '{{.Service}}' | grep -q caddy \
  || fail "parar o homelabd derrubou os containers -- ele deveria so parar de reconciliar"
# regctl nao vem instalado na VM: 'homelab image import' shell-a pra ele
# (internal/image/import.go). Instala o binario estatico do release do
# regclient. Se isso ou qualquer pre-requisito adiante falhar, este passo
# fica PULADO com motivo explicito -- nunca silenciosamente ausente -- e o
# resto da suite continua.
skip_reason=""

if ! command -v regctl >/dev/null 2>&1; then
  if curl -fsSL -o /usr/local/bin/regctl \
      https://github.com/regclient/regclient/releases/latest/download/regctl-linux-arm64; then
    chmod +x /usr/local/bin/regctl
  else
    skip_reason="nao consegui baixar regctl-linux-arm64 do GitHub releases (rede indisponivel? rate limit?)"
  fi
fi
if [ -z "$skip_reason" ] && ! regctl version >/dev/null 2>&1; then
  skip_reason="regctl foi baixado mas nao executa (binario errado para esta arquitetura/SO?)"
fi

tar_path=""
if [ -z "$skip_reason" ]; then
  workdir=$(mktemp -d)
  printf 'FROM scratch\nCOPY marker /marker\n' > "$workdir/Dockerfile"
  date > "$workdir/marker"
  tar_path="$workdir/e2e.oci.tar"
  # Nunca docker-archive: recomprime e troca digests (ver o comentario de
  # pacote em internal/image/import.go). Tenta 'docker build --output' e cai
  # para 'docker buildx build --output' se o primeiro nao suportar o flag.
  if ! docker build --output "type=oci,dest=$tar_path" "$workdir" >/tmp/e2e-build.log 2>&1; then
    if ! docker buildx build --output "type=oci,dest=$tar_path" "$workdir" >>/tmp/e2e-build.log 2>&1; then
      skip_reason="nem 'docker build --output' nem 'docker buildx build --output' produziram um oci-archive (ver /tmp/e2e-build.log) -- BuildKit/buildx pode nao estar disponivel nesta instalacao do docker-ce"
    fi
  fi
fi

daemon_json_touched=0
if [ -z "$skip_reason" ]; then
  # Publica a porta do zot so para este teste (overlay de dev), para falar
  # com o registry direto em HTTP, sem passar pelo Caddy/TLS -- o alvo aqui
  # e o plumbing de import/pull, nao o caminho de producao.
  if ! docker compose -p homelab -f /etc/homelab/compose.yml -f /etc/homelab/compose.dev.yml \
      up -d zot --no-deps >/tmp/e2e-zot-dev.log 2>&1; then
    skip_reason="nao consegui publicar a porta 5000 do zot via compose.dev.yml (ver /tmp/e2e-zot-dev.log)"
  elif ! regctl registry set 127.0.0.1:5000 --tls disabled >/dev/null 2>&1; then
    skip_reason="'regctl registry set 127.0.0.1:5000 --tls disabled' falhou"
  fi
fi

if [ -z "$skip_reason" ]; then
  if [ ! -f /etc/docker/daemon.json ]; then
    echo '{"insecure-registries": ["127.0.0.1:5000"]}' > /etc/docker/daemon.json
    daemon_json_touched=1
  elif command -v python3 >/dev/null 2>&1; then
    cp /etc/docker/daemon.json /etc/docker/daemon.json.bak-e2e
    python3 - <<'PY'
import json
p = "/etc/docker/daemon.json"
d = json.load(open(p))
regs = d.setdefault("insecure-registries", [])
if "127.0.0.1:5000" not in regs:
    regs.append("127.0.0.1:5000")
json.dump(d, open(p, "w"), indent=2)
PY
    daemon_json_touched=1
  else
    skip_reason="/etc/docker/daemon.json ja existe e nao ha python3 para mesclar com seguranca -- adicione 127.0.0.1:5000 em insecure-registries a mao e rode de novo"
  fi
fi

if [ "$daemon_json_touched" = 1 ]; then
  systemctl restart docker
  sleep 2
  # O restart do dockerd derruba a conexao 'docker events' que
  # internal/dockerevents.Watch mantem aberta. cmd/homelab/daemon.go agora
  # reconecta sozinho com backoff (watchEventsWithRetry), entao isto nao e
  # mais estritamente necessario para restabelecer o watcher -- mas reinicia
  # o homelabd de qualquer forma, o que e deterministico (nao depende de
  # esperar o backoff assentar) e, de quebra, deixa /run/homelab limpo de
  # novo para quem for inspecionar a VM depois deste teste.
  systemctl restart homelabd || fail "homelabd nao reiniciou depois do restart do docker (causado por este proprio passo 13)"
  wait_for 60 "homelabd.sock voltar depois do restart do docker" test -S /run/homelab/sock/homelabd.sock
fi

if [ -z "$skip_reason" ]; then
  ref="127.0.0.1:5000/e2e-roundtrip:$(date +%s)"
  # Publicar a porta e a ULTIMA coisa antes do import, para a janela entre
  # publicar e usar ser minima: o apply do daemon disparado pelo revert do
  # passo 12 pode chegar atrasado e despublicar.
  wait_for 60 "o lock de apply ficar livre" sh -c "homelab --dev apply >/dev/null 2>&1"
  wait_for 30 "a porta 5000 do zot ser publicada" sh -c "curl -sf http://127.0.0.1:5000/v2/_catalog >/dev/null"
  if ! homelab image import "file://$tar_path" --as "$ref" >/tmp/e2e-import.log 2>&1; then
    fail "homelab image import falhou -- ver /tmp/e2e-import.log"
  fi
  pushed=$(regctl manifest digest "$ref") || fail "regctl nao leu o digest da imagem recem-importada"
  docker pull "$ref" >/dev/null || fail "docker pull nao trouxe de volta a imagem importada"
  pulled=$(docker inspect --format '{{index .RepoDigests 0}}' "$ref" | sed 's/^[^@]*@//') || \
    fail "docker inspect nao conseguiu ler o RepoDigest de $ref"
  [ "$pushed" = "$pulled" ] || fail "digest divergente na ida-e-volta: push=$pushed pull=$pulled -- oci-archive deveria preservar o digest bit a bit"
  echo "  digest preservado na ida-e-volta: $pushed"

  # Limpeza: derruba a porta publicada e volta o zot ao estado de producao
  # (sem a porta), removendo tambem a imagem de teste local. Falha aqui e so
  # aviso -- o teste em si (o digest acima) ja passou ou ja teria abortado.
  docker compose -p homelab -f /etc/homelab/compose.yml up -d zot --no-deps >/dev/null || \
    echo "  (aviso: nao consegui reverter a porta publicada do zot -- confira manualmente)"
  docker rmi "$ref" >/dev/null 2>&1 || true
else
  skip_note "passo 13 (ida-e-volta de imagem): $skip_reason"
fi

echo "14. preparando um segundo usuario sem a role admin (fulano) para o e2e"
# So agora, e nao antes: os passos 1-13 nunca autenticam ninguem -- sao os
# passos 14+ que precisam de login de verdade. As credenciais em si
# (samuel_password, fulano_password, visitante_password, session_key) ja
# foram escritas em secrets.yml no preambulo deste script, bem antes do
# passo 1 -- o PRE-apply do passo 2 ja precisa delas resolvidas, e esse e o
# primeiro apply de toda a suite (ver o comentario grande la, que explica a
# invariante inteira). Este passo cuida so da metade que genuinamente
# pertence a ele: inserir o USUARIO fulano em homelab.yml. A senha dele ja
# existe em secrets.yml desde antes do passo 1 rodar; este passo so precisa
# fazer o nome 'fulano' passar a EXISTIR, para a referencia !secret
# fulano_password ter alguem que a use.
#
# fulano ganha so a role 'casa' (nao superuser, ja existe em homelab.yml).
# samuel e superuser e alcancaria qualquer servico sozinho, entao ele nao
# prova barreira de role nenhuma -- por isso precisa de um segundo usuario.
# Nome escolhido para casar com o usuario de teste que o plano da Task 14 ja
# preve reaproveitar contra o zot. Anexado ao FIM do arquivo de proposito:
# users: e a ultima secao de deploy/homelab.yml (conferido no repo), entao
# manter a mesma indentacao ali basta para virar mais uma chave dentro do
# mapa users, sem precisar reabrir a secao.
# Guardado por grep: rodar este script duas vezes na mesma VM (comum ao
# depurar uma falha) nao pode duplicar a chave fulano: dentro de users --
# yaml.v3 nao erra em chave repetida, so deixa a ULTIMA ganhar, o que
# funcionaria por acidente mas deixaria o arquivo cada vez mais sujo a cada
# rerun.
if ! grep -q '^  fulano:' /etc/homelab/homelab.yml; then
  cat >> /etc/homelab/homelab.yml <<'YAML'

  fulano:
    password: !secret fulano_password
    roles: [casa]
    session_epoch: 1
YAML
fi

# O homelabd pode estar PARADO ou RODANDO neste ponto -- depende de qual
# ramo o passo 13 tomou (ele so reinicia o daemon dentro do bloco
# 'daemon_json_touched', condicional a regctl/build/rede terem funcionado
# la). Se estiver rodando, a edicao de homelab.yml acima e observada pelo
# watcher dele (cmd/homelab/daemon.go), e arma o debounce dele -- um
# 'homelab --dev apply' manual sem protecao poderia perder a corrida pelo
# lock nao-bloqueante de internal/apply/apply.go (lockApply) contra o apply
# que o proprio watcher dispara, a mesma familia de corrida que quebrava o
# passo 5 contra o apply de BOOT (ver o comentario do passo 2). Em vez de
# descobrir em qual dos dois estados o daemon esta, repetimos o proprio
# apply ate ele parar de perder a corrida -- a mesma tecnica que o passo 13
# ja usa contra o mesmo lock ("o lock de apply ficar livre"). Se o daemon
# estiver parado, a primeira tentativa ja basta e o loop nem chega a repetir.
wait_for 60 "apply depois de acrescentar fulano (ver /tmp/e2e-apply-usuarios.log)" \
  sh -c "homelab --dev apply >/tmp/e2e-apply-usuarios.log 2>&1"
wait_for 30 "eco.denanis.lan responder via forward-auth depois do apply" \
  sh -c "code=\$(curl -sk --resolve eco.denanis.lan:443:127.0.0.1 -o /dev/null -w '%{http_code}' https://eco.denanis.lan/cgi-bin/eco 2>/dev/null); [ \"\$code\" = 401 ]"
echo "  fulano (role casa, sem admin) esta no ar"

echo "15. login: credencial errada nao abre sessao, credencial certa abre (samuel)"
code=$(curl -sk --resolve denanis.lan:443:127.0.0.1 -o /dev/null -w '%{http_code}' \
  -X POST -d 'user=samuel&password=errada' https://denanis.lan/login 2>/dev/null || true)
[ "${code:-000}" = "401" ] || fail "senha errada para samuel devolveu ${code:-000}, queria 401"

jar=$(mktemp)
code=$(curl -sk --resolve denanis.lan:443:127.0.0.1 -c "$jar" -o /dev/null -w '%{http_code}' \
  -X POST -d "user=samuel&password=$E2E_SENHA" https://denanis.lan/login 2>/dev/null || true)
[ "${code:-000}" = "303" ] || fail "senha certa para samuel devolveu ${code:-000}, queria 303"
grep -q homelab_session "$jar" || fail "o login de samuel nao gravou o cookie de sessao"
echo "  samuel autenticado, cookie de sessao gravado"

echo "16. um usuario sem a role admin loga mas NAO alcanca um servico que exige admin -- e o backend nunca e tocado"
# fulano tem so a role 'casa' (nao superuser). samuel e superuser e
# alcancaria QUALQUER servico sozinho -- ele nao prova barreira de role
# nenhuma, so um segundo usuario sem a role prova isso.
#
# A asercao que importa aqui nao e so o 403: forward_auth do Caddy devolve a
# negacao do proprio /auth/verify (internal/portal/verify.go) direto para o
# cliente sem jamais abrir uma conexao com o backend do eco -- entao a prova
# de verdade e que o CONTADOR de requisicoes do eco (/tmp/hits dentro do
# container, ver deploy/compose.dev.yml) nao se move. Um forward_auth
# quebrado que ainda assim devolvesse 403 por outro motivo pareceria
# identico a este teste se ele so olhasse o codigo de status.
hits0=$(docker compose -p homelab exec -T eco cat /tmp/hits 2>/dev/null || echo 0)

jar_fulano=$(mktemp)
code=$(curl -sk --resolve denanis.lan:443:127.0.0.1 -c "$jar_fulano" -o /dev/null -w '%{http_code}' \
  -X POST -d "user=fulano&password=$E2E_SENHA" https://denanis.lan/login 2>/dev/null || true)
[ "${code:-000}" = "303" ] || fail "login de fulano devolveu ${code:-000}, queria 303"
grep -q homelab_session "$jar_fulano" || fail "login de fulano nao gravou cookie de sessao"

code=$(curl -sk --resolve eco.denanis.lan:443:127.0.0.1 -b "$jar_fulano" -o /dev/null -w '%{http_code}' \
  https://eco.denanis.lan/cgi-bin/eco 2>/dev/null || true)
[ "${code:-000}" = "403" ] || fail "fulano (sem a role admin) devolveu ${code:-000}, queria 403"

hits1=$(docker compose -p homelab exec -T eco cat /tmp/hits 2>/dev/null || echo 0)
[ "$hits1" = "$hits0" ] || fail "o contador do eco foi de $hits0 para $hits1 mesmo com a negacao -- o backend foi alcancado apesar do 403, a barreira de role nao esta bloqueando de verdade"
echo "  fulano negado com 403 e o backend do eco nao foi tocado (contador ficou em $hits0)"

echo "17. sem sessao: o Accept decide 401 (CLI/script) ou 302 (navegador) para o login"
# curl sem -H Accept manda "Accept: */*" por padrao -- e exatamente o
# caminho de um script ou uma CLI local, um proposito assumido deste
# homelab. Um 302 aqui devolveria a esse script a PAGINA HTML de login com
# 200 depois de seguido, que um caller que so olha o codigo leria como
# sucesso -- por isso o certo para quem nao pede HTML e 401 com
# X-Homelab-Login, nunca redirecionamento.
code=$(curl -sk --resolve eco.denanis.lan:443:127.0.0.1 -D /tmp/e2e-eco-401.hdr -o /dev/null \
  -w '%{http_code}' https://eco.denanis.lan/cgi-bin/eco 2>/dev/null || true)
[ "${code:-000}" = "401" ] || fail "sem sessao e sem Accept: text/html, o eco devolveu ${code:-000}, queria 401"
grep -qi '^X-Homelab-Login:' /tmp/e2e-eco-401.hdr || fail "o 401 sem sessao nao trouxe X-Homelab-Login -- um script nao teria pra onde ir. Headers em /tmp/e2e-eco-401.hdr"

# Um navegador de verdade manda "Accept: text/html,...". Aqui sim o certo e
# redirecionar (302) para a pagina de login -- um 401 seria mostrado ao
# usuario como uma tela de erro generica, sem levar a lugar nenhum.
code=$(curl -sk --resolve eco.denanis.lan:443:127.0.0.1 -o /dev/null -w '%{http_code}' \
  -H 'Accept: text/html' https://eco.denanis.lan/cgi-bin/eco 2>/dev/null || true)
[ "${code:-000}" = "302" ] || fail "sem sessao com Accept: text/html, o eco devolveu ${code:-000}, queria 302 para o login"
echo "  negociacao por Accept confirmada: 401 para CLI, 302 para navegador"

echo "18. PROPAGACAO DE IDENTIDADE: o servico recebe quem e o usuario e as roles"
# O passo que o plano chama de mais importante do projeto. Um teste de
# codigo de status passaria com o RBAC completamente quebrado: existe uma
# variante deste bug de forward-auth em que o proxy responde 200 e nao
# propaga identidade nenhuma, sem erro algum. Por isso a asercao e sobre o
# CORPO que o eco ecoou de volta, nao so o codigo.
corpo=$(curl -sk --resolve eco.denanis.lan:443:127.0.0.1 -b "$jar" https://eco.denanis.lan/cgi-bin/eco 2>/dev/null || true)
echo "$corpo" | grep -q '^user=samuel$' || fail "o eco nao recebeu a identidade de samuel. Recebeu: $corpo"
echo "$corpo" | grep -q '^roles=.*admin' || fail "o eco nao recebeu as roles de samuel. Recebeu: $corpo"

hits2=$(docker compose -p homelab exec -T eco cat /tmp/hits 2>/dev/null || echo 0)
[ "$hits2" -gt "$hits1" ] || fail "o contador do eco nao avancou depois de um acesso permitido (ficou em $hits2, era $hits1 apos a negacao do passo 16) -- ou o contador esta quebrado (e o passo 16 nao provou nada de verdade), ou o acesso nem chegou no backend"
echo "  identidade propagada pelo proxy (user=samuel, roles inclui admin); o contador confirma que desta vez o backend foi tocado"

echo "19. header forjado pelo cliente (X-Homelab-User, X-Homelab-Roles) NAO sobrevive"
# A outra metade da mesma invariante do passo 18. Sem isto, qualquer um vira
# admin so mandando um header proprio -- o Caddyfile ja descarta este header
# antes de tudo (passo 6 confere isso no texto gerado); aqui confirmamos
# contra um Caddy de verdade, no caminho ja autenticado.
corpo=$(curl -sk --resolve eco.denanis.lan:443:127.0.0.1 -b "$jar" \
  -H 'X-Homelab-User: root' -H 'X-Homelab-Roles: superuser' \
  https://eco.denanis.lan/cgi-bin/eco 2>/dev/null || true)
echo "$corpo" | grep -q '^user=samuel$' || fail "o header forjado pelo cliente sobreviveu. Recebeu: $corpo"
# grep -qv sozinho contra o corpo INTEIRO (varias linhas) seria fraco demais
# aqui: ele passa se QUALQUER linha nao contiver 'superuser', mesmo que a
# propria linha roles= contenha -- por isso a linha roles= e isolada primeiro
# (grep '^roles='), e so essa UNICA linha e checada contra 'superuser'.
echo "$corpo" | grep '^roles=' | grep -qv 'superuser' || fail "as roles forjadas pelo cliente sobreviveram. Recebeu: $corpo"
echo "  identidade propagada pelo proxy e o header forjado pelo cliente foi descartado"

echo "20. a view chega ao container por um mount de DIRETORIO -- trocar um titulo e reaplicar serve o valor NOVO, nunca o velho"
# Medido no Marco 1: um bind mount de ARQUIVO (nao de diretorio) prende o
# inode antigo, e tanto o apply quanto o reload continuam relatando sucesso
# enquanto o container serve para sempre o conteudo de antes -- foi assim
# que o Caddyfile quebrou naquela VM. paths.ViewDir existe especificamente
# para isto (ver o comentario em internal/paths), e o mount do portal em
# deploy/compose.yml e por diretorio inteiro -- este passo prova que a
# promessa se sustenta de ponta a ponta, nao so no texto do compose.yml, e
# nas duas direcoes (troca e volta), para nao aceitar um mount preso na
# direcao contraria por coincidencia de timing.
titulo_orig="Eco de identidade (so dev)"
titulo_novo="Eco de identidade (so dev) v2 mudou"
sed -i "s/homelab.title: $titulo_orig/homelab.title: $titulo_novo/" /etc/homelab/compose.dev.yml
# homelabd esta rodando desde o passo 2 (o unico jeito de ele estar parado
# aqui seria o passo 13 ter tomado o ramo de PULAR, que fica parado ate o
# passo 22b) -- entao, na maioria das rodadas, este 'sed' acabou de armar o
# debounce do watcher dele (compose.dev.yml e um dos quatro arquivos que
# cmd/homelab/daemon.go observa). Um 'homelab --dev apply' manual sem
# protecao logo em seguida disputaria o lock nao-bloqueante de
# internal/apply/apply.go (lockApply) contra o apply que o proprio watcher
# dispara -- a mesma familia de corrida que quebrava o passo 5 contra o
# apply de BOOT (ver o comentario do passo 2), so que aqui contra um apply
# disparado por ARQUIVO, nao por boot. wait_for repetindo o proprio apply
# (a mesma tecnica do passo 13, "o lock de apply ficar livre") resolve os
# dois casos sem precisar descobrir qual dos dois apply's vai vencer.
wait_for 30 "apply depois de trocar o titulo do eco (ver /tmp/e2e-apply-titulo.log)" \
  sh -c "homelab --dev apply >/tmp/e2e-apply-titulo.log 2>&1"
corpo=$(curl -sk --resolve denanis.lan:443:127.0.0.1 -b "$jar" https://denanis.lan/ 2>/dev/null || true)
if ! echo "$corpo" | grep -qF "$titulo_novo"; then
  sed -i "s/homelab.title: $titulo_novo/homelab.title: $titulo_orig/" /etc/homelab/compose.dev.yml
  # Sem wait_for aqui de proposito: isto e limpeza melhor-esforco ANTES de
  # um 'fail' que ja vai rodar na linha seguinte de qualquer jeito -- se o
  # wait_for interno estourasse o timeout, o 'fail' DELE (menos informativo)
  # substituiria o 'fail' de verdade logo abaixo, escondendo a causa real
  # da falha atras de um timeout de lock. '|| true' aceita que esta
  # tentativa possa perder a corrida e deixar o titulo sujo; o 'fail'
  # seguinte e o que importa.
  homelab --dev apply >/dev/null 2>&1 || true
  fail "depois de reaplicar com o titulo novo, a sidebar nao mostra o valor novo -- o mount da view pode estar preso a um inode antigo"
fi
sed -i "s/homelab.title: $titulo_novo/homelab.title: $titulo_orig/" /etc/homelab/compose.dev.yml
wait_for 30 "apply revertendo o titulo do eco (ver /tmp/e2e-apply-titulo-revert.log)" \
  sh -c "homelab --dev apply >/tmp/e2e-apply-titulo-revert.log 2>&1"
corpo=$(curl -sk --resolve denanis.lan:443:127.0.0.1 -b "$jar" https://denanis.lan/ 2>/dev/null || true)
echo "$corpo" | grep -qF "$titulo_orig" || fail "depois de reverter, a sidebar nao voltou ao titulo original"
echo "$corpo" | grep -qF "$titulo_novo" && fail "depois de reverter, a sidebar AINDA mostra o titulo novo -- mount preso, servindo conteudo velho de novo (agora na direcao contraria)"
echo "  a troca de titulo apareceu na sidebar nas duas direcoes -- a view chega por um mount de diretorio de verdade, nunca um inode preso"

echo "21. a sidebar so oferece o que a role de fato alcanca (nunca um link que o /auth/verify depois barraria)"
corpo=$(curl -sk --resolve denanis.lan:443:127.0.0.1 -b "$jar" https://denanis.lan/ 2>/dev/null || true)
echo "$corpo" | grep -q 'Registry' || fail "samuel (superuser) nao viu o Registry na sidebar"
echo "$corpo" | grep -qF "$titulo_orig" || fail "samuel (superuser) nao viu o Eco na sidebar"

corpo_fulano=$(curl -sk --resolve denanis.lan:443:127.0.0.1 -b "$jar_fulano" https://denanis.lan/ 2>/dev/null || true)
echo "$corpo_fulano" | grep -q 'Registry' && fail "fulano (sem a role admin) viu o Registry na sidebar -- ofereceria um link que o /auth/verify barraria depois"
echo "$corpo_fulano" | grep -qF "$titulo_orig" && fail "fulano (sem a role admin) viu o Eco na sidebar -- mesmo problema"
echo "  sidebar coerente com o /auth/verify para os dois usuarios"

echo "22. o rate limiter do login usa o cliente real, nunca o X-Forwarded-For que o cliente manda de fora de net_portal"
# HOMELAB_TRUSTED_PROXIES (deploy/compose.yml) e a propria subnet de
# net_portal -- o UNICO lugar de onde o X-Forwarded-For do Caddy pode
# legitimamente chegar. O Caddy, por sua vez, SEMPRE acrescenta a PROPRIA
# observacao do peer real como a ULTIMA entrada do header, nunca confiando
# no que o cliente mandou como prefixo (ver o comentario de
# lastForwardedFor em internal/portal/login.go) -- entao dois valores
# forjados diferentes, vindos do MESMO cliente real, tem que cair no mesmo
# balde do limiter. E exatamente essa propriedade que este passo mede.
#
# Fica por ultimo entre os passos de login "normais" de proposito: ele
# esgota de verdade o balde do cliente real por ate 1 minuto (NewLimiter(10,
# time.Minute), cmd/portal/main.go). Isso NAO quer dizer mais "nenhum passo
# depois daqui precisa logar de novo" -- os passos 26 e 27 (Task 14, o
# piloto) logam fulano e visitante depois deste, do MESMO endereco real, e
# tomariam 429 se rodassem dentro da mesma janela de 1 minuto que este teste
# acabou de abrir. A espera no fim deste passo existe exatamente por isso --
# ver o comentario la embaixo.
ok=0
for _ in $(seq 1 20); do
  code=$(curl -sk --resolve denanis.lan:443:127.0.0.1 -o /dev/null -w '%{http_code}' \
    -X POST -d 'user=samuel&password=errada-de-proposito' \
    -H 'X-Forwarded-For: 203.0.113.50' https://denanis.lan/login 2>/dev/null || true)
  if [ "${code:-000}" = "429" ]; then
    ok=1
    break
  fi
done
[ "$ok" = 1 ] || fail "o rate limiter nunca ativou depois de repetidas tentativas com X-Forwarded-For: 203.0.113.50 -- o limiter pode estar quebrado (nao so o teste de balde compartilhado que segue)"

code=$(curl -sk --resolve denanis.lan:443:127.0.0.1 -o /dev/null -w '%{http_code}' \
  -X POST -d 'user=samuel&password=outra-errada-de-proposito' \
  -H 'X-Forwarded-For: 198.51.100.77' https://denanis.lan/login 2>/dev/null || true)
[ "${code:-000}" = "429" ] || fail "com um X-Forwarded-For DIFERENTE (198.51.100.77 em vez de 203.0.113.50), o login nao foi limitado (devolveu ${code:-000}) -- o balde do rate limiter parece estar sendo chaveado pelo X-Forwarded-For que o cliente manda, nao pelo cliente real que o Caddy observa. Qualquer um rotacionando o header ganharia tentativas de bcrypt ilimitadas"
echo "  dois X-Forwarded-For forjados diferentes, do mesmo cliente real, cairam no mesmo balde do rate limiter"

# Este passo gastou de proposito o balde do CLIENTE REAL (a maquina inteira
# rodando o e2e, do ponto de vista do limiter -- ver o comentario no topo
# deste passo), e o piloto (passos 26 e 27, mais adiante) precisa logar
# DUAS vezes desse mesmo endereco. Sem esperar aqui, o login de fulano no
# passo 26 chegaria dentro da mesma janela de 1 minuto do NewLimiter(10,
# time.Minute) e tomaria 429 em vez do 303 esperado -- nao porque a role ou
# a sessao estejam quebradas, so porque este teste ainda nao tinha
# devolvido o balde. Medido: foi exatamente isso que quebrou o passo 26
# numa rodada real ("login de fulano... devolveu 429, queria 303").
#
# A espera fica AQUI, no fim de quem gastou o balde, e nao em cada passo
# que loga depois -- assim os passos 26 e 27 continuam independentes e nao
# precisam saber nada sobre este teste, e o mesmo padrao de espera nao fica
# duplicado (e sujeito a divergir) em dois lugares.
#
# wait_for, nunca 'sleep 61': a janela de 1 minuto e uma PROPRIEDADE da
# configuracao do limiter (NewLimiter(10, time.Minute), cmd/portal/main.go),
# nao um numero magico deste script. Um 'sleep' fixo teria que ser
# reajustado a mao se essa janela mudasse -- flaky se ficasse curto demais,
# desperdicando tempo se ficasse longo demais, sem ninguem notar nenhum dos
# dois. Reconferir a condicao de verdade (login parar de tomar 429) se
# adapta sozinho a qualquer mudanca na configuracao do limiter. Timeout de
# 90s -- folga confortavel sobre a janela de 1 minuto.
#
# A senha errada (sem X-Forwarded-For nenhum desta vez, o caminho normal que
# os passos 26/27 tambem usam) e de proposito: uma vez que o balde libera,
# a resposta vira 401 (credencial invalida), nunca mais 429 -- um sinal
# inequivoco de que a requisicao chegou ate a checagem de senha, nao so "nao
# e mais 429" (que um curl sem resposta nenhuma, codigo vazio, tambem
# satisfaria por acidente).
wait_for 90 "o balde do rate limiter (cliente real) esvaziar depois deste teste" \
  sh -c "code=\$(curl -sk --resolve denanis.lan:443:127.0.0.1 -o /dev/null -w '%{http_code}' -X POST -d 'user=samuel&password=errada-de-proposito' https://denanis.lan/login 2>/dev/null || true); [ \"\$code\" = 401 ]"
echo "  balde do rate limiter livre de novo -- os passos 26 e 27 (piloto) podem logar sem tomar 429 por causa deste teste"

echo "22b. restart do homelabd com o portal no ar: RuntimeDirectoryPreserve + socket em diretorio proprio tem que segurar"
# Este passo existe porque um 'systemctl restart homelabd' de rotina -- o
# tipo de coisa que acontece em toda atualizacao do binario ou reboot do
# host, nao um bug raro -- costumava deixar o portal PERMANENTEMENTE sem
# conseguir subir de novo. Raiz medida numa VM real: deploy/homelabd.service
# declarava RuntimeDirectory=homelab sem RuntimeDirectoryPreserve, e o
# default do systemd para RuntimeDirectory e APAGAR /run/homelab inteiro
# quando o servico para. Com o daemon no ar, /run/homelab tinha apply.lock,
# homelabd.sock, secrets/ e view/; depois de 'systemctl stop homelabd', 'ls
# /run/homelab' dava "No such file or directory"; depois de subir de novo,
# os quatro voltavam, mas como INODES NOVOS. O container do portal tem
# /run/homelab/sock montado por bind -- um bind mount de ARQUIVO prende o
# inode antigo (mesma familia do bug do Caddyfile, ver o comentario de
# paths.CaddyDir), so que pior: aqui quem apaga o diretorio inteiro e um
# agente de FORA (systemd), entao acontece em toda reinicializacao de
# rotina do homelabd, nao so num bug de codigo especifico. O sintoma medido
# foi o runc recusando religar o container com "not a directory: are you
# trying to mount a directory onto a file (or vice-versa)", e a unica
# recuperacao era um 'docker rm -f' manual -- 'homelab apply' sozinho nunca
# se recuperava disso.
#
# A correcao tem duas partes e nenhuma basta sozinha (ver o comentario de
# paths.SocketDir e o do mount do portal em deploy/compose.yml):
# RuntimeDirectoryPreserve=yes impede o systemd de apagar /run/homelab (e
# portanto /run/homelab/sock) ao parar; e paths.SocketDir da ao socket um
# diretorio proprio para deploy/compose.yml montar por DIRETORIO, nao mais
# por arquivo -- porque o Listen do homelabd desvincula e recria o proprio
# socket a cada start mesmo com o pai preservado, entao preservar so o pai
# nao bastaria. Este passo prova as duas ao mesmo tempo: sem a primeira,
# /run/homelab/sock em si seria apagado e recriado, e o mount de diretorio
# do portal ficaria preso a um diretorio orfao, vazio para sempre; sem a
# segunda, o socket dentro do diretorio preservado ainda assim trocaria de
# inode e um mount de ARQUIVO ficaria preso ao antigo.
portal_id_antes=$(docker compose -p homelab ps -q portal)
[ -n "$portal_id_antes" ] || fail "nao encontrei o container do portal rodando antes do restart do homelabd"
started_antes=$(docker inspect --format '{{.State.StartedAt}}' "$portal_id_antes")

# Baseline: confere que /diag (internal/portal/diag.go) ja consegue falar
# com o homelabd ATRAVES do socket montado no portal, ANTES do restart. Sem
# isto, um /diag ja quebrado por outro motivo faria o resto deste passo
# passar por acidente -- silencio antes e depois nao prova nada. RuntimeIndisponivel
# (que renderiza a frase abaixo) so fica true quando o dial para o homelabd
# falha de dentro do container -- exatamente o sintoma de um mount preso a
# um inode morto (ver fetchStatuses em internal/portal/diag.go).
corpo=$(curl -sk --resolve denanis.lan:443:127.0.0.1 -b "$jar" https://denanis.lan/diag 2>/dev/null || true)
echo "$corpo" | grep -q 'estado de execucao indisponivel' && fail "/diag ja estava sem falar com o homelabd ANTES do restart -- baseline invalida, o resto deste passo nao provaria nada"

systemctl restart homelabd

# /run/homelab tem que existir de novo depois do restart -- checagem basica
# que este passo tem que fazer, mas sozinha ela NAO discrimina a correcao:
# o systemd recria o RuntimeDirectory ao SUBIR o servico de qualquer jeito,
# com ou sem RuntimeDirectoryPreserve (a flag so evita o apagamento no
# stop). A prova de verdade esta nas duas asercoes que seguem.
[ -d /run/homelab ] || fail "/run/homelab nao existe depois do restart do homelabd"
wait_for 60 "homelabd.sock novo aparecer em /run/homelab/sock" test -S /run/homelab/sock/homelabd.sock

portal_id_depois=$(docker compose -p homelab ps -q portal)
started_depois=$(docker inspect --format '{{.State.StartedAt}}' "$portal_id_depois" 2>/dev/null || true)
[ "$portal_id_depois" = "$portal_id_antes" ] || fail "o container do portal foi RECRIADO por causa do restart do homelabd (id era $portal_id_antes, virou $portal_id_depois) -- exatamente o defeito que este passo existe para pegar"
[ "$started_depois" = "$started_antes" ] || fail "o container do portal foi REINICIADO por causa do restart do homelabd (StartedAt era $started_antes, virou $started_depois), mesmo mantendo o id -- ele deveria ter ficado no ar sem ser tocado"

# A prova final: o portal ainda alcanca o homelabd pelo MESMO mount de
# socket que ja tinha desde antes do restart -- nao um mount novo, o
# container acima de nos nao foi recriado nem reiniciado. Sem qualquer uma
# das duas partes da correcao, este /diag volta a bater na frase de
# indisponibilidade, porque o mount continua vivo mas aponta para um inode
# que ninguem mais escuta.
corpo=$(curl -sk --resolve denanis.lan:443:127.0.0.1 -b "$jar" https://denanis.lan/diag 2>/dev/null || true)
echo "$corpo" | grep -q 'estado de execucao indisponivel' && fail "/diag parou de falar com o homelabd depois do restart -- o mount do socket no portal ficou preso a um inode morto"
echo "  /run/homelab sobreviveu, o portal nao foi recriado nem reiniciado, e continua alcancando o homelabd pelo mesmo mount de socket"

echo "23. logout invalida a sessao"
curl -sk --resolve denanis.lan:443:127.0.0.1 -b "$jar" -c "$jar" \
  -X POST -o /dev/null https://denanis.lan/logout 2>/dev/null || true
code=$(curl -sk --resolve eco.denanis.lan:443:127.0.0.1 -b "$jar" -o /dev/null -w '%{http_code}' \
  https://eco.denanis.lan/cgi-bin/eco 2>/dev/null || true)
[ "${code:-000}" = "401" ] || fail "depois do logout, sem Accept: text/html, o acesso devolveu ${code:-000}, queria 401 (mesma negociacao do passo 17 -- sem sessao)"
rm -f "$jar" "$jar_fulano"
echo "  logout confirmado: a sessao de samuel nao abre mais o eco"

echo "24. relatorios (o piloto): o job semanal grava um relatorio no volume, do jeito que o job de verdade faria"
# Escreve direto no volume nomeado que deploy/compose.yml declara para o
# piloto (relatorios-data), sem passar pelo app nem pelo proxy -- e assim
# que um job semanal de verdade colocaria um arquivo novo: ele so precisa de
# acesso ao volume, nunca de sessao nem de rota HTTP nenhuma. O nome do
# volume no Docker carrega o prefixo do projeto Compose (ComposeProject =
# "homelab", internal/paths/paths.go), entao "homelab_relatorios-data", nao
# so "relatorios-data" como aparece em deploy/compose.yml.
rel_arquivo="2026-w37.pdf"
rel_conteudo="relatorio de teste do piloto (task 14)"
docker run --rm -v homelab_relatorios-data:/data busybox:latest \
  sh -c "printf '%s' '$rel_conteudo' > /data/$rel_arquivo" \
  || fail "nao consegui gravar o relatorio de teste no volume homelab_relatorios-data"

rel_id=$(docker compose -p homelab ps -q relatorios)
[ -n "$rel_id" ] || fail "nao encontrei o container do piloto (relatorios) rodando -- ele deveria estar de pe desde o primeiro apply (passo 5), exatamente como zot e portal"
echo "  relatorio de teste gravado no volume: $rel_arquivo"

echo "25. relatorios: sem sessao, o piloto nunca e alcancado -- nem pelo status, nem pelo proprio log do app"
# A mesma negociacao dos passos 17 e 23: sem Accept: text/html, a resposta
# certa para quem nao tem sessao e 401 com X-Homelab-Login, nunca
# redirecionamento.
#
# A asercao abaixo existe pelo MESMO motivo do contador de hits do eco
# (passo 16): forward_auth do Caddy devolve a negacao do proprio
# /auth/verify direto para o cliente sem jamais abrir conexao com o backend
# -- um forward_auth quebrado que ainda assim devolvesse 401 por outro
# motivo pareceria identico a um funcionando de verdade se a unica prova
# fosse o codigo de status.
#
# A primeira versao deste passo tentava provar isso com bytes de rede do
# container (docker stats --format {{.NetIO}}), porque o piloto nao tinha
# contador de hits proprio como o eco. Essa medicao se revelou um cara-ou-
# coroa: o proprio HEALTHCHECK do container (-healthcheck, GET periodico a
# cada 30s contra 127.0.0.1:8080/healthz) tambem move o NetIO, entao o passo
# passava ou falhava dependendo so de onde o tick de 30s caia -- medido
# contra a VM real, NetIO mudou 70 bytes num intervalo de 14s sem nenhuma
# requisicao de teste nenhuma. A correcao de verdade foi acrescentar log por
# requisicao ao proprio app (services/relatorios/main.go, logMiddleware --
# isto NAO e codigo de autenticacao, so observabilidade: o app continua sem
# decidir nada a partir do header, so o registra, do mesmo jeito que a
# pagina so o exibe) e comparar aqui contra "docker logs" filtrando pelo
# CAMINHO exato da requisicao. "/healthz" nunca bate com o "/" que este
# passo pede, entao o healthcheck nao contamina mais esta asercao, do jeito
# que nenhuma medicao de rede conseguia garantir.
logs_antes=$(docker logs "$rel_id" 2>&1 | wc -l)
code=$(curl -sk --resolve relatorios.denanis.lan:443:127.0.0.1 -D /tmp/e2e-relatorios-401.hdr -o /dev/null \
  -w '%{http_code}' https://relatorios.denanis.lan/ 2>/dev/null || true)
[ "${code:-000}" = "401" ] || fail "relatorios sem sessao devolveu ${code:-000}, queria 401"
grep -qi '^X-Homelab-Login:' /tmp/e2e-relatorios-401.hdr || fail "o 401 sem sessao no piloto nao trouxe X-Homelab-Login -- um script nao teria pra onde ir"
log_novo=$(docker logs "$rel_id" 2>&1 | tail -n "+$((logs_antes + 1))")
echo "$log_novo" | grep -q '"caminho":"/"' && fail "o piloto LOGOU uma requisicao ao caminho / mesmo sem sessao -- o backend foi alcancado apesar do 401, o forward_auth nao esta bloqueando de verdade. Log novo: $log_novo"
echo "  sem sessao: 401 com X-Homelab-Login, e o proprio log do piloto confirma que o backend nunca viu a requisicao"

echo "26. relatorios: quem tem a role casa alcanca o piloto, ve o relatorio, baixa o conteudo, e o app recebe a identidade propagada"
jar_relatorios_fulano=$(mktemp)
code=$(curl -sk --resolve denanis.lan:443:127.0.0.1 -c "$jar_relatorios_fulano" -o /dev/null -w '%{http_code}' \
  -X POST -d "user=fulano&password=$E2E_SENHA" https://denanis.lan/login 2>/dev/null || true)
[ "${code:-000}" = "303" ] || fail "login de fulano (para o teste do piloto) devolveu ${code:-000}, queria 303"
grep -q homelab_session "$jar_relatorios_fulano" || fail "login de fulano (para o teste do piloto) nao gravou cookie de sessao"

# Controle positivo, de proposito, antes dos passos 25 e 27 (que so provam
# AUSENCIA de log): se a comparacao contra "docker logs" estivesse quebrada
# de alguma forma (um campo renomeado, um grep no formato errado), tanto o
# 25 quanto o 27 passariam por acidente -- "nao achei nada" e sempre
# verdade quando a propria busca esta quebrada. Este passo e o unico dos
# tres que prova que a comparacao ACHA alguma coisa quando deveria achar.
logs_antes=$(docker logs "$rel_id" 2>&1 | wc -l)
corpo=$(curl -sk --resolve relatorios.denanis.lan:443:127.0.0.1 -b "$jar_relatorios_fulano" \
  https://relatorios.denanis.lan/ 2>/dev/null || true)
echo "$corpo" | grep -qF "$rel_arquivo" || fail "fulano tem a role casa e nao viu o relatorio na listagem do piloto. Recebeu: $corpo"
echo "$corpo" | grep -q 'voce entrou como fulano' || fail "o piloto nao recebeu a identidade de fulano propagada pelo proxy (X-Homelab-User). Recebeu: $corpo"
log_novo=$(docker logs "$rel_id" 2>&1 | tail -n "+$((logs_antes + 1))")
echo "$log_novo" | grep -q '"caminho":"/"' || fail "o piloto NAO logou a requisicao de fulano ao caminho / -- controle positivo falhou, a comparacao de log pode estar quebrada (e entao os passos 25 e 27 nao provariam nada). Log novo: $log_novo"
echo "$log_novo" | grep -q '"usuario":"fulano"' || fail "o log do piloto nao registrou usuario=fulano para a requisicao permitida -- a identidade propagada nao esta chegando ao log. Log novo: $log_novo"

logs_antes=$(docker logs "$rel_id" 2>&1 | wc -l)
baixado=$(curl -sk --resolve relatorios.denanis.lan:443:127.0.0.1 -b "$jar_relatorios_fulano" \
  "https://relatorios.denanis.lan/arquivo/$rel_arquivo" 2>/dev/null || true)
[ "$baixado" = "$rel_conteudo" ] || fail "download do relatorio pelo proxy devolveu conteudo diferente do gravado no volume. Esperava [$rel_conteudo], recebeu [$baixado]"
log_novo=$(docker logs "$rel_id" 2>&1 | tail -n "+$((logs_antes + 1))")
echo "$log_novo" | grep -qF "\"caminho\":\"/arquivo/$rel_arquivo\"" || fail "o piloto NAO logou o download de $rel_arquivo. Log novo: $log_novo"
echo "  fulano (role casa) alcancou o piloto, viu e baixou o relatorio, e tanto o corpo quanto o proprio log do app confirmam a identidade propagada"

echo "27. relatorios: autenticado mas SEM a role casa toma 403, e o piloto nunca e tocado -- nem pelo status, nem pelo proprio log do app"
# visitante existe so para este teste (role 'visita', deploy/homelab.yml --
# ver o comentario la para o motivo de precisar de uma SEGUNDA role
# nao-superuser). samuel e superuser e alcancaria o piloto de qualquer
# jeito (ver authz.Decide, internal/authz/authz.go), entao ele nao prova
# barreira nenhuma; fulano, no passo 26, tem casa e prova so o lado
# POSITIVO. Precisa de um terceiro usuario, autenticado de verdade mas sem a
# role que o piloto exige, para o lado negativo ser uma prova real. Mesma
# senha de teste, mesmo hash reaproveitado (ver o comentario do passo 14).
#
# Ao contrario do passo 14 (que edita homelab.yml/secrets.yml com o homelabd
# PARADO e aplica pela CLI), o homelabd esta rodando desde o passo 22b.
#
# A primeira versao deste passo nao aplicava nada sozinha: so editava os
# arquivos e esperava o AUTO_APPLY do daemon rodar por conta propria (a
# mesma tecnica do passo 12), para nunca disputar o lock de apply com o
# watcher. Isso quebrou numa rodada real: "homelabd nao aplicou sozinho a
# criacao de visitante dentro de 15s". Medido pelo coordenador: nao era o
# watcher (editar homelab.yml dispara o debounce normalmente) nem o timeout
# (um ciclo de auto_apply sem nada para recriar leva uns 3s). Era o MESMO
# lock nao-bloqueante de internal/apply/apply.go (lockApply) rodando na
# direcao CONTRARIA -- desta vez o apply AUTOMATICO do watcher e que perdia
# a corrida contra outro apply (manual, de algum passo vizinho, ou uma
# rodada anterior deste mesmo) ainda segurando o lock, e como e o apply do
# watcher que escreveria visitante na view, o wait deste passo estourava o
# timeout esperando algo que nunca ia acontecer a tempo. Confiar no
# auto_apply nao evita a corrida pelo lock -- so troca qual lado perde, e
# tira do passo o controle de QUANDO (e SE, dentro do timeout) a mudanca
# chega.
#
# A correcao: este passo aplica por conta propria, com o mesmo padrao
# protegido que os passos 13, 14 e 20 ja usam -- wait_for repetindo o
# proprio 'homelab apply' ate o lock ficar livre, em vez de esperar o
# watcher conseguir a vez dele por fora do controle do passo.
#
# Isto NAO e desconfianca do auto_apply, nem substitui a cobertura dele: o
# passo 12 e quem prova, de verdade, que o daemon aplica sozinho sem
# comando manual nenhum, e ele continua passando exatamente como antes.
# Este passo so precisa que visitante EXISTA na view antes de logar como
# ele -- nao precisa provar de novo que o watcher funciona, so aplicar de
# um jeito deterministico, que o proprio passo controla.
if ! grep -q '^  visitante:' /etc/homelab/homelab.yml; then
  cat >> /etc/homelab/homelab.yml <<'YAML'

  visitante:
    password: !secret visitante_password
    roles: [visita]
    session_epoch: 1
YAML
fi
# visitante_password NAO e escrito aqui: o preambulo deste script (antes
# do passo 1) ja provisiona ele de antemao, junto com samuel_password e
# fulano_password, exatamente para este passo poder acrescentar o usuario
# visitante sem precisar tocar em secrets.yml de novo -- ver o comentario
# grande no preambulo para o motivo (secrets.yml precisa concordar com
# qualquer homelab.yml que o e2e possa encontrar em TODO ponto em que um
# apply rodar, o que inclui o pre-apply do passo 2, bem antes deste passo
# sequer comecar -- nao so os passos imediatamente seguintes a este).

wait_for 60 "apply depois de acrescentar visitante (ver /tmp/e2e-apply-visitante.log)" \
  sh -c "homelab --dev apply >/tmp/e2e-apply-visitante.log 2>&1"
# So o apply ter tido sucesso nao basta como prova: o mesmo arquivo
# /run/homelab/view/portal.json que este apply acabou de reescrever e o que
# o portal LE (montado em /run/homelab/view, ver o comentario do mount dele
# em deploy/compose.yml) -- confere direto nele que visitante de fato esta
# la antes de tentar logar como ele. Sem isto, um apply que por algum
# motivo tivesse reconciliado um estado sem visitante (por exemplo, se
# duas copias deste passo rodassem em paralelo e uma vencesse o lock com
# uma leitura mais velha do arquivo) deixaria a asercao de login logo
# abaixo falhar com um 401 confuso, em vez de apontar para a causa real.
wait_for 30 "visitante aparecer na view do portal" \
  sh -c "grep -q '\"visitante\":' /run/homelab/view/portal.json 2>/dev/null"

jar_relatorios_visitante=$(mktemp)
code=$(curl -sk --resolve denanis.lan:443:127.0.0.1 -c "$jar_relatorios_visitante" -o /dev/null -w '%{http_code}' \
  -X POST -d "user=visitante&password=$E2E_SENHA" https://denanis.lan/login 2>/dev/null || true)
[ "${code:-000}" = "303" ] || fail "login de visitante devolveu ${code:-000}, queria 303"
grep -q homelab_session "$jar_relatorios_visitante" || fail "login de visitante nao gravou cookie de sessao"

# As duas linhas acima nao sao so uma checagem de login: sao o que impede
# a asercao de log logo abaixo de passar POR ACIDENTE. Se o login de
# visitante tomasse 429 (balde do rate limiter ainda cheio -- ver o
# comentario no fim do passo 22, que agora espera o balde esvaziar
# exatamente para isto nunca acontecer aqui) em vez de negar por falta de
# sessao, o cookie jar ficaria vazio, a requisicao ao piloto mais abaixo
# chegaria SEM sessao nenhuma, e o log dela tambem apareceria vazio -- pelo
# motivo ERRADO (nunca logou) em vez do motivo CERTO (logou, mas a role
# barrou). O "[ ... ] || fail" acima aborta o passo ali mesmo, com uma
# mensagem que aponta para o login, ANTES de qualquer requisicao chegar
# perto do piloto -- entao a asercao de log so roda depois de confirmado
# que existe uma sessao de verdade, nunca teria como passar vazia pelo
# motivo errado.
#
# Este e o passo mais importante dos cinco: prova que a negacao acontece NO
# PROXY, e que o servico e alcancado nem sequer uma vez. O passo 26, logo
# acima, ja e o controle positivo que garante que esta comparacao de log
# ACHA a requisicao quando ela de fato chega -- sem aquele controle, este
# "nao achei nada" nao provaria nada por si so.
logs_antes=$(docker logs "$rel_id" 2>&1 | wc -l)
code=$(curl -sk --resolve relatorios.denanis.lan:443:127.0.0.1 -b "$jar_relatorios_visitante" -o /dev/null -w '%{http_code}' \
  https://relatorios.denanis.lan/ 2>/dev/null || true)
[ "${code:-000}" = "403" ] || fail "visitante (autenticado, sem a role casa) devolveu ${code:-000} no piloto, queria 403"
log_novo=$(docker logs "$rel_id" 2>&1 | tail -n "+$((logs_antes + 1))")
echo "$log_novo" | grep -q '"caminho":"/"' && fail "o piloto LOGOU a requisicao de visitante ao caminho / mesmo sem a role casa -- o backend foi alcancado apesar do 403, a barreira de role nao esta bloqueando de verdade. Log novo: $log_novo"
echo "  visitante autenticado (sem a role casa) recusado com 403, e o proprio log do piloto confirma que o backend nunca foi tocado -- a role barra de verdade, e o app piloto nao tem uma linha de autenticacao"
rm -f "$jar_relatorios_fulano" "$jar_relatorios_visitante"

echo "28. relatorios: o healthcheck do container reporta healthy"
# Os passos 24-27 acima so provam que o processo responde requisicoes HTTP
# normais -- nunca que o HEALTHCHECK do compose.yml (que chama o binario com
# a flag -healthcheck, separada de qualquer rota HTTP normal) de fato
# funciona. Sem isto, uma imagem FROM scratch cujo -healthcheck nunca
# respondesse certo ficaria travada em 'starting' para sempre ou, pior,
# presa num ciclo eterno de restart pelo OnUnhealthy do homelabd (o mesmo
# codigo que o passo 11 ja prova contra o canario de dev) sem que nenhum
# outro passo deste e2e tivesse notado.
wait_for 40 "o piloto (relatorios) ficar healthy" \
  sh -c "docker inspect $rel_id --format '{{.State.Health.Status}}' 2>/dev/null | grep -q healthy"
echo "  o piloto reporta healthy -- o HEALTHCHECK do compose.yml (-healthcheck) funciona de verdade, nao so o resto do processo"

systemctl start homelabd
wait_for 30 "homelabd voltar a servir o socket" \
  sh -c "curl -s --unix-socket /run/homelab/sock/homelabd.sock http://homelabd/services >/dev/null"

echo "TODOS OS PASSOS PASSARAM"
if [ -n "$SKIPPED" ]; then
  echo "(com pulos explicitos, nao silenciosos):"
  echo -e "$SKIPPED"
fi

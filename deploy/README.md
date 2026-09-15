# Instalacao — Marco 1 (plano de controle)

Procedimento completo para levar os artefatos deste diretorio de um checkout
do repositorio ate um `homelabd` rodando e servindo `compose.yml` roteado por
subdominio, com TLS. Testado contra a VM de desenvolvimento (`limactl`,
Debian 13 arm64); os mesmos comandos valem para o Pi trocando `limactl shell
<vm> --` por `ssh` para a maquina alvo.

Os comandos exatos abaixo foram validados na VM de desenvolvimento (ver
`.superpowers/sdd/2026-09-09-homelab-marco-1-plano-de-controle/task-13-report.md`
para o relatorio original). Adapte os nomes de host/VM ao seu ambiente.

**Antes de comecar — os arquivos deste diretorio nao sao todos para uso
direto em producao:**

- `deploy/homelab.yml` e `deploy/secrets.example.yml` sao **exemplos**,
  escritos e testados contra a VM de desenvolvimento. O hash bcrypt em
  `secrets.example.yml` (`$2y$10$troque-isto...`) e um placeholder invalido —
  gere o seu de verdade (passo 4 abaixo) antes de subir o daemon com ele.
  `homelab.yml` declara `domain: denanis.lan`, que e a decisao deliberada do
  §4.3 do spec e nao muda entre VM e Pi; o que muda e o **IP** para o qual
  esse dominio resolve — `bootstrap-dns.sh` (passo 6) detecta o IP da maquina
  onde ele roda automaticamente, entao confirme que esta rodando na maquina
  certa (o Pi, nao a VM) antes de considerar a instalacao valida para
  producao.
- `deploy/compose.dev.yml` **nunca** vai para o Pi: `build:` e recusado fora
  do modo dev, e o overlay existe so para a VM/desenvolvimento (ver §9 do
  spec).

## 0. Pre-requisitos

- Ferramenta de copia para a maquina alvo (`limactl copy` para a VM de dev,
  `scp`/`rsync` para o Pi).
- A maquina alvo com Docker CE instalado (`docker compose` como subcomando,
  nao o binario `docker-compose` antigo) e systemd.
- Go no Mac para o build (`go.mod` pede `go 1.24`).

## 1. Build (sempre no Mac — nunca no Pi, ver §2 do spec)

```bash
go mod tidy   # defensivo, pode ser no-op
make build    # CGO_ENABLED=0 GOOS=linux GOARCH=arm64, baseline ARMv8.0 (sem GOARM64)
```

Produz `bin/homelab`. **Nunca** definir `GOARM64` nem compilar com
`-mcpu=native`: o Cortex-A53 do Pi 3 nao tem LSE atomics nem extensoes de
criptografia, e um binario compilado para elas roda na VM (Apple Silicon) e
da `SIGILL` no Pi — esse erro so aparece no hardware real.

## 2. Copiar os artefatos para a maquina alvo

```bash
HOST=pios   # troque pelo nome da VM (limactl) ou pelo host/IP do Pi (ssh)

limactl copy bin/homelab $HOST:/tmp/homelab
limactl copy deploy/compose.yml deploy/compose.dev.yml deploy/homelab.yml \
  deploy/zot-config.json $HOST:/tmp/
limactl copy deploy/homelabd.service $HOST:/tmp/
limactl copy deploy/secrets.example.yml $HOST:/tmp/
limactl copy deploy/dnsmasq-homelab.conf deploy/bootstrap-dns.sh $HOST:/tmp/
```

(No Pi via `ssh`/`scp`, o equivalente e `scp <arquivos> pi@<host>:/tmp/`.)

## 3. Instalar o binario e a unit

```bash
limactl shell $HOST -- sudo bash -euo pipefail -c '
  install -m 0755 /tmp/homelab /usr/local/bin/homelab
  mkdir -p /etc/homelab
  install -m 0644 /tmp/compose.yml /tmp/compose.dev.yml /tmp/homelab.yml /tmp/zot-config.json /etc/homelab/
  install -m 0644 /tmp/homelabd.service /etc/systemd/system/
  systemctl daemon-reload
'
```

`compose.dev.yml` so precisa ir para o Pi se voce pretende usar `homelab
--dev` la (normalmente nao). Copiar sem usar nao tem custo — `build:` continua
recusado fora do modo dev.

## 4. Segredos

**Nunca** instale `secrets.example.yml` sem trocar o hash. Gere um hash
bcrypt de verdade (cost 10, conforme o §7.2 do spec):

```bash
limactl shell $HOST -- docker run --rm httpd:alpine \
  htpasswd -nbB -C 10 samuel 'sua-senha-de-verdade' | cut -d: -f2
```

Edite `secrets.example.yml` localmente trocando o hash de exemplo pelo valor
acima, copie de novo, e instale com o modo `0600` (a restricao global e
enforcada em `internal/config/secrets.LoadSecrets`, que recusa qualquer coisa
mais permissiva):

```bash
limactl copy secrets.example.yml $HOST:/tmp/secrets.yml   # ja com o hash trocado
limactl shell $HOST -- sudo install -m 0600 /tmp/secrets.yml /etc/homelab/secrets.yml
```

## 5. dnsmasq — pacote e allowlist

```bash
limactl shell $HOST -- sudo bash -euo pipefail -c '
  apt-get update
  apt-get install -y dnsmasq
'
```

## 6. dnsmasq — wildcard do dominio e liberacao da porta 53

`bootstrap-dns.sh` faz as duas coisas numa chamada so: instala
`dnsmasq-homelab.conf` em `/etc/dnsmasq.d/homelab.conf` com o IP real da
maquina (substitui o `192.168.1.50` de exemplo do arquivo versionado,
detectando o IP como o passo de instalacao do e2e faz), e libera a porta
53/UDP do `systemd-resolved` se for o caso (idempotente — ver o cabecalho do
proprio script para os detalhes).

```bash
limactl shell $HOST -- sudo bash /tmp/bootstrap-dns.sh
```

Esperado: uma linha `instalado /etc/dnsmasq.d/homelab.conf apontando
*.denanis.lan para <IP>`, seguida de `porta 53 livre -- nada a liberar` ou
`systemd-resolved esta ocupando a porta 53 -- liberando` (Debian 13 tem
`systemd-resolved` ativo por padrao, entao espere a segunda), terminando em
`dnsmasq no ar na porta 53`.

Se a captura do upstream do `systemd-resolved` falhar, o script agora falha
fechado (`exit 1`, sem tocar em `/etc/resolv.conf`) em vez de deixar a
maquina sem DNS externo com codigo de saida 0 — resolva o upstream a mao e
rode de novo.

## 7. Subir o `homelabd`

```bash
limactl shell $HOST -- sudo bash -euo pipefail -c '
  systemctl enable --now homelabd
  sleep 1
  systemctl status homelabd --no-pager
'
```

Verifique:

```bash
limactl shell $HOST -- sudo homelab validate
limactl shell $HOST -- sudo homelab status
```

Esperado: `validate` lista os servicos gerenciados sem erro (com o
`compose.yml` deste diretorio, so `zot`, com `homelab.exposure: internal`
desde a correcao do §6.5 — nao aparece rota nenhuma no Caddyfile em Marco 1
sem o portal). `status` mostra os containers rodando.

## 8. Mitigacoes de OOM sem swap (R5 do spec)

Tres mitigacoes, tres lugares diferentes — nenhuma substitui as outras:

1. **`homelabd`**: `MemoryMax=128M` + `Environment=GOMEMLIMIT=115MiB` ja
   estao em `deploy/homelabd.service` (instalado no passo 3) -- maior que o
   `mem_limit: 64m` dos outros tres processos (caddy/portal/zot, item 2
   abaixo e `deploy/compose.yml`) de proposito: `homelabd` e o unico
   processo Go da casa que shella para o CLI do docker (`docker ps`/`docker
   inspect`/`docker logs`, um processo filho de verdade por chamada,
   `cmd/homelab/state.go`), e esses filhos vivem DENTRO do cgroup de
   `homelabd`, contando contra o mesmo teto que o heap Go dele -- nenhum dos
   outros tres tem esse custo. Medido na VM: 64M nao bastava mesmo com
   fan-out de status limitado a 2 chamadas simultaneas (o pico chegou a 93%
   do teto antigo, e ate a versao SERIALIZADA, sem nenhuma concorrencia,
   ja chegava a 87%) -- ver `task-12-report.md` da Task 12 (marco 2/portal)
   sob "Teto de memoria do homelabd" para os numeros completos.
2. **Caddy**: `oom_score_adj: -500` ja esta no servico `caddy` de
   `deploy/compose.yml` (o Compose aceita como chave de servico, sem unit
   systemd nenhuma envolvida).
3. **dockerd**: fora do escopo dos artefatos deste repositorio (o `dockerd`
   roda na sua propria unit `docker.service`, gerenciada pelo pacote
   `docker-ce`, nao por nos) — mas precisa do mesmo tratamento, porque sem
   swap o OOM killer mira a maior RSS do sistema, que e o `dockerd`, nao
   necessariamente o servico que vazou. Instale um drop-in:

   ```bash
   limactl shell $HOST -- sudo bash -euo pipefail -c '
     mkdir -p /etc/systemd/system/docker.service.d
     printf "[Service]\nOOMScoreAdjust=-500\n" > /etc/systemd/system/docker.service.d/oom-score-adj.conf
     systemctl daemon-reload
     systemctl restart docker
   '
   ```

   `OOMScoreAdjust=` numa unit so afeta os processos daquela unit — por isso
   ele tem que ser aplicado separadamente ao `homelabd` (unit propria, passo
   3), ao Caddy (chave de servico no Compose, nao unit systemd) e ao
   `dockerd` (este drop-in). Um `OOMScoreAdjust=-500` so em
   `homelabd.service`, como o arquivo original desta task tinha antes da
   correcao, na pratica so protegia o `homelabd` (~12MB medidos, nunca alvo
   provavel do OOM killer) e nao fazia nada pelo `dockerd` nem pelo Caddy.

## 9. Verificacao completa

`test/e2e_test.sh` e auto-contido: ele mesmo sobe/gerencia o `homelabd` e
testa o ciclo inteiro (validate, apply, roteamento, TLS, allowlist, restart
de unhealthy, `auto_apply`, ida-e-volta de imagem OCI). Rode-o depois dos
passos acima:

```bash
limactl copy test/e2e_test.sh $HOST:/tmp/
limactl shell $HOST -- sudo bash /tmp/e2e_test.sh
```

Esperado: `TODOS OS PASSOS PASSARAM`, possivelmente com notas de `PULADO`
explicitas para pre-requisitos de ambiente ausentes (nunca silenciosas — se
aparecerem, o proprio texto do pulo diz o que investigar).

## 10. Medir o orcamento de memoria real

O §3 do spec e explicito: nenhum numero do orcamento foi medido em Raspberry
Pi 3 real, e o primeiro `free -m` no hardware o substitui.

```bash
limactl shell $HOST -- free -m
limactl shell $HOST -- ps -o rss=,comm= -C dockerd,containerd,homelab
limactl shell $HOST -- docker stats --no-stream --format 'table {{.Name}}\t{{.MemUsage}}'
```

No Pi de verdade, rode tambem o checklist completo do §14 do spec (cgroup de
memoria, `gpu_mem`, `journald` volatil, etc.) antes de considerar a instalacao
pronta para producao.

## Marco 2 — portal e forward-auth

A partir daqui `deploy/compose.yml` declara o servico `portal` (a interface
web e o alvo do `forward_auth` do Caddy) e devolveu o `zot` para roteado, com
`homelab.auth: session`. Desde a Task 14, o mesmo `compose.yml` tambem
declara `relatorios` -- o piloto, primeiro servico de verdade atras do login,
com `homelab.roles: casa` (role dedicada, ver `deploy/homelab.yml`) provando
que a barreira de role restringe mesmo quem nao a tem. Os passos 0-10 acima
continuam valendo sem mudanca nenhuma -- o que muda e que as imagens do
portal e do piloto precisam existir no Docker da maquina alvo antes do
primeiro `homelab apply` com este `compose.yml`, e que `secrets.yml` ganha
uma segunda chave.

### 11. Buildar a imagem do portal e leva-la ate a maquina alvo

**Nunca builda no Pi** (mesma razao do binario `homelab`, passo 1: o cartao
SD faria isto levar dezenas de minutos). Builda no Mac com `buildx --platform
linux/arm64`:

```bash
make image-portal
```

Isto builda `bin/portal` (ARMv8.0 puro, sem GOARM64 -- mesma razao do passo
1) e carrega a imagem `registry.denanis.lan/portal:dev` no Docker local do
Mac.

Leve a imagem ate a maquina alvo por **tarball**, nao por `docker push`
contra `registry.denanis.lan`: esse caminho tem um problema de bootstrap
proprio deste servico -- o `zot` que serviria a imagem do portal faz parte do
MESMO `compose.yml` que precisa da imagem do portal para poder subir a rota
dele em primeiro lugar, e mais, o `zot` agora exige a mesma sessao de login
que so o `portal` sabe emitir. `docker save`/`docker load` evita o problema
inteiro porque nunca fala com o registry:

```bash
docker save registry.denanis.lan/portal:dev -o bin/portal.tar
limactl copy bin/portal.tar $HOST:/tmp/portal.tar
limactl shell $HOST -- sudo docker load -i /tmp/portal.tar
```

(No Pi via `ssh`/`scp`, o equivalente e `scp bin/portal.tar pi@<host>:/tmp/`
e `ssh pi@<host> sudo docker load -i /tmp/portal.tar`.)

Depois do `docker load`, a tag `registry.denanis.lan/portal:dev` ja existe no
Docker local da maquina alvo. `docker compose up` (o que `homelab apply`
chama por baixo) so puxa uma imagem quando a tag pedida nao existe
localmente, entao o `portal` sobe sem depender do `zot` estar no ar.

### 11b. O piloto (relatorios): imagem, volume de dados, e onde o job semanal deve gravar

`deploy/compose.yml` ja declara o servico `relatorios` desde a Task 14 -- o
mesmo arquivo que o passo 13, logo abaixo, instala e aplica. Isso quer dizer
que a imagem do piloto **precisa existir no Docker da maquina alvo antes do
passo 13**, pela mesma razao do portal: sem ela localmente, `docker compose
up` tentaria puxar `registry.denanis.lan/relatorios:dev` do `zot`, que essa
altura ainda nem esta no ar roteado (e, uma vez no ar, exige a mesma sessao
que so o `portal` sabe emitir).

**Build (sempre no Mac, nunca no Pi -- mesma razao do passo 1 e do passo 11):**

```bash
make image-relatorios
```

Isto builda `bin/relatorios` (ARMv8.0 puro, sem `GOARM64` -- o Cortex-A53 nao
tem LSE atomics, e um binario compilado para elas da `SIGILL` no hardware
real) e carrega a imagem `registry.denanis.lan/relatorios:dev` no Docker local
do Mac. A imagem em si (`FROM scratch` + `COPY`, ver
`services/relatorios/Dockerfile`) e uma operacao de tar, praticamente de
graca -- o build caro e o `go build` cross-compilado que `make image-relatorios`
roda antes, exatamente como no portal.

**Leve a imagem ate a maquina alvo por tarball**, nunca por `docker push`
contra `registry.denanis.lan` -- mesmo motivo do portal (passo 11: o `zot`
exige sessao, e o piloto nao tem nenhum codigo de autenticacao para
apresentar uma):

```bash
docker save registry.denanis.lan/relatorios:dev -o bin/relatorios.tar
limactl copy bin/relatorios.tar $HOST:/tmp/relatorios.tar
limactl shell $HOST -- sudo docker load -i /tmp/relatorios.tar
```

(No Pi via `ssh`/`scp`, o equivalente e `scp bin/relatorios.tar
pi@<host>:/tmp/` e `ssh pi@<host> sudo docker load -i /tmp/relatorios.tar`.)

**O volume de dados.** `deploy/compose.yml` declara `relatorios-data` como
volume nomeado comum (nao `external: true`), entao `homelab apply` (passo 13)
o cria sozinho, vazio, na primeira vez que sobe o servico -- nao ha passo
manual obrigatorio aqui. O nome real que o Docker atribui carrega o prefixo
do projeto Compose (`ComposeProject = "homelab"`, `internal/paths/paths.go`):
`homelab_relatorios-data`, nao so `relatorios-data` como aparece no
`compose.yml`. Confirme com:

```bash
limactl shell $HOST -- sudo docker volume inspect homelab_relatorios-data
```

**Onde o job semanal deve gravar.** O job (fora do escopo deste repositorio)
so precisa escrever arquivos dentro desse volume -- nunca precisa de sessao,
de rota HTTP nem de falar com o processo `relatorios` de forma alguma, porque
o servico so LE o diretorio a cada requisicao (`services/relatorios/main.go`).
O container `relatorios` monta o volume `:ro` (compose.yml) -- defesa em
profundidade, ja que o servico nunca escreve nele -- entao o job precisa
escrever por FORA desse container, montando o mesmo volume nomeado num
container proprio (ou processo do host) com acesso de escrita. De um
script/cron no proprio Pi, o jeito mais simples e montar o volume num
container descartavel e copiar o arquivo para dentro:

```bash
docker run --rm -v homelab_relatorios-data:/data -v /caminho/do/relatorio.pdf:/tmp/relatorio.pdf \
  busybox cp /tmp/relatorio.pdf /data/relatorio.pdf
```

Duas regras que o job precisa respeitar, ambas aplicadas por
`services/relatorios/main.go`, nao por este runbook:

- **Extensao.** So arquivos terminados em `.pdf`, `.csv`, `.xlsx`, `.xls`,
  `.docx`, `.doc`, `.txt`, `.zip`, `.ods` ou `.json` aparecem na listagem
  (`extensaoRelatorio`) -- um `.tmp` que o job deixe para tras a meio de uma
  escrita fica invisivel na pagina, de proposito, mas continua ocupando
  espaco em disco ate ser limpo.
- **Retencao e so de EXIBICAO, nao de disco.** `RETENTION_WEEKS: "8"` (ja em
  `compose.yml`) limita quantos relatorios a pagina MOSTRA (os mais
  recentes primeiro), mas nada dentro do servico jamais apaga um arquivo --
  ele so lista e serve. Rotacionar/apagar relatorios antigos de verdade e
  responsabilidade do proprio job semanal (ou de um cron de limpeza
  separado), nao deste servico.

Nao ha convencao de nome exigida alem da extensao (o filtro nao olha o resto
do nome), mas `AAAA-wNN.ext` (ex.: `2026-w37.pdf`) ordena de forma legivel na
listagem, que exibe do mais novo para o mais antigo por ordem lexicografica
do nome.

Por fim, `relatorios` so aparece para quem tem a role `casa`
(`homelab.roles: casa` no `compose.yml`) -- conceda essa role a qualquer
usuario que deva ver a pagina, em `homelab.yml` (ver o comentario da role
`casa` la, e `test/e2e_test.sh` para um exemplo de ponta a ponta).

### 12. Gerar a chave de sessao

```bash
openssl rand -base64 48
```

Cole o resultado em `session_key` no `secrets.yml` local -- o mesmo arquivo
do passo 4, que ja tem `samuel_password` -- copie de novo para a maquina alvo
e reinstale com o mesmo `install -m 0600` do passo 4. `deploy/compose.yml`
referencia esse nome de segredo (`secrets: [session_key]` no servico
`portal`); sem ele no `secrets.yml` instalado, `homelab apply` recusa com
"compose.yml referencia o segredo session_key, que nao existe em
secrets.yml" em vez de aplicar pela metade.

**Atencao:** trocar `session_key` desloga todo mundo -- toda sessao assinada
com a chave antiga para de validar na hora. `cmd/portal` le a chave direto do
arquivo que o `secrets:` do Compose monta (nunca de variavel de ambiente:
`docker inspect` mostra `.Config.Env` em texto puro, e uma chave de
assinatura vazada quer dizer sessao de login forjada), entao a troca so tem
efeito depois que o container `portal` reiniciar com o `secrets.yml` novo
materializado -- o que o proximo `homelab apply` faz sozinho (Compose
recalcula o hash de config do servico a partir do CONTEUDO do segredo, entao
um `session_key` novo por si so ja forca a recriacao do container, mesmo sem
nenhuma outra mudanca no `compose.yml`).

### 13. Aplicar e verificar

```bash
limactl copy deploy/compose.yml $HOST:/tmp/
limactl shell $HOST -- sudo bash -euo pipefail -c '
  install -m 0644 /tmp/compose.yml /etc/homelab/
  homelab apply
  homelab validate
  homelab status
'
```

Esperado: `validate` lista `portal`, `zot` e `relatorios` (o `caddy` nunca
aparece -- nenhuma label `homelab.*`, e por isso nunca entra na lista de
gerenciados). Abrindo `https://denanis.lan` de um navegador na LAN deve
mostrar a tela de login do portal; depois de autenticar como `samuel`,
`https://zot.denanis.lan` e `https://relatorios.denanis.lan` devem exigir a
mesma sessao e responder normalmente -- `samuel` e superuser
(`deploy/homelab.yml`) e alcanca qualquer servico independente de role, entao
ele sozinho nao prova que a barreira de `homelab.roles: casa` do piloto
restringe de verdade quem nao tem essa role. Para provar a barreira, use um
usuario com `roles: [casa]` e outro sem -- `test/e2e_test.sh` (passos 26-27)
faz exatamente isso de ponta a ponta.

**Nota:** isto cobre o portal e a tela de login, nao o fluxo de
`docker push`/`homelab image import` de OUTRO servico contra o registry via
`registry.denanis.lan` em producao -- o nome roteado pelo Caddy para o `zot`
e `zot.denanis.lan` (nome do servico + dominio, a mesma regra de todo
servico roteado), nao `registry.denanis.lan` (o valor de `homelab.yml:
homelab.registry`), e o `zot` exige sessao de login, que um cliente de
registry por linha de comando nao sabe apresentar. Ver a secao de
preocupacoes do relatorio desta task -- isto nao bloqueia o portal, que este
runbook entrega por tarball (passo 11), mas bloqueia qualquer outro servico
que dependa de `docker push`/`homelab image import` chegando no `zot` de
producao pelo dominio, e fica para uma task futura resolver.

## Depois de um reboot (ou de qualquer coisa que limpe /run)

`/run` e tmpfs: um reboot da maquina alvo o esvazia por completo, exatamente
do mesmo jeito que `rm -rf /run/homelab` esvazia so a parte do homelab (ver
o comentario do passo 2 de `test/e2e_test.sh` para o defeito real que isso
ja causou neste projeto -- uma segunda rodada do e2e na mesma VM quebrava no
passo 8 por causa exatamente disto). `RuntimeDirectoryPreserve=yes`
(`deploy/homelabd.service`) so protege `/run/homelab` de um `systemctl
stop`/`restart` DA PROPRIA unit homelabd -- isso nao sobrevive a um reboot
do host, porque nesse caso o tmpfs inteiro desaparece antes de o systemd
sequer montar `/run` de novo, independente de qualquer flag da unit.

Isso importa porque o container do `portal` bind-monta dois diretorios sob
`/run/homelab` (`view` e `sock`, ver `deploy/compose.yml`). Um bind mount de
DIRETORIO fica preso ao inode que existia no momento em que o container foi
criado, nunca ao caminho -- entao depois de um reboot, o `portal` volta a
subir sozinho (`restart: always`), mas continua com os mounts antigos presos
a inodes que ja nao existem mais, mesmo com `/run/homelab` recriado do zero
pelo systemd com o conteudo certo.

**O sintoma nao e um erro obvio.** O container sobe, aceita conexao, e
`/auth/verify` responde 503 (nao consegue ler a view) em vez de autorizar ou
negar normalmente -- ou, dependendo do timing exato, enxerga uma view vazia
e nega todo mundo sem nenhuma mensagem apontando para o mount. Nao e um OOM
nem um crash: `docker inspect`/`homelab status` mostram o container no ar,
sem reinicio nenhum, o que torna facil gastar tempo procurando o problema no
lugar errado (segredos, DNS, TLS) antes de suspeitar do mount.

**Depois de qualquer reboot do Pi, ou de qualquer operacao manual que remova
`/run/homelab` com o container do portal ja existente, recrie o container**
em vez de so reiniciar algo:

```bash
limactl shell $HOST -- sudo bash -euo pipefail -c '
  docker rm -f $(docker compose -p homelab ps -q portal)
  homelab apply
'
```

`homelab apply` recria o container do zero contra o `/run/homelab` atual --
a remocao acima e o que forca isso a acontecer, porque `docker compose up`
nao recria sozinho um container cuja config no `compose.yml` nao mudou.
Um `systemctl restart homelabd` sozinho, ou um `docker compose restart
portal`, NAO bastam: nenhum dos dois recria o container, so reinicia o
processo dentro do mesmo container, com os mesmos mounts presos aos mesmos
inodes fantasma. Um reboot normal de rotina (atualizacao de kernel, queda de
energia) e o gatilho mais comum deste cenario -- nao so uma manutencao
manual em `/run`.

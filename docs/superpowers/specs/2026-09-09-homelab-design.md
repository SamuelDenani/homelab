# Homelab `denanis.lan` — design da v1

**Data:** 2026-09-09
**Status:** aprovado, pronto para virar plano de implementação
**Alvo final:** Raspberry Pi 3 Model B — 4× Cortex-A53, 1GB RAM, microSD, Ethernet 100Mbps
**Alvo da v1:** VM Lima Debian 13 arm64 limitada a 1GiB, num Mac Apple Silicon

---

## 1. Objetivo

Uma plataforma de nó único que roda serviços em containers na rede local, com um portal
web que lista as ferramentas disponíveis, autenticação com roles por serviço, e um arquivo
YAML declarativo como única interface de administração: adicionar um serviço ao homelab é
adicionar uma entry ao `homelab.yml`.

A v1 é uma **fatia vertical mínima** — atravessa todos os subsistemas de ponta a ponta com
um serviço piloto real, em vez de completar um subsistema de cada vez. O objetivo é provar
a arquitetura inteira cedo, rodando no ambiente de desenvolvimento, antes do hardware chegar.

## 2. Restrições

**1GB de RAM para tudo.** SO, daemon do Docker, proxy, auth, registry, portal, control plane
e os serviços do usuário. Sem swap (swap em microSD é escrita aleatória, o padrão que o cartão
pior suporta, e mata o cartão). Esta é a restrição dominante: uma solução que não cabe no
orçamento é inútil por mais adequada que seja em outros aspectos.

**microSD como disco.** ~23MB/s sequenciais e ~113 IOPS aleatórios medidos em cartões A1.
A VM de desenvolvimento faz 3,4GB/s — 50 a 150× mais rápido. Corolário de design: **nunca
buildar imagem no Pi.** Build acontece no Mac com `buildx --platform linux/arm64`.

**Ethernet no mesmo barramento USB do resto.** No Pi 3 a rede pendura no mesmo USB 2.0 das
portas. Disco e rede competem. Conselho de homelab escrito para Pi 4/5 sobre mover dados
para SSD USB não se aplica: aqui isso poria disco e rede no mesmo caminho crítico de servir HTTP.

**Cortex-A53 sem extensões de criptografia e sem LSE atomics.** A VM no Apple Silicon expõe
`aes pmull sha1 sha2 sha3 sha512 atomics`; o BCM2837 não expõe nenhum deles. Consequências:
TLS e hashing são feitos em software e são muito mais lentos, e qualquer binário compilado
com `-mcpu=native`, `-march=armv8.1-a` ou `GOARM64=v8.1` roda na VM e dá **SIGILL** no Pi.
**Compilar sempre em baseline ARMv8.0.**

## 3. Orçamento de memória

Teto de trabalho **~950MB**: 1024MB físicos menos `gpu_mem` menos reservas de kernel.
O default de `gpu_mem` em modelos de 1GB é 76MB; baixar para 16 no `config.txt` recupera 60MB.

| Componente | MB |
|---|---:|
| Pi OS Lite 64-bit, headless, enxugado | 110 |
| dockerd + containerd | 100 |
| containerd-shim × 4 + docker-proxy (80, 443) | 16 |
| journald volátil (`RuntimeMaxUse=32M`, teto imposto) | 32 |
| dnsmasq (apt, no host) | 1 |
| Caddy (proxy + TLS + CA interna, mesmo processo) | 16 |
| portal (Go: SPA + login + forward-auth) | 15 |
| homelabd (Go, binário systemd no host) | 20 |
| zot-minimal (registry OCI) | 22 |
| page cache reservado | 120 |
| **Stack** | **~452** |
| **Disponível para os serviços do usuário** | **~500** |

### Procedência dos números

**Nenhum número foi medido em Raspberry Pi 3 real.** Todos vêm de VMs arm64 (Lima/Colima)
em Apple Silicon, com kernel de nuvem. A ordenação relativa é confiável; a magnitude é
aproximada. Um erro de 50% já se manifestou durante a pesquisa: a estimativa inicial para
`dockerd`+`containerd` era 65MB, e a medição de controle deu 98–100MB de RssAnon com zero
containers. Os números de processos Go são sistematicamente enviesados para baixo, porque o
scavenger do Go devolve páginas justamente sob a pressão de memória que existia nas VMs
compartilhadas onde tudo foi medido.

**O primeiro `free -m` no hardware substitui esta tabela.** O orçamento deve ser refeito antes
de o `homelab.yml` de produção ser finalizado.

## 4. Decisões de arquitetura

| Decisão | Escolha | Motivo |
|---|---|---|
| Linguagem do servidor | **Go** | 9,1MB medidos para binário com SDK do Docker + HTTP, contra 45,5MB de um Node 22 vazio e 29,8MB de Python com docker-py. Binário estático, cross-compila do Mac, e o SDK oficial do Docker é em Go |
| Front | **SPA estática** | Buildada no Mac, servida como arquivo. Custo de RAM zero. SSR seria um processo vivo permanente para entregar um portal que lista links |
| Proxy + TLS | **Caddy 2** com `tls internal` | 16MB com proxy e CA no mesmo processo. Traefik não emite certificado — exigiria step-ca junto, totalizando 68MB de RAM e 421MB de cartão contra 16MB e 85MB. O Traefik ganharia em reconfigurar rota (1 passo em vez de 2), o que é uma linha de código no control plane |
| Auth | **Serviço próprio em Go**, fundido ao portal | Requisito central é role por serviço vindo do `homelab.yml`. tinyauth (6,9MB) **não tem grupos para usuário local** — só lista literal de usernames por app — logo não atende. Authelia tem RBAC nativo mas custa 53–61MB ociosos e tem pico de memória acionável por não-autenticado (ver risco R2). Serviço próprio: 1,3MB, e o RBAC lê a mesma fonte de verdade sem etapa de compilação |
| Control plane | **Binário Go no host, via systemd** | Dispensa container, shim e socket-proxy. Destrava o stream `GET /events` do Docker para detectar drift sem polling |
| Registry | **zot-minimal** | 22MB contra 11MB do `registry:3`. Os 11MB extras compram GC online e dedupe de camada por hard link. No `registry:3` o GC é offline e exige pôr o registry em read-only, o que num nó único onde o control plane dá pull a qualquer hora é uma armadilha operacional. No Pi o cartão é mais escasso que a RAM. Ambos falam OCI: trocar depois é repushar as imagens |
| DNS | **dnsmasq**, pacote apt, no host | Wildcard em uma linha, ~1MB. Fora do Docker de propósito: se o DNS depender do Docker, um problema no daemon derruba a resolução de nomes da casa inteira e impede o diagnóstico |
| Roteamento | **Subdomínio por serviço**, link direto | Ver §4.1 |
| Domínio | **`denanis.lan`**, com o TLD como variável única | Ver §4.2 |
| Segredos | **`secrets.yml` separado**, fora do git, `chmod 600` | SOPS+age resolveria backup e versionamento, mas exige chave age no Mac e no Pi e `sops` no fluxo de edição — complexidade que não é o encanamento que a v1 existe para provar. Entra depois atrás da interface `SecretResolver` |
| Injeção de segredo | **Arquivo em `/run/secrets/` (tmpfs)**, com `<CHAVE>_FILE` apontando | `docker inspect` expõe `.Config.Env` em texto puro, e `env_file:` no compose não protege nada. `.Mounts` só mostra o caminho |
| Formato de tarball | **`oci-archive`**, nunca `docker-archive` | O transport `docker-archive` recomprime e troca digests. Em teste deixou duas cópias da camada base, ~32MB desperdiçados |
| Estratégia de deploy | **Recriar** (parar o velho, subir o novo) | Blue-green custaria 2× a memória do serviço no momento da troca. Num box de 1GB isso é a diferença entre um deploy e um OOM. Segundos de indisponibilidade num homelab não valem esse risco |

### 4.1 Por que subdomínio e não path

`relatorios.denanis.lan`, não `denanis.lan/relatorios`.

1. **Com path, o prefixo vaza para dentro do app.** Um app servido em `/relatorios` precisa
   saber disso para gerar link, carregar asset, montar redirect e abrir websocket. O nome do
   serviço no `homelab.yml` viraria dependência de build do app: renomear a entry quebraria o
   app. Com subdomínio o app vive na raiz e não sabe onde foi montado.
2. **Apps de terceiro já estão no stack.** O servidor de DNS tem interface web, o registry tem
   UI. Nenhum funciona sob prefixo sem trabalho de rewrite, e alguns não funcionam de jeito nenhum.
3. **Iframe quebra o caso de uso do piloto.** O app de relatórios é essencialmente uma tela de
   download, e download dentro de iframe é um dos lugares clássicos onde as coisas falham.
   Junto vêm: F5 volta ao início, deep link impossível, `SameSite` estranho, e degradação no celular.
4. **É a escolha reversível.** Subdomínio hoje não fecha a porta do iframe amanhã — o iframe
   apontaria para um subdomínio. Path hoje obrigaria a reescrever roteamento, certificado e
   todos os apps se a decisão mudasse.

Custo aceito: perde-se a sidebar dentro do serviço. Mitigação prevista, não implementada na v1:
o proxy injeta uma barra fina no topo com nome do serviço e link de volta ao portal.

Consequência positiva que isso destrava: com cookie em `.denanis.lan` e forward-auth no proxy,
**nenhum serviço precisa ter código de autenticação**. O proxy valida antes do request chegar
e injeta a identidade em header.

### 4.2 Sobre o TLD

`.lan` não é reservado por RFC nem por registro nenhum. A ICANN reservou `.internal` em
2024-07-29 com decisão de nunca delegar, exatamente para este uso. A rodada de gTLDs de 2026
fechou em 2026-08-12 com mais de 1.600 candidaturas ainda não reveladas, então é impossível
saber hoje se alguém pediu `.lan`.

Decisão: **manter `denanis.lan`**, com o TLD como variável única (`homelab.domain`). Se `.lan`
um dia for delegado, o sintoma é que resolver público e navegador com DoH passam a responder
de verdade em vez de NXDOMAIN. Trocar depois é mudar uma linha e reemitir certificados — a CA
raiz continua a mesma, então nenhum dispositivo precisa reinstalar nada.

## 5. Componentes

```
                      ┌─ Pi OS Lite 64-bit (ou VM Lima, em dev) ────────────┐
   navegador ──:443──▶│                                                     │
   celular            │  systemd ─┬─ dnsmasq     *.denanis.lan → IP local   │
   CLI                │           └─ homelabd    ◀── /var/lib/homelab/      │
                      │                             (socket do Docker)      │
   DNS ──────:53─────▶│                                    │                │
                      │   docker ──────────────────────────┼─────────────   │
                      │     ├─ caddy       proxy + TLS + forward-auth       │
                      │     ├─ portal      SPA + /login + /auth/verify      │
                      │     ├─ zot         registry OCI                     │
                      │     └─ relatorios-semanais         ← piloto         │
                      └─────────────────────────────────────────────────────┘
```

**`dnsmasq`** — no host, fora do Docker. Resolve `*.denanis.lan` para o IP da máquina.

**`homelabd`** — control plane. Único componente com acesso ao socket do Docker. Observa o
`homelab.yml` por inotify, valida, resolve fontes de imagem, reconcilia containers, gera o
Caddyfile e recarrega o Caddy, mantém aberto o stream de eventos do Docker, reinicia containers
`unhealthy`, e expõe uma API somente-leitura mais duas ações em socket unix.

**`caddy`** — proxy, terminação TLS, CA interna, e o ponto onde o forward-auth acontece.

**`portal`** — binário Go que serve a SPA estática, `/login`, o endpoint `/auth/verify` do
forward-auth, o catálogo e a aba de Diagnóstico.

**`zot-minimal`** — registry OCI local.

**`homelabctl`** — mesmo binário do `homelabd`, outro subcomando: `validate`, `apply`, `status`,
`logs`.

### 5.0 Caminhos

| Caminho | Conteúdo |
|---|---|
| `/etc/homelab/homelab.yml` | A configuração. Versionada em git |
| `/etc/homelab/secrets.yml` | Segredos, `chmod 600`, fora do git |
| `/run/homelab/homelabd.sock` | API do `homelabd`, montada no container do portal |
| `/var/lib/homelab/` | Estado operacional do `homelabd` (nada que seja fonte de verdade) |
| `/run/homelab/portal.json` | View resolvida para o portal. tmpfs, `0600`, escrita pelo `homelabd` |
| `/etc/homelab/Caddyfile` | Gerado pelo `homelabd`. Nunca editado à mão |

**O `homelabd` é o único componente que lê `homelab.yml` e `secrets.yml`.** O portal não parseia
YAML e não monta nenhum dos dois. A cada reconciliação bem-sucedida, o `homelabd` escreve uma
**view resolvida** em `/run/homelab/portal.json` (tmpfs, `0600`) contendo apenas o que o portal
precisa: usuários com seus hashes bcrypt, `session_epoch` e roles; as definições de role; e o
catálogo de serviços com nome, subdomínio, `exposure` e roles permitidas. O portal monta esse
arquivo como somente-leitura e o recarrega quando ele muda.

Isso dá um mecanismo só, com três consequências boas: existe uma única implementação de parser
e validação; verificar autorização é um lookup em mapa em memória, adequado ao caminho crítico
de toda requisição; e a view não contém nenhum segredo de serviço — `secrets.yml` inteiro nunca
chega perto do processo exposto à rede.

O portal também monta `/run/homelab/homelabd.sock`, que usa para estado de runtime (status, log,
restart, redeploy) — coisas que exigem o socket do Docker, que o portal não tem e não deve ter.

### 5.1 Duas fronteiras de processo, e por quê

**Auth e portal são o mesmo processo.** Respondem à mesma pergunta — quem é você e o que você
pode ver — sobre os mesmos dados: os usuários e o `homelab.yml`. Separá-los criaria duas cópias
do mesmo modelo para manter em sincronia, em troca de uma fronteira que não corresponde a nada
real. Ficam como dois pacotes internos distintos comunicando por HTTP, então dá para rachar em
dois binários depois sem tocar em mais nada.

**`homelabd` e portal são processos distintos, e isso não é negociável.** O `homelabd` tem o
socket do Docker, que é acesso root ao host. O portal é a superfície exposta à rede. Juntar as
duas propriedades no mesmo processo significaria que qualquer falha no código voltado ao usuário
vira root na máquina.

### 5.2 A API do `homelabd`

Socket unix em `/run/homelab/homelabd.sock`, montado no container do portal. Nunca exposta à rede.

| Rota | Tipo |
|---|---|
| `GET /services` | leitura |
| `GET /services/{nome}/status` | leitura |
| `GET /services/{nome}/logs?follow&tail=N` | leitura, stream |
| `GET /config` | leitura — o yml renderizado e os config-hashes |
| `POST /services/{nome}/restart` | escrita, idempotente |
| `POST /services/{nome}/redeploy` | escrita, idempotente |

Sem `exec`, sem criação de container a partir de input do usuário, sem acesso arbitrário ao
Docker. O pior caso de um portal comprometido é reiniciar serviços — indisponibilidade, não
execução remota de código.

## 6. O `homelab.yml`

### 6.1 Exemplo completo

```yaml
version: 1

homelab:
  domain: denanis.lan
  registry: registry.denanis.lan
  lan_cidrs: [192.168.0.0/16, 10.0.0.0/8, 127.0.0.0/8]
  defaults:
    memory: 64m
    logs:
      max_size: 10m
      max_files: 2
    settings:
      TZ: America/Sao_Paulo

roles:
  admin:
    superuser: true
  casa: {}

users:
  samuel:
    password: !secret samuel_password     # hash bcrypt, cost 10
    roles: [admin]
    session_epoch: 1
  fulano:
    password: !secret fulano_password
    roles: [casa]
    session_epoch: 1

services:
  relatorios-semanais:
    image: registry.denanis.lan/relatorios-semanais:1.0.0
    exposure: private
    roles: [casa]
    memory: 96m
    port: 8080
    volumes:
      - relatorios-data:/data
    health: /healthz
    settings:
      DATA_DIR: /data
      RETENTION_WEEKS: 8
      API_TOKEN: !secret relatorios_token
```

### 6.2 Campos de um serviço

| Campo | Obrigatório | Descrição |
|---|---|---|
| `image` | sim | Fonte da imagem. Ver §6.3 |
| `sha256` | não | Verificação de integridade. Só faz sentido para fonte tarball |
| `exposure` | sim | `internal`, `private` ou `public`. Ver §6.4 |
| `roles` | sim, salvo `internal` | Roles que podem acessar. Ignorado quando `internal` |
| `memory` | não | Herda `defaults.memory` (64m) |
| `port` | sim, salvo `internal` | Porta HTTP interna do container para onde o proxy encaminha |
| `volumes` | não | Apenas volumes nomeados: `nome:/caminho[:ro]` |
| `health` | não | Path HTTP de healthcheck. Sem ele, o serviço é considerado saudável quando o container está `running` |
| `depends_on` | não | Ver §6.5 |
| `settings` | não | Merged sobre `defaults.settings` |
| `logs` | não | Herda `defaults.logs` |

**`volumes` aceita apenas volumes nomeados, não bind mount de host.** Motivo em §9: bind mount
do macOS não aplica permissão de arquivo, então qualquer defesa baseada em permissão *parece*
funcionar em dev e não funciona.

### 6.3 Fonte de imagem

Três formas, uma interface:

```yaml
image: registry.denanis.lan/app:1.2.0             # registry
image: https://github.com/.../app-1.2.0.oci.tar   # tarball remota
image: file:///srv/homelab/images/app.oci.tar     # tarball local
```

**As três convergem antes de chegar ao Docker.** Tarball é importada no registry local com
`regctl`, que preserva o digest byte a byte; o daemon do Docker sempre faz `docker pull` de uma
ref de registry, sempre. Uma única linha de código para o daemon, três implementações de
aquisição atrás de uma interface `ImageSource`.

Consequências: o registry é obrigatório desde o dia 1 (não é componente opcional); tarballs
ganham digest-pinning e rollback de graça; tarball deixa de ser caminho de segunda classe.

O digest resolvido entra no `config-hash` do serviço, então repushar a mesma tag com conteúdo
diferente é detectado como mudança.

### 6.4 Zonas de exposição

`exposure` responde **de onde** a requisição pode vir. `roles` responde **quem** pode. São
ortogonais e ambos são aplicados no Caddy.

| Zona | Comportamento |
|---|---|
| `internal` | Sem rota no Caddy. Sem porta publicada. Alcançável apenas por serviços que o declarem em `depends_on` (§6.5). É o caso do banco que só o servidor acessa |
| `private` | Rota no Caddy, com forward-auth e allowlist de IP contra `homelab.lan_cidrs` |
| `public` | Aceito no schema; o `homelabd` **recusa em runtime** com erro explicando o que falta (domínio público, túnel ou port forward, certificado real, rate limiting). A intenção é descoberta na hora da tentativa, não seis meses depois lendo código |

### 6.5 Rede e `depends_on`

Cada serviço recebe uma rede Docker própria, `homelab_<nome>`. O Caddy é anexado às redes dos
serviços com `exposure` diferente de `internal`. Um serviço que declara `depends_on: [b]` é
anexado também à rede `homelab_b`.

`depends_on` tem, portanto, um significado único e coerente: **"começa depois de B, e pode
falar com B"**. Um serviço `internal` sem ninguém apontando para ele é inalcançável por
qualquer outra coisa.

### 6.6 Segredos

Valores marcados com a tag YAML `!secret <nome>` são resolvidos a partir de `secrets.yml`, que
fica fora do git com `chmod 600`:

```yaml
# secrets.yml
samuel_password: $2b$10$...
relatorios_token: 7f3a...
```

Um valor de `settings` marcado `!secret` **não** vira variável de ambiente. Ele é escrito em
`/run/secrets/<CHAVE>` num tmpfs montado no container, e a variável `<CHAVE>_FILE` recebe o
caminho. Serviços em Go leem com um helper que aceita a variável direta ou o `_FILE`.

### 6.7 Memória

`defaults.memory` é `64m`. `--memory` é **teto, não reserva**: um serviço limitado a 64m que usa
12m consome 12m, então um default folgado não desperdiçaria nada real — ele apenas deixaria de
servir para alguma coisa. O limite existe para pegar vazamento cedo e tornar a vítima do OOM
previsível. Para serviços em Go, que idlem em ~12MB, 64m é apertado o suficiente para denunciar
mau comportamento e folgado o suficiente para não matar quem está bem.

Duas mitigações do risco de um default baixo:

- O `homelabd` **injeta `GOMEMLIMIT`** em ~90% do `memory` do serviço. Sem isso o GC do Go não
  conhece o limite do cgroup e deixa o heap crescer até o container ser morto; com isso o GC
  trabalha mais em vez de morrer. Inofensivo para serviços que não são Go.
- O `homelabd` acompanha o pico de memória de cada container e **marca aviso no Diagnóstico
  ao passar de 80% do limite**, e soma os limites declarados reclamando quando o total excede
  o orçamento disponível. Um default baixo demais aparece como aviso, não como crash misterioso.

## 7. Fluxos

### 7.1 Reconciliação

```
homelab.yml muda (inotify)
 └─ parse + valida  ─── inválido? loga, MANTÉM a config anterior rodando, marca degraded
    └─ por serviço:
         config-hash = hash(digest da imagem, settings, volumes, memory, port,
                            exposure, roles, depends_on)
         container rodando com o mesmo hash? → não faz nada
         senão:
           resolve a fonte da imagem → ref no registry → docker pull → digest
           para o container velho, sobe o novo com as labels
           health passa? → ok    │    não passa? → failed, retry com backoff
    └─ serviço que sumiu do yml → para e remove
    └─ regenera o Caddyfile → caddy validate → caddy reload
```

**Estado vive nas labels dos containers, não em arquivo.** O `homelabd` carimba
`homelab.service`, `homelab.config-hash` e `homelab.digest`. Reconciliar é comparar o hash
desejado com o que está rodando. Não existe arquivo de estado paralelo para dessincronizar, e
`docker ps` mostra a verdade. Mexer num container à mão é denunciado pelo hash.

**Sem rollback automático.** Imagem nova que não passa no health deixa o serviço em `failed`,
com retry em backoff e alarme no Diagnóstico. O `homelabd` não volta sozinho para a imagem
anterior — isso exigiria rastrear "última versão boa" e um caminho de reversão. Voltar é trocar
a tag no yml: cinco segundos de edição, e é para isso que o histórico do git existe.

**Container que falhou não é removido imediatamente.** Ele fica parado, porque o log dele é o
que se precisa ler para entender a falha. Remover na hora apaga a evidência. É removido na
próxima reconciliação bem-sucedida daquele serviço.

**Restart de `unhealthy` é responsabilidade do `homelabd`.** O Docker não reinicia container
por healthcheck — ele só reage a exit code. Um serviço que trava sem morrer ficaria `unhealthy`
para sempre sem esta lógica.

### 7.2 Autenticação e autorização

```
GET https://relatorios.denanis.lan/arquivos/2026-w36.pdf
 └─ Caddy
     ├─ host matcher → serviço "relatorios-semanais"
     ├─ exposure=private → IP em lan_cidrs? não → 403
     ├─ forward_auth → portal /auth/verify
     │    ├─ Caddy REESCREVE X-Forwarded-Host/Uri/Proto  ← nunca repassa o do cliente
     │    ├─ portal lê o cookie de sessão (HMAC)
     │    │    ausente/inválido → 302 → /login?redirect=<url original>
     │    └─ roles do usuário × roles do serviço → 403 ou 200 + X-Homelab-User/Roles
     ├─ Caddy DESCARTA qualquer X-Homelab-* vindo do cliente
     └─ reverse_proxy → container
```

As duas linhas em maiúscula são a parte mais importante deste documento. A mesma classe de bug
— header do cliente sobrepondo o do proxy — apareceu em 2026 no tinyauth, no Traefik
(GHSA-6384-m2mw-rf54, CVSS 7,8), no oauth2-proxy (CVE-2026-40575) e no authentik
(GHSA-fj56-5763-j8pp). É defeito de classe, não incompetência de nenhum deles; trocar de
produto não compra imunidade. A reescrita no proxy é a mitigação real e é responsabilidade
nossa em qualquer cenário.

**O cookie carrega apenas identidade, nunca autorização.** Payload `{user, exp}` assinado com
HMAC; `Domain=.denanis.lan`, `HttpOnly`, `Secure`, `SameSite=Lax`. As roles são lidas frescas
da view resolvida (§5.0) a cada verificação — um lookup em mapa. Ganho concreto: revogar
acesso vale no próximo request, não no próximo login.

Sessão sem estado no servidor sobrevive a restart do portal e custa zero de RAM. O preço é não
conseguir matar uma sessão específica antes de expirar; resolvido pelo `session_epoch` do
usuário, que ao ser incrementado invalida todas as sessões daquele usuário.

**Login:** bcrypt cost 10, deliberadamente **não** argon2 — argon2 é o que produz o pico de
memória acionável por não-autenticado (risco R2), e o A53 não tem extensão de criptografia.
Rate limit por IP dentro do próprio portal.

**CSRF:** `SameSite=Lax` já bloqueia POST cross-site com cookie. As ações de escrita (restart,
redeploy) exigem adicionalmente um header customizado `X-Homelab-CSRF`, que formulário de outro
site não consegue enviar.

**Token para CLI — definido, não implementado na v1.** `Authorization: Bearer <token>`,
verificado no mesmo `/auth/verify` antes do cookie. Token aleatório de 32 bytes, guardado com
hash em `secrets.yml`, escopado por roles. Definir agora é o que impede o auth de precisar de
cirurgia quando a primeira CLI aparecer.

### 7.3 Logging

```
serviço → stdout/stderr → driver json-file do Docker → homelabd faz o stream
        → portal via SSE → aba de Diagnóstico
```

Não existe túnel TCP nem agente de log. Todo container já manda stdout para o driver do Docker,
e a Engine API tem `GET /containers/{id}/logs?follow=true`. O `homelabd` já tem o socket. Isso
custa zero portas, zero protocolos e zero processos a mais, e funciona automaticamente para
imagem de terceiro, que não teria como conhecer um túnel nosso.

**Rotação é configuração de dia zero, não otimização.** O driver `json-file` não rotaciona por
padrão e enche o cartão até ele morrer (risco R3). `defaults.logs` aplica `max-size` e
`max-file` a todo container.

**Renderização.** Serviços em Go emitem JSON estruturado (`log/slog` com `JSONHandler`). O
parser tenta ler cada linha como JSON com `level` e `msg`; conseguindo, renderiza estruturado
com filtro de nível; falhando, mostra o texto cru. Serviços de terceiro continuam funcionando
sem nenhuma adaptação.

**Autorização de log:** ver o log de um serviço exige ter acesso ao serviço — mesma role, nada
novo para configurar. A aba de Diagnóstico completa (todos os serviços, log do `homelabd`, log
do Caddy, estado do reconciliador, yml renderizado com config-hashes) exige `superuser`.

**Limites declarados:** há tail ao vivo e histórico recente (~20MB por serviço). Não há busca em
semanas de histórico — isso é território de Loki/Grafana e não cabe em 1GB. Se um dia for
necessário, o caminho honesto é enviar log para fora do Pi, o que é uma decisão separada.

**Lacuna conhecida:** serviço que escreve em arquivo dentro do container em vez de stdout não
aparece em `docker logs`. A saída quase sempre é configurar o app para logar em stdout, que
praticamente todos suportam. Um campo `logs.file` para o `homelabd` seguir um arquivo só será
adicionado diante de um caso concreto.

### 7.4 Roteamento

O `homelabd` gera um bloco de site por serviço com `exposure` diferente de `internal`:

```
relatorios.denanis.lan {
    tls internal
    @fora not remote_ip 192.168.0.0/16 10.0.0.0/8 127.0.0.0/8
    respond @fora 403
    forward_auth portal:8080 {
        uri /auth/verify
        copy_headers X-Homelab-User X-Homelab-Roles
    }
    reverse_proxy relatorios-semanais:8080
}
```

O `tls internal` do Caddy emite um certificado por host a partir da CA interna: raiz de ~10
anos, intermediária de 7 dias renovada automaticamente. Não é necessário certificado wildcard.
A raiz é instalada uma vez por dispositivo.

O portal responde em `denanis.lan` e `portal.denanis.lan`, e `/login` **não** fica atrás do
forward-auth, pelo motivo óbvio.

## 8. Falhas

| O que quebra | O que acontece |
|---|---|
| yml inválido | Recusa, mantém o anterior de pé, erro visível no Diagnóstico |
| Imagem não resolve (registry fora, 404, sha divergente) | Apenas aquele serviço vai a `failed`, com backoff. Os demais não são afetados |
| Caddyfile gerado inválido | **Não recarrega.** `caddy validate` roda antes de aplicar: um bug no gerador não pode derrubar o roteamento inteiro |
| Container não passa no health | `failed`, retry com backoff, container parado preservado para leitura de log |
| Portal cai | Forward-auth falha, tudo responde 502. Ponto único de falha real, mitigado com `restart: always` e healthcheck |
| **`homelabd` cai** | **Os containers continuam rodando.** Apenas para de reconciliar. `Restart=always` no systemd |
| dockerd cai | Tudo para. `Restart=always`, e manter o cartão com espaço |

A linha em negrito é uma propriedade obtida de graça: como o `homelabd` **reconcilia** para
dentro do Docker em vez de **supervisionar** processos, ele não está no caminho crítico de nada.
Ele pode ser morto, atualizado e depurado com o homelab inteiro no ar. Um supervisor tradicional
derrubaria tudo junto.

## 9. Ambiente de desenvolvimento

```bash
limactl start --name=pihome --vm-type=vz --cpus=4 --memory=1 --disk=16 \
  --mount-type=virtiofs --tty=false template://debian-13
```

Debian 13 trixie — exatamente o que o Pi OS Lite 64-bit é hoje, mesmo apt e mesmo systemd.
Instalar `docker-ce` do repositório oficial e **desligar o containerd/buildkit rootless que o
template habilita sozinho** (~47MB de buildkitd mais 17–23MB de rootlesskit que o Pi não teria,
e que falsearia o orçamento).

**Não usar Docker Desktop.** Dentro dele, um container com `-m 1g` vê `free -m` = 7936MB, a RAM
do Mac: Postgres, JVM, nginx com `worker_processes auto`, Node e Redis se autodimensionam para
8GB e explodem no Pi. E `--platform linux/amd64` roda em silêncio via Rosetta, permitindo montar
metade do homelab com imagens que nunca vão bootar no Pi. A VM Lima falha igual ao Pi:
`exec format error`.

| | VM Lima | Pi 3B | |
|---|---|---|---|
| MemTotal | 972MiB | ~1008 com `gpu_mem=16` | fiel, erro <5% |
| Arquitetura | aarch64 nativo (vz, sem qemu) | aarch64 | fiel |
| Page size | 4096 | 4096 | fiel |
| Swap | 0 | 0, se `dphys-swapfile` for desabilitado | fiel, mas explícito |
| Distro | Debian 13 | Debian 13 | fiel |
| Rejeita imagem amd64 | sim | sim | fiel |
| **Limite de memória por container** | **aplica** | **NÃO aplica de fábrica** | **invertido — ver R1** |

**O que só aparece no hardware:**

- Ausência de extensões de criptografia e de LSE atomics — ver §2. Binário compilado com
  `-mcpu=native` roda na VM e dá SIGILL no Pi.
- Custo de tempo do bcrypt. Memória transporta bem entre VM e Pi; tempo não. O cost do bcrypt
  precisa ser calibrado no hardware.
- I/O do cartão, 50 a 150× mais lento.
- Throttling térmico progressivo entre 80 e 85°C, e instabilidade por fonte fraca.
  Verificar com `vcgencmd get_throttled` (`0x0` = nunca throttlou).
- Comportamento real do OOM killer sob pressão de microSD lento.
- **Bind mount do macOS não aplica permissão de arquivo.** Um arquivo `0600 root:root` montado
  do Mac foi lido por um uid não privilegiado dentro do container — artefato do virtiofs. Toda
  defesa de segredo baseada em permissão parece funcionar e não funciona. Por isso `volumes`
  aceita apenas volume nomeado (§6.2), e os testes de segredo rodam em volume nomeado.

## 10. Testes

A parte crítica de segurança deste sistema é quase toda lógica pura, o que permite testá-la
exaustivamente e barato.

1. **Parser e validador do yml** — table-driven. Config inválida recusada com mensagem útil.
2. **Gerador de Caddyfile** — golden files, com `caddy validate` rodando sobre a saída.
3. **`ImageSource`** — as três implementações contra registry fake e arquivo temporário,
   incluindo caso de `sha256` divergente.
4. **Autorização** — tabela cobrindo usuário × serviço × exposure × IP de origem → permite/nega.
5. **Propagação de identidade — o teste que mais importa.** Existe uma variante desta classe de
   bug em que o proxy responde **200 normalmente** e simplesmente não propaga a identidade, sem
   log de erro: um teste que checasse apenas status code passaria com o RBAC completamente
   quebrado. O serviço piloto ecoa os headers recebidos, e o teste afirma duas coisas: que
   `X-Homelab-User` chegou correto, **e** que um `X-Homelab-User: admin` enviado pelo cliente
   foi descartado.
6. **Reconciliação end-to-end** contra o Docker real na VM: aplicar o yml e conferir o
   container; mudar o yml e conferir a recriação; remover a entry e conferir a remoção.

Desenvolvimento por TDD: teste antes da implementação em cada unidade acima.

## 11. Escopo da v1

**Entra:** VM Lima e checklist de bootstrap · dnsmasq com wildcard · Caddy com `tls internal`,
forward-auth e allowlist de IP · zot-minimal · `homelabd` completo (validação, as três fontes de
imagem, reconciliação por label, geração do Caddyfile, stream de eventos, restart de `unhealthy`,
API em socket unix) · `homelabctl` · portal (SPA, `/login`, `/auth/verify`, catálogo com sidebar,
aba de Diagnóstico com log ao vivo, status e yml renderizado, botões de restart e redeploy) ·
usuários, roles e segredos · o app de relatórios semanais como serviço piloto.

**Fica de fora — decisão, não esquecimento:** `exposure: public` (aceito no schema, recusado em
runtime) · token de CLI (definido no design, não implementado) · SOPS · edição do yml pela web ·
Tailscale · blue-green e rollback automático · busca em histórico longo de log · barra injetada
no topo dos serviços · 2FA, reset de senha e auto-cadastro.

## 12. Marcos de implementação

**Marco 1 — plano de controle.** Bootstrap da VM, dnsmasq, Caddy, zot, `homelabd` e
`homelabctl`. Entrega verificável: `homelab.yml` → containers rodando, roteados por subdomínio
com TLS, controláveis por linha de comando.

O schema do yml já é o completo do §6 — `roles` continua obrigatório e é validado. O que muda
é só a geração do Caddyfile: enquanto o portal não existe, o `homelabd` **omite o bloco
`forward_auth`** e emite apenas a allowlist de IP. Apontar `forward_auth` para um serviço
inexistente faria toda rota responder 502. A allowlist de IP já vale no Marco 1, então nada
fica alcançável de fora da LAN em nenhum momento.

**Marco 2 — portal.** Portal com login, RBAC, catálogo com sidebar e aba de Diagnóstico; o
forward-auth passa a ser exigido nas rotas; o serviço piloto entra atrás dele.

Cada marco é verificável isoladamente.

## 13. Riscos

**R1 — O cgroup de memória vem desabilitado no Pi OS, e falha em silêncio.** `docker run -m`,
`mem_limit` e `MemoryMax=` são aceitos sem erro e ignorados; `docker stats` mostra `0B`. Todo o
isolamento desenhado evapora. A issue RPi-Distro/pi-gen#917 pedindo o default foi aberta em
2026-04-18 e fechada como `not_planned` em 2026-04-22 — seguirá sendo passo manual. Agravante:
**a VM de desenvolvimento aplica os limites**, então o comportamento se inverte exatamente na
migração. *Mitigação:* item 2 e 3 do checklist §14, com verificação obrigatória.

**R2 — Pico de memória acionável de fora no endpoint de login.** Medição de controle: 6 POSTs
paralelos ao `/api/firstfactor` do Authelia, **com senha errada e sem sessão**, levaram o
container de 52 a 437MiB anon, com o `available` do sistema caindo de 510 para 136MB. O argon2
roda no caminho da senha errada (defesa contra timing oracle), então o custo é pago pelo atacante
não autenticado. *Mitigação:* é a razão da escolha de bcrypt em vez de argon2, mais rate limit
no portal, mais `--memory` no container. As três, não duas.

**R3 — Morte do cartão SD por escrita.** Três causas somadas: driver `json-file` não rotaciona
por padrão; cada import de tarball custa cerca de 2× o tamanho em disco; swap em SD é escrita
aleatória. *Mitigação:* rotação no dia zero (§7.3), `noatime` e `commit=600`, journald volátil,
zram em vez de swapfile, microSD High Endurance. **Não** mover `/var/lib/docker` para SSD USB —
no Pi 3 a Ethernet é USB, e disco e rede passariam a competir no caminho de servir HTTP.

**R4 — O orçamento inteiro é extrapolação.** Ver §3. *Mitigação:* refazer o orçamento com
`free -m` no hardware antes de finalizar o `homelab.yml` de produção.

**R5 — OOM killer sem swap escolhe a vítima errada.** Ele reage ao pico, não à média, e mira a
maior RSS — que é o `dockerd`. O serviço que vazou não é necessariamente o que morre. O momento
de maior aperto é o boot, quando tudo sobe junto. *Mitigação:* `--memory` em todo container,
escalonar a subida, `oom_score_adj` protegendo `dockerd` e o Caddy.

**R6 — O bootstrap de TLS pode atritar com o requisito de APIs consumidas por CLIs.** CA local
significa instalar a raiz em cada dispositivo, e cada runtime tem sua própria trust store: Node
exige `NODE_EXTRA_CA_CERTS`, Python usa o bundle do `certifi`, Java tem keystore próprio; só Go
usa a do sistema. No iOS são dois passos e o segundo é frequentemente esquecido (Ajustes >
Geral > Sobre > Ajustes de Confiança do Certificado). No Android a raiz vai para o user store e
apps nativos não confiam nela desde o Android 7. *Mitigação:* aceitar o atrito na v1, já que as
CLIs previstas serão em Go. Se isso doer, a alternativa é um domínio público real com ACME
DNS-01, que elimina o problema inteiro ao custo de ~US$12/ano e da exposição de todos os
hostnames nos logs públicos de Certificate Transparency.

**R7 — RBAC que falha aberto.** Ver §7.2. *Mitigação:* o teste de propagação de identidade
(§10.5), que verifica propagação e não status code.

**R8 — O Pi vira ponto único de falha da casa.** Se ele for o DNS, quando o cartão morrer a
resolução de nomes da casa inteira para. Agravantes: Private DNS do Android ignora o resolver da
rede; Firefox com DoH ignora o DNS local; RDNSS por IPv6 pode contornar a option 6 do DHCP.
*Mitigação:* **nunca** anunciar um DNS secundário público junto — clientes não fazem failover
ordenado, e metade das consultas a `portal.denanis.lan` iria para o resolver público e voltaria
NXDOMAIN.

## 14. Checklist de bootstrap do Pi

Na ordem, no dia em que o cartão chegar:

1. `free -m` limpo, recém-bootado, headless. **Substitui o teto de 950MB deste documento.**
2. `gpu_mem=16` em `/boot/firmware/config.txt`; `cgroup_enable=cpuset cgroup_enable=memory
   cgroup_memory=1` em `/boot/firmware/cmdline.txt` (uma linha só). Reboot.
3. `cat /sys/fs/cgroup/cgroup.controllers` deve conter `memory` — **nunca** verificar por
   `/proc/cgroups`. Em seguida, `docker run --rm --memory 128m alpine cat
   /sys/fs/cgroup/memory.max` deve devolver `134217728`.
4. `free -m` de novo, para medir o custo do memcg.
5. `ps -o rss=,comm= -C dockerd,containerd` — confirma ou refuta os 100MB do orçamento.
6. `/etc/docker/daemon.json` com `max-size: 10m` e `max-file: 2`.
7. `tmpfs /tmp` com `size=64M` explícito — sem `size=`, o default do systemd é 50% da RAM.
8. `zramctl` e `cat /etc/rpi/swap.conf`; confirmar que não há swapfile em cartão.
9. Repetir o teste de POSTs paralelos no endpoint de login antes de expor qualquer coisa.
10. `vcgencmd get_throttled` após a primeira carga sustentada.

## 15. Procedência

O orçamento de memória, as comparações de componentes e os riscos vêm de uma pesquisa de 10
agentes conduzida em 2026-09-08, com uma passada adversarial que refutou vários números da
própria pesquisa (notadamente o consumo de `dockerd` e o do Authelia sob pressão). Onde o
cético refutou, o número do cético prevaleceu. Nenhuma medição foi feita em Raspberry Pi 3 real
— ver §3.

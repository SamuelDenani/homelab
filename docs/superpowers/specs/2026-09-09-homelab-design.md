# Homelab `denanis.lan` — design da v1

**Data:** 2026-09-09
**Status:** aprovado, pronto para virar plano de implementação
**Alvo final:** Raspberry Pi 3 Model B — 4× Cortex-A53, 1GB RAM, microSD, Ethernet 100Mbps
**Alvo da v1:** VM Lima Debian 13 arm64 limitada a 1GiB, num Mac Apple Silicon

---

## 1. Objetivo

Uma plataforma de nó único que roda serviços em containers na rede local, com um portal
web que lista as ferramentas disponíveis, autenticação com roles por serviço, e configuração
declarativa em arquivo: adicionar um serviço ao homelab é adicionar uma entry a um `compose.yml`.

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
| portal (Go: HTML embutido + login + forward-auth) | 15 |
| homelabd (Go, binário systemd no host) | 15 |
| zot-minimal (registry OCI) | 22 |
| page cache reservado | 120 |
| **Stack residente** | **~447** |
| **Disponível para os serviços do usuário** | **~503** |

Fora da tabela, porque é transiente e não residente: **`docker compose` sobe a cerca de 35MB
de pico durante um deploy.** Não concorre com o regime permanente, mas concorre com os serviços
sob carga no momento exato de aplicar mudança — ver §7.1.

### Procedência dos números

**Nenhum número foi medido em Raspberry Pi 3 real.** Todos vêm de VMs arm64 (Lima/Colima)
em Apple Silicon, com kernel de nuvem. A ordenação relativa é confiável; a magnitude é
aproximada. Um erro de 50% já se manifestou durante a pesquisa: a estimativa inicial para
`dockerd`+`containerd` era 65MB, e a medição de controle deu 98–100MB de RssAnon com zero
containers. Os números de processos Go são sistematicamente enviesados para baixo, porque o
scavenger do Go devolve páginas justamente sob a pressão de memória que existia nas VMs
compartilhadas onde tudo foi medido.

**O primeiro `free -m` no hardware substitui esta tabela.**

### Medição real na VM (2026-09-09), com o stack de pé

Ainda não é o Pi, mas já não é extrapolação. Com caddy, zot, o canário de saúde, o `homelabd`
e o dnsmasq rodando:

| Componente | Previsto | Medido |
|---|---:|---:|
| dockerd | 100 | **98** |
| containerd | *(contado junto com dockerd)* | **44** |
| homelabd | 15 | **12** |
| dnsmasq | 1 | **1** |
| Caddy | 16 | **16** |
| zot-minimal | 22 | **26** |
| **`free -m` used, stack completo** | ~447 | **473** |
| **`free -m` available** | ~503 | **498** |

O erro que importa: **a previsão tratava `dockerd + containerd` como um item de 100MB, e eles
são 98 + 44 = 142MB.** O número do cético media o `dockerd` sozinho com zero containers, e o
containerd nunca foi contado à parte. É um desvio de 42MB no maior item fixo do orçamento —
exatamente a classe de erro que o aviso de procedência antecipava.

O total salvou: 473 medidos contra 447 previstos, 6% de erro, porque os outros itens vieram
abaixo. Mas a folga real para os serviços do usuário é **~498MB**, não os ~503 previstos, e no
Pi ela será menor — o SO do Pi OS Lite não é o mesmo da VM.

## 4. Decisões de arquitetura

| Decisão | Escolha | Motivo |
|---|---|---|
| Definição de serviço | **Docker Compose**, com metadado em label | Ver §4.1 |
| Linguagem do servidor | **Go** | 9,1MB medidos para binário com SDK do Docker + HTTP, contra 45,5MB de um Node 22 vazio e 29,8MB de Python com docker-py. Binário estático, cross-compila do Mac, e o SDK oficial do Docker é em Go |
| Front | **Go templates + HTMX, embutidos no binário** | Sem passo de build, sem `node_modules`, nada que envelheça. O binário serve o HTML com `embed`, e o HTMX (um script de ~14KB) cobre o que o portal precisa: trocar de aba, filtrar a sidebar e receber o log ao vivo por SSE. Um toolchain de front num homelab mantido por uma pessoa é passivo de manutenção, e aqui ele não compraria quase nada — o portal é uma lista de links mais um stream de log. Custo de RAM continua desprezível: o HTML sai do próprio processo que já existe |
| Proxy + TLS | **Caddy 2** com `tls internal` | 16MB com proxy e CA no mesmo processo. Traefik não emite certificado — exigiria step-ca junto, totalizando 68MB de RAM e 421MB de cartão contra 16MB e 85MB |
| Auth | **Serviço próprio em Go**, fundido ao portal | Requisito central é role por serviço. tinyauth (6,9MB) **não tem grupos para usuário local** — só lista literal de usernames por app — logo não atende. Authelia tem RBAC nativo mas custa 53–61MB ociosos e tem pico de memória acionável por não-autenticado (risco R2). Serviço próprio: 1,3MB |
| Control plane | **Binário Go no host, via systemd** | Dispensa container, shim e socket-proxy. Destrava o stream `GET /events` do Docker |
| Registry | **zot-minimal** | 22MB contra 11MB do `registry:3`. Os 11MB extras compram GC online e dedupe de camada por hard link. No `registry:3` o GC é offline e exige pôr o registry em read-only, o que num nó único onde se dá pull a qualquer hora é armadilha operacional. Ambos falam OCI: trocar depois é repushar as imagens |
| DNS | **dnsmasq**, pacote apt, no host | Wildcard em uma linha, ~1MB. Fora do Docker de propósito: se o DNS depender do Docker, um problema no daemon derruba a resolução de nomes da casa inteira e impede o diagnóstico |
| Roteamento | **Subdomínio por serviço**, link direto | Ver §4.2 |
| Domínio | **`denanis.lan`**, com o TLD como variável única | Ver §4.3 |
| Segredos | **`secrets.yml`**, fora do git, `chmod 600`, materializado em tmpfs | Ver §6.4 |
| Formato de tarball | **`oci-archive`**, nunca `docker-archive` | O transport `docker-archive` recomprime e troca digests. Em teste deixou duas cópias da camada base, ~32MB desperdiçados |

### 4.1 Por que Compose, e não um formato próprio

Um `homelab.yml` proprietário, com campos como `image`, `settings`, `volumes`, `memory` e
`depends_on`, foi projetado e descartado. O motivo:

**Ele reimplementaria o Compose, pior.** Praticamente todo campo desse formato tem equivalente
nativo e mais maduro:

| Campo do formato próprio | Equivalente nativo |
|---|---|
| `depends_on` com anexação de rede | `depends_on` + `networks` |
| Isolamento entre serviços | `networks` declaradas explicitamente |
| `memory` | `mem_limit` |
| `health` | `healthcheck` + `up --wait` |
| Segredo como arquivo em `/run/secrets/` | `secrets:` com fonte `file:` — nativo fora do swarm |
| `config-hash` em label para detectar drift | O Compose já hasheia a config resolvida e recria o que mudou |
| `defaults.settings` mesclado | Âncoras YAML, `env_file`, interpolação de `.env` |

**E ele custaria a ergonomia de CLI que já existe.** `docker compose up <servico> --no-deps`,
`--profile`, `config`: rodar um subconjunto localmente sem subir a dependência é exatamente o
que se precisa em desenvolvimento, e reproduzir isso significaria escrever
`homelabctl apply --only X --no-deps` e todos os casos de borda que o Compose já resolveu.

**Uma abstração de configuração não elimina configuração — ela traduz.** E toda tradução tem
perda, tem bug próprio, e descarta conhecimento que já se tem.

**Decorrência de projeto:** o `homelabd` **nunca parseia YAML de Compose.** Ele executa
`docker compose config --format json` e lê o resultado resolvido. Existe um único parser no
sistema e ele é o canônico — interpolação de variável, `extends`, âncoras e profiles são
tratados por quem os definiu.

**O que o Compose não faz, e que fica melhor fora dele:** fonte de imagem por tarball. Isso
vira um verbo explícito de CLI (§6.5) em vez de uma abstração resolvida em tempo de deploy.
Com isso, "toda imagem é uma ref de registry" passa a ser verdade **por construção** em vez de
por abstração.

**O custo aceito:** label é string sem schema. Um `homelab.exposue: private` com typo não é
erro em lugar nenhum do Compose. Mitigação em §6.3 — falha fechada mais validação explícita.
Isso recupera quase toda a qualidade de erro, mas é honestamente mais fraco que um schema.

### 4.2 Por que subdomínio e não path

`relatorios.denanis.lan`, não `denanis.lan/relatorios`.

1. **Com path, o prefixo vaza para dentro do app.** Um app servido em `/relatorios` precisa
   saber disso para gerar link, carregar asset, montar redirect e abrir websocket. O nome do
   serviço viraria dependência de build do app: renomear a entry quebraria o app. Com
   subdomínio o app vive na raiz e não sabe onde foi montado.
2. **Apps de terceiro já estão no stack.** O servidor de DNS tem interface web, o registry tem
   UI. Nenhum funciona sob prefixo sem trabalho de rewrite, e alguns não funcionam de jeito nenhum.
3. **Iframe quebra o caso de uso do piloto.** O app de relatórios é essencialmente uma tela de
   download, e download dentro de iframe é um dos lugares clássicos onde as coisas falham.
   Junto vêm: F5 volta ao início, deep link impossível, `SameSite` estranho, degradação no celular.
4. **É a escolha reversível.** Subdomínio hoje não fecha a porta do iframe amanhã — o iframe
   apontaria para um subdomínio. Path hoje obrigaria a reescrever roteamento, certificado e
   todos os apps se a decisão mudasse.

Custo aceito: perde-se a sidebar dentro do serviço. Mitigação prevista, não implementada na v1:
o proxy injeta uma barra fina no topo com nome do serviço e link de volta ao portal.

Consequência positiva que isso destrava: com cookie em `.denanis.lan` e forward-auth no proxy,
**nenhum serviço precisa ter código de autenticação**. O proxy valida antes do request chegar
e injeta a identidade em header.

### 4.3 Sobre o TLD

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
   CLI                │           └─ homelabd    ◀── /etc/homelab/          │
                      │                             (socket do Docker)      │
   DNS ──────:53─────▶│                                    │                │
                      │   docker compose -p homelab ───────┼─────────────   │
                      │     ├─ caddy       proxy + TLS + forward-auth       │
                      │     ├─ portal      HTML + /login + /auth/verify     │
                      │     ├─ zot         registry OCI                     │
                      │     └─ relatorios-semanais         ← piloto         │
                      └─────────────────────────────────────────────────────┘
```

**`dnsmasq`** — no host, fora do Docker. Resolve `*.denanis.lan` para o IP da máquina.

**`homelabd`** — control plane. Único componente com acesso ao socket do Docker. Ver §5.2.

**`caddy`** — proxy, terminação TLS, CA interna, e o ponto onde o forward-auth acontece.

**`portal`** — binário Go que serve o HTML embutido, `/login`, o endpoint `/auth/verify` do
forward-auth, o catálogo e a aba de Diagnóstico.

**`zot-minimal`** — registry OCI local.

**`homelabctl`** — mesmo binário do `homelabd`, outro subcomando. Ver §5.4.

### 5.1 Caminhos

| Caminho | Conteúdo |
|---|---|
| `/etc/homelab/compose.yml` | Os serviços. Versionado em git |
| `/etc/homelab/compose.dev.yml` | Overlay de desenvolvimento (`build:`, portas publicadas). Versionado |
| `/etc/homelab/homelab.yml` | Identidade: `domain`, `lan_cidrs`, `roles`, `users`. Versionado |
| `/etc/homelab/secrets.yml` | Segredos, `chmod 600`, **fora do git** |
| `/etc/homelab/Caddyfile` | Gerado pelo `homelabd`. Nunca editado à mão |
| `/run/homelab/secrets/<nome>` | Segredos materializados, tmpfs `0600`, consumidos por `secrets:` do Compose |
| `/run/homelab/portal.json` | View resolvida para o portal, tmpfs `0600` |
| `/run/homelab/homelabd.sock` | API do `homelabd`, montada no container do portal |

**O `homelabd` é o único componente que lê `homelab.yml` e `secrets.yml`.** O portal não parseia
YAML e não monta nenhum dos dois. A cada aplicação bem-sucedida, o `homelabd` escreve uma **view
resolvida** em `/run/homelab/portal.json` contendo apenas o que o portal precisa: usuários com
hash bcrypt, `session_epoch` e roles; as definições de role; e o catálogo de serviços com nome,
subdomínio, `exposure`, título e roles permitidas.

Isso dá um mecanismo só, com três consequências: existe uma única implementação de validação;
verificar autorização é lookup em mapa em memória, adequado ao caminho crítico de toda
requisição; e a view não contém nenhum segredo de serviço — `secrets.yml` nunca chega perto do
processo exposto à rede.

O portal também monta `/run/homelab/homelabd.sock`, que usa para estado de runtime (status, log,
restart, redeploy) — coisas que exigem o socket do Docker, que o portal não tem e não deve ter.

### 5.2 O que o `homelabd` faz

1. Observa `/etc/homelab/{compose.yml,homelab.yml,secrets.yml}` por inotify, com debounce.
2. Materializa os segredos de `secrets.yml` em `/run/homelab/secrets/` (tmpfs, `0600`).
3. Roda `docker compose config --format json` e **valida** o resultado (§6.3).
4. Gera o Caddyfile a partir da config resolvida, roda `caddy validate`, e só então aplica.
5. Roda `docker compose -p homelab up -d --wait --remove-orphans`.
6. Escreve `/run/homelab/portal.json`.
7. Mantém aberto o stream `GET /events` do Docker: reinicia containers `unhealthy`, acompanha
   pico de memória por container, alimenta o Diagnóstico.
8. Serve a API em socket unix (§5.3).

O passo 7 existe porque **nem o Docker nem o Compose reiniciam container por healthcheck** —
os dois só reagem a exit code. Um serviço que trava sem morrer ficaria `unhealthy` para sempre.

### 5.3 A API do `homelabd`

Socket unix em `/run/homelab/homelabd.sock`, montado no container do portal. Nunca exposta à rede.

| Rota | Tipo |
|---|---|
| `GET /services` | leitura |
| `GET /services/{nome}/status` | leitura |
| `GET /services/{nome}/logs?follow&tail=N` | leitura, stream |
| `GET /config` | leitura — a config resolvida e o estado do último apply |
| `POST /services/{nome}/restart` | escrita, idempotente |
| `POST /services/{nome}/redeploy` | escrita, idempotente |

Sem `exec`, sem criação de container a partir de input do usuário, sem acesso arbitrário ao
Docker. O pior caso de um portal comprometido é reiniciar serviços — indisponibilidade, não
execução remota de código.

### 5.4 `homelabctl`

| Subcomando | O que faz |
|---|---|
| `validate` | Passo 3 da §5.2 sem aplicar nada |
| `apply` | Força o ciclo completo |
| `status` | Estado de cada serviço |
| `logs <servico>` | Tail, com `--follow` |
| `image import <url\|file> --as <ref>` | Importa tarball OCI para o registry local (§6.5) |

**O `homelabctl` nunca envolve `docker compose`.** Para dry run, subir um subconjunto, `--no-deps`
ou profiles, usa-se o `docker compose` diretamente. Envolver a CLI dele seria recriar exatamente
o problema que motivou adotá-lo.

### 5.5 Duas fronteiras de processo, e por quê

**Auth e portal são o mesmo processo.** Respondem à mesma pergunta — quem é você e o que você
pode ver — sobre os mesmos dados. Separá-los criaria duas cópias do mesmo modelo para manter em
sincronia, em troca de uma fronteira que não corresponde a nada real. Ficam como dois pacotes
internos distintos comunicando por HTTP, então dá para rachar em dois binários depois.

**`homelabd` e portal são processos distintos, e isso não é negociável.** O `homelabd` tem o
socket do Docker, que é acesso root ao host. O portal é a superfície exposta à rede. Juntar as
duas propriedades no mesmo processo significaria que qualquer falha no código voltado ao usuário
vira root na máquina.

## 6. Configuração

### 6.1 `homelab.yml` — identidade

```yaml
version: 1

homelab:
  domain: denanis.lan
  registry: registry.denanis.lan
  lan_cidrs: [192.168.0.0/16, 10.0.0.0/8, 127.0.0.0/8, ::1/128]
  auto_apply: true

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
```

Uma role com `superuser: true` acessa todo serviço sem ser listada em `homelab.roles`.

### 6.2 `compose.yml` — os serviços

```yaml
networks:
  net_portal:
  net_relatorios:

secrets:
  relatorios_token:
    file: /run/homelab/secrets/relatorios_token

volumes:
  caddy-data:
  relatorios-data:

services:
  caddy:
    image: caddy:2-alpine
    restart: always
    ports: ["80:80", "443:443"]
    networks: [net_portal, net_relatorios]
    volumes:
      - /etc/homelab/Caddyfile:/etc/caddy/Caddyfile:ro
      - caddy-data:/data
    mem_limit: 64m

  portal:
    image: registry.denanis.lan/portal:1.0.0
    restart: always
    networks: [net_portal]
    volumes:
      - /run/homelab/portal.json:/run/homelab/portal.json:ro
      - /run/homelab/homelabd.sock:/run/homelab/homelabd.sock
    mem_limit: 64m
    labels:
      homelab.port: "8080"
      homelab.title: Portal

  relatorios-semanais:
    image: registry.denanis.lan/relatorios-semanais:1.0.0
    restart: always
    networks: [net_relatorios]
    volumes: [relatorios-data:/data]
    secrets: [relatorios_token]
    mem_limit: 96m
    environment:
      TZ: America/Sao_Paulo
      DATA_DIR: /data
      RETENTION_WEEKS: "8"
      GOMEMLIMIT: 86MiB
    healthcheck:
      test: [CMD, wget, -qO-, "http://localhost:8080/healthz"]
      interval: 30s
    labels:
      homelab.exposure: private
      homelab.roles: casa
      homelab.port: "8080"
      homelab.title: Relatórios semanais
```

### 6.3 As labels `homelab.*`

| Label | Obrigatória | Valor |
|---|---|---|
| `homelab.exposure` | sim | `internal`, `private` ou `public`. Responde *de onde* |
| `homelab.auth` | não | `session` (default) ou `none`. Responde *se exige identidade*. Ver §6.5 |
| `homelab.roles` | sim, salvo `internal` e `auth: none` | Roles separadas por vírgula. String vazia = qualquer usuário autenticado |
| `homelab.port` | sim, salvo `internal` | Porta HTTP interna para onde o proxy encaminha |
| `homelab.title` | sim, salvo `internal` | Nome exibido na sidebar |
| `homelab.icon` | não | Identificador de ícone na sidebar |
| `homelab.description` | não | Texto de apoio na sidebar |

**Regras de validação, e a distinção que importa:**

- Serviço **sem nenhuma** label `homelab.*` é infraestrutura, não serviço gerenciado. Não recebe
  rota nem aparece no portal. É o caso do `zot` e de um banco que ninguém precisa alcançar por HTTP.
- Serviço com **alguma** label `homelab.*` mas faltando obrigatória, ou com valor inválido, ou
  com label de prefixo `homelab.` desconhecida (típico de typo) → **o apply inteiro é recusado**
  com o erro apontando o serviço e a label. A config anterior segue rodando.
- `homelab.roles` citando role que não existe em `homelab.yml` → recusa.
- Serviço com rota cuja rede não é compartilhada com o `caddy` → recusa, porque o resultado seria
  502 em runtime. Esta é a checagem que substitui o `depends_on` derivado do design anterior.
- `homelab.exposure: public` → recusa, com erro explicando o que falta (domínio público, túnel ou
  port forward, certificado real, rate limiting). A intenção é descoberta na tentativa.
- O nome de serviço **`portal` é reservado**. Ele não leva `homelab.exposure` nem
  `homelab.roles`: o `homelabd` emite o bloco dele sem `forward_auth`, porque submeter o
  portal ao próprio forward-auth poria `/login` num loop de redirecionamento. O portal é o
  serviço que **decide** autenticação, e por isso é o único que a aplica internamente. Ele
  ainda leva `homelab.port` e `homelab.title`, que o Caddyfile e a sidebar consomem.
- `homelab.auth: none` junto com `homelab.exposure: public` → **recusa, sempre**. Um serviço
  alcançável da internet sem identidade não tem controle nenhum. Não há caso de uso legítimo,
  então não há flag para forçar.
- `build:` presente fora do modo dev → recusa. No Pi nunca se builda (§2), e descobrir isso depois
  de 40 minutos de cartão SD é o pior momento possível.

A distinção entre "não gerenciado" e "mal configurado" é o que torna a falha fechada utilizável:
esquecer as labels não silencia um serviço, mas errá-las não passa despercebido.

### 6.4 Zonas de exposição, redes e segredos

`homelab.exposure` responde **de onde** a requisição pode vir; `homelab.auth` e `homelab.roles`
respondem **quem** pode. São dimensões ortogonais e todas aplicadas no Caddy.

| Zona | Comportamento |
|---|---|
| `internal` | Nenhum bloco no Caddyfile. Alcançável apenas por serviços que compartilhem rede com ele |
| `private` | Bloco no Caddyfile, com forward-auth e allowlist de IP contra `homelab.lan_cidrs` |
| `public` | Recusado no apply (§6.3) |

**O isolamento vem das redes declaradas no Compose, explicitamente.** O `caddy` é anexado às
redes dos serviços que têm rota; um serviço só alcança outro se compartilharem rede. Um banco
numa rede própria, com o `caddy` fora dela e nenhum outro serviço dentro, é inalcançável por
qualquer coisa — que é a propriedade desejada, e ela fica **visível no arquivo** em vez de
derivada por um motor.

Nota de terminologia: `networks: {x: {internal: true}}` do Compose significa "sem saída para a
internet", **não** a nossa zona `internal`. São coisas distintas e combináveis: um banco pode
razoavelmente ter as duas.

**Segredos.** Autorados em `secrets.yml`, que fica fora do git com `chmod 600`:

```yaml
# secrets.yml
samuel_password: $2b$10$...
relatorios_token: 7f3a...
```

O `homelabd` materializa em `/run/homelab/secrets/<nome>` (tmpfs, `0600`) **apenas os segredos
referenciados pelo bloco `secrets:` do Compose** — os demais, como hash de senha de usuário,
vão só para a view resolvida do portal e nunca tocam o disco. A materialização acontece antes
de chamar o Compose, e o `compose.yml` os referencia com `secrets:` de fonte `file:`. O Compose
monta em `/run/secrets/<nome>` dentro do container.

**Por que arquivo e não variável de ambiente:** `docker inspect` expõe `.Config.Env` em texto
puro, e `env_file:` não protege nada — só dá a sensação de proteger. `.Mounts` mostra apenas o
caminho.

SOPS+age resolveria backup e versionamento de segredo, que é dor real, mas exige chave age no
Mac e no Pi e `sops` no fluxo de edição. Fica para depois, atrás da mesma etapa de materialização.

### 6.5 Quando dispensar autenticação

`homelab.exposure` e `homelab.auth` são dimensões separadas de propósito, e colá-las foi um erro
de uma versão anterior deste design. Uma responde *de onde a requisição pode vir*; a outra, *se
ela precisa dizer quem é*.

**A regra que decide:** a rede expressa política de **lugar**; a autenticação expressa política de
**pessoa**. Usa-se a que corresponde à política que de fato existe.

- Política *"qualquer um dentro de casa pode ver isso"* — um painel de status, uma página de
  métricas. A allowlist de IP do `exposure: private` expressa isso **exatamente**. Exigir
  autenticação por cima não protege nada: cobra um ponto único de falha e uma subrequisição por
  asset para impor uma regra que não existe.
- Política *"esta pessoa vê, aquela não"* — o caso do serviço piloto. A rede **não consegue**
  expressar isso: ela discrimina por faixa de IP, e todo mundo na casa está na mesma faixa.

**`homelab.auth: none` exige as duas condições, não uma:** a política tem de ser genuinamente
locacional, **e** o serviço tem de ser somente leitura. A segunda condição existe por causa do
navegador: uma página que o usuário visite pode disparar `fetch` contra o serviço, e essa
requisição **chega, com IP legítimo da LAN** — a allowlist passa. O CORS impede o atacante de ler
a resposta, então para conteúdo só de leitura o dano é praticamente nulo; para qualquer coisa que
mude estado, a operação executa.

**Duas coisas erodem a premissa de inalcançabilidade, e a primeira está no roadmap:**

- **Túnel (Tailscale).** No dia em que entrar, um celular em rede móvel vira cliente da LAN — é
  justamente o objetivo. Mas isso derruba "a requisição nunca chega", e derruba por **mudança de
  configuração de rede, não de código**: nenhum serviço é notificado de que sua premissa caiu.
  Serviços com `auth: none` devem ser reavaliados um a um quando o túnel entrar.
- **O navegador do próprio usuário**, conforme acima.

**Default é `session`, e a omissão vale como `session`.** Dispensar autenticação é sempre um ato
explícito e visível no arquivo, por serviço.

Nota: o serviço reservado `portal` (§6.3) não é um caso de `auth: none` — ele aplica autenticação
internamente, e apenas não é submetido ao próprio `forward_auth`.

### 6.6 Imagens

**Todo serviço referencia uma ref de registry.** Em desenvolvimento, o overlay
`compose.dev.yml` pode usar `build:` e a imagem local buildada; em produção, nunca.

Tarball OCI é ingerida por um verbo explícito, não resolvida em tempo de deploy:

```bash
homelabctl image import https://github.com/.../app-1.2.0.oci.tar \
  --as registry.denanis.lan/app:1.2.0 --sha256 <digest>

homelabctl image import file:///srv/homelab/images/app.oci.tar \
  --as registry.denanis.lan/app:1.2.0
```

A importação usa `regctl`, que preserva o digest byte a byte. **Formato `oci-archive`, nunca
`docker-archive`** — o transport `docker-archive` recomprime e troca digests; em teste deixou
duas cópias da camada base, ~32MB desperdiçados no cartão.

Isso mantém uma única forma de deploy — `docker pull` de uma ref — e ainda casa com o uso real:
em dev se builda localmente, e a tarball existe para levar imagem ao Pi sem depender de rede boa.

### 6.7 Memória

`mem_limit` em todo serviço. **É teto, não reserva**: um serviço limitado a 64m que usa 12m
consome 12m. O limite existe para pegar vazamento cedo e tornar a vítima do OOM previsível; um
limite tão frouxo que nunca dispara é decoração. Para serviços em Go, que idlem em ~12MB, 64m é
apertado o suficiente para denunciar mau comportamento e folgado o suficiente para não matar quem
está bem.

**`GOMEMLIMIT` é declarado explicitamente no `environment` de cada serviço em Go**, em cerca de
90% do `mem_limit`. Sem ele o GC do Go não conhece o limite do cgroup e deixa o heap crescer até
o container ser morto; com ele o GC trabalha mais em vez de morrer. É explícito no arquivo, e não
injetado por um motor, pela mesma razão que as redes são.

O `homelabd` acompanha o pico de memória de cada container e **marca aviso no Diagnóstico ao
passar de 80% do limite**, e soma os `mem_limit` declarados reclamando quando o total excede o
orçamento disponível. Um limite baixo demais aparece como aviso, não como crash misterioso.

### Medição real do teto do `homelabd` (2026-09-10)

**`homelabd` é a exceção à regra de 64m acima, e não por acidente de configuração — por medição.**
Ele é o único processo Go da casa que shella para o CLI do `docker` (`docker ps`, `docker
inspect`, `docker logs`, um processo filho de verdade por chamada — `cmd/homelab/state.go`), e
esses filhos vivem DENTRO do cgroup do `homelabd`, contando contra o mesmo teto que o heap Go
dele usa. Nenhum dos outros três processos Go (`caddy` é C, mas `portal` e `zot-minimal` contam)
tem esse custo.

O primeiro incidente real do projeto veio daqui: `/diag` no portal faz fan-out de uma chamada de
status por serviço gerenciado, cada uma fazendo `homelabd` shellar dois processos `docker`. Cinco
serviços, cinco chamadas concorrentes, três rajadas seguidas — `MemoryPeak` bateu exatamente nos
64M de `MemoryMax` e systemd matou a unit por OOM. A correção imediata foi limitar quantos
shellouts de `docker` o `homelabd` deixa rodar ao mesmo tempo (`maxConcurrentDockerShellouts = 2`,
`internal/api/server.go`) — mas a medição pós-correção, na mesma VM, mostrou que o teto de 64M em
si também precisava mudar:

| Concorrência de chamadas | Base (parado) | Pico | % do teto antigo (64M) |
|---|---:|---:|---:|
| 1 (serializado, sem paralelismo nenhum) | 33,7MB | 58,7MB | 87% |
| 2 (o teto novo de shellouts simultâneos) | 36,0MB | 57,9MB | 86% |
| 5 (a rajada original que derrubou a unit) | 36,7MB | 62,4MB | 93% |

Medido numa VM aarch64 de 1GiB (a mesma que substitui o Pi 3 enquanto o hardware final não chega),
com cinco serviços gerenciados: `systemctl restart homelabd`, três rodadas de N chamadas
concorrentes a `GET /services/<nome>/status` por rodada, `systemctl show homelabd -p MemoryPeak`
lido ao final. Procedência completa e os comandos exatos em
`.superpowers/sdd/2026-09-09-homelab-marco-2-portal/task-12-report.md`, seção "Teto de memória do
homelabd".

**A linha que decide é a de concorrência 1.** Mesmo SEM nenhuma sobreposição — um shellout de cada
vez, nada rodando ao mesmo tempo — o pico já batia 87% do teto. Isso não é um problema de
concorrência: é `64m` estreito demais para um processo cujo trabalho normal inclui gerar
subprocessos do CLI do `docker`, do mesmo jeito que a linha "apertado o suficiente... folgado o
suficiente" acima nunca foi escrita pensando nesse custo. O limite de concorrência (tabela acima,
linha 2) ajuda — reduz o pico de 93% para 86% na pior rajada — mas não resolve sozinho um teto que
já estava apertado no caso serializado.

**Decisão: `MemoryMax` do `homelabd` sobe de 64M para 128M, `GOMEMLIMIT` de 57MiB para 115MiB**
(mesma proporção de ~90% já usada para os processos Compose), em `deploy/homelabd.service`. 128M
dá ao pico mais alto já medido (62,4MB) quase o dobro de folga (pico em ~49% do teto novo) para
picos de GC, mais serviços gerenciados no futuro, e chamadas de `docker` mais caras do que as
medidas até agora — e continua sendo 1/8 da RAM total da máquina. Como `MemoryMax` é teto e não
reserva, essa mudança não consome nada do orçamento disponível para os serviços do usuário (§3) no
regime normal: o uso típico medido do `homelabd` (~12-37MB) continua bem abaixo tanto do teto
antigo quanto do novo — só muda o que acontece na rajada de fan-out, de "mata a unit" para "absorve
com folga". `GOMEMLIMIT` sobe junto pela mesma razão dada acima para não deixá-lo parado: um alvo
de GC pensado para um cgroup de 64M, depois que o cgroup real vira 128M, só gera GC mais agressivo
sem nenhum ganho de segurança — o que realmente ameaça o teto são os processos filhos do `docker`,
que `GOMEMLIMIT` nem enxerga (ele mira só o heap do próprio processo Go).

## 7. Fluxos

### 7.1 Aplicação

```
arquivo em /etc/homelab muda (inotify, com debounce)
 └─ materializa secrets.yml → /run/homelab/secrets/
 └─ docker compose config --format json
     └─ valida labels homelab.*, roles, redes, build:  (§6.3)
        └─ inválido? loga, MANTÉM o que está rodando, marca degraded
 └─ gera o Caddyfile → caddy validate
     └─ inválido? NÃO recarrega, mantém o roteamento anterior, marca degraded
 └─ docker compose -p homelab up -d --wait --remove-orphans
 └─ caddy reload
 └─ escreve /run/homelab/portal.json
```

**O Compose decide o que recriar.** Ele já hasheia a config resolvida de cada serviço e recria
apenas o que mudou — não existe `config-hash` próprio, nem arquivo de estado paralelo. `docker
compose ps` mostra a verdade.

**`--wait` faz o apply esperar os healthchecks.** Um serviço que não fica saudável faz o apply
retornar erro, que é registrado e exibido no Diagnóstico. O contêiner parado **não é removido**,
porque o log dele é o que se precisa ler para entender a falha.

**Sem rollback automático.** Voltar é trocar a tag no `compose.yml`: cinco segundos de edição, e
é para isso que o histórico do git existe. Rollback automático exigiria rastrear "última versão
boa" e um caminho de reversão, e essa complexidade não se paga aqui.

**`auto_apply` é um knob.** Com `true` (default), salvar o arquivo aplica. O deploy custa ~35MB
transientes do Compose (§3), o que num box de 1GB concorre com os serviços sob carga. Se isso
apertar no hardware, `auto_apply: false` transforma o apply em ação deliberada via
`homelabctl apply`, sem mudar mais nada.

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
(GHSA-fj56-5763-j8pp). É defeito de classe, não incompetência de nenhum deles; trocar de produto
não compra imunidade. A reescrita no proxy é a mitigação real.

**O cookie carrega apenas identidade, nunca autorização.** Payload `{user, exp}` assinado com
HMAC; `Domain=.denanis.lan`, `HttpOnly`, `Secure`, `SameSite=Lax`. As roles são lidas frescas da
view resolvida (§5.1) a cada verificação — um lookup em mapa. Ganho concreto: revogar acesso vale
no próximo request, não no próximo login.

Sessão sem estado no servidor sobrevive a restart do portal e custa zero de RAM. O preço é não
conseguir matar uma sessão específica antes de expirar; resolvido pelo `session_epoch` do usuário,
que ao ser incrementado invalida todas as sessões daquele usuário.

**Login:** bcrypt cost 10, deliberadamente **não** argon2 — argon2 é o que produz o pico de
memória acionável por não-autenticado (risco R2), e o A53 não tem extensão de criptografia.
Rate limit por IP dentro do próprio portal.

**CSRF:** `SameSite=Lax` já bloqueia POST cross-site com cookie. As ações de escrita exigem
adicionalmente um header `X-Homelab-CSRF`, que formulário de outro site não consegue enviar.

**Token para CLI — definido, não implementado na v1.** `Authorization: Bearer <token>`, verificado
no mesmo `/auth/verify` antes do cookie. Token aleatório de 32 bytes, guardado com hash em
`secrets.yml`, escopado por roles. Definir agora é o que impede o auth de precisar de cirurgia
quando a primeira CLI aparecer.

### 7.3 Logging

```
serviço → stdout/stderr → driver json-file do Docker → homelabd faz o stream
        → portal via SSE → aba de Diagnóstico
```

Não existe túnel TCP nem agente de log. Todo container já manda stdout para o driver do Docker, e
a Engine API tem `GET /containers/{id}/logs?follow=true`. O `homelabd` já tem o socket. Isso custa
zero portas, zero protocolos e zero processos a mais, e funciona automaticamente para imagem de
terceiro, que não teria como conhecer um túnel nosso.

**Rotação é configuração de dia zero, não otimização.** O driver `json-file` não rotaciona por
padrão e enche o cartão até ele morrer (risco R3). Configurada em `/etc/docker/daemon.json`
(`max-size: 10m`, `max-file: 2`), o que a aplica a todo container sem repetição no `compose.yml`.

**Renderização.** Serviços em Go emitem JSON estruturado (`log/slog` com `JSONHandler`). O parser
tenta ler cada linha como JSON com `level` e `msg`; conseguindo, renderiza estruturado com filtro
de nível; falhando, mostra o texto cru. Serviços de terceiro continuam funcionando sem adaptação.

**Autorização de log:** ver o log de um serviço exige ter acesso ao serviço — mesma role, nada
novo para configurar. A aba de Diagnóstico completa (todos os serviços, log do `homelabd`, log do
Caddy, resultado do último apply, config resolvida) exige `superuser`.

**Limites declarados:** há tail ao vivo e histórico recente (~20MB por serviço). Não há busca em
semanas de histórico — isso é território de Loki/Grafana e não cabe em 1GB. Se um dia for
necessário, o caminho honesto é enviar log para fora do Pi.

**Lacuna conhecida:** serviço que escreve em arquivo dentro do container em vez de stdout não
aparece em `docker logs`. A saída quase sempre é configurar o app para logar em stdout, que
praticamente todos suportam.

### 7.4 Roteamento

O `homelabd` gera um bloco de site por serviço com `homelab.exposure: private`. Com
`homelab.auth: none`, o bloco sai idêntico **sem a diretiva `forward_auth`** — a allowlist de
IP permanece, e o portal deixa de estar no caminho daquele serviço:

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

O `tls internal` do Caddy emite um certificado por host a partir da CA interna: raiz de ~10 anos,
intermediária de 7 dias renovada automaticamente. Não é necessário certificado wildcard. A raiz é
instalada uma vez por dispositivo.

O portal responde em `denanis.lan` e `portal.denanis.lan`, e `/login` **não** fica atrás do
forward-auth, pelo motivo óbvio.

**A allowlist é de CIDRs IPv4, e isso é uma restrição deliberada com uma condição atrelada.**
Verificado empiricamente contra um Caddy real: uma requisição vinda de `[::1]` toma 403,
porque nenhum dos CIDRs listados é IPv6. Numa rede doméstica com IPv6 — o padrão em fibra no
Brasil — isso bloquearia todo cliente que chegasse por IPv6.

A condição que torna a restrição segura: **o dnsmasq publica apenas registro `A`, nunca
`AAAA`**. Sem AAAA, o cliente resolve `*.denanis.lan` para o IPv4 do host e conecta por IPv4,
e a allowlist basta. `::1/128` entra na lista apenas para sondas locais e healthcheck.

Uma allowlist IPv6 completa não é viável: endereços globais vêm de um prefixo delegado pelo
provedor, que muda. Só `fe80::/10` e `fc00::/7` seriam estáveis, e não cobrem o caso real.
Por isso a escolha é evitar IPv6 no caminho, não tentar enumerá-lo.

**Consequência a não esquecer:** adicionar um registro AAAA sem estender `lan_cidrs` faria
todo cliente IPv6 tomar 403 em silêncio. O passo de end-to-end que verifica isso existe
justamente para a restrição ser testada em vez de lembrada.

## 8. Falhas

| O que quebra | O que acontece |
|---|---|
| Config inválida (label, role, rede, `build:`) | Apply recusado por inteiro, o que está rodando continua, erro no Diagnóstico |
| Imagem não resolve | O `compose up` falha naquele serviço; os demais que subiram continuam |
| Caddyfile gerado inválido | **Não recarrega.** `caddy validate` roda antes: um bug no gerador não pode derrubar o roteamento inteiro |
| Container não fica saudável | `--wait` retorna erro, container parado preservado para leitura de log |
| Portal cai | Forward-auth falha e os serviços com `auth: session` respondem 502; os com `auth: none` seguem servindo. Ponto único de falha real, mitigado com `restart: always` e healthcheck |
| **`homelabd` cai** | **Os containers continuam rodando.** Apenas para de aplicar e de reiniciar `unhealthy`. `Restart=always` no systemd |
| dockerd cai | Tudo para. `Restart=always`, e manter o cartão com espaço |

A linha em negrito é uma propriedade obtida de graça: o `homelabd` **aplica** estado e sai do
caminho, em vez de **supervisionar** processos. Ele pode ser morto, atualizado e depurado com o
homelab inteiro no ar. Um supervisor tradicional derrubaria tudo junto.

## 9. Ambiente de desenvolvimento

```bash
limactl start --name=pios --vm-type=vz --cpus=4 --memory=1 --disk=16 \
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

**O fluxo de desenvolvimento usa o Compose diretamente**, não o `homelabctl`:

```bash
docker compose -f compose.yml -f compose.dev.yml up relatorios-semanais --no-deps --build
docker compose config          # dry run: config resolvida, sem aplicar
```

**O que só aparece no hardware:**

- Ausência de extensões de criptografia e de LSE atomics — ver §2. Binário compilado com
  `-mcpu=native` roda na VM e dá SIGILL no Pi.
- Custo de tempo do bcrypt. Memória transporta bem entre VM e Pi; tempo não. O cost precisa ser
  calibrado no hardware.
- I/O do cartão, 50 a 150× mais lento.
- Throttling térmico progressivo entre 80 e 85°C, e instabilidade por fonte fraca. Verificar com
  `vcgencmd get_throttled` (`0x0` = nunca throttlou).
- Comportamento real do OOM killer sob pressão de microSD lento.
- **Bind mount do macOS não aplica permissão de arquivo.** Um arquivo `0600 root:root` montado do
  Mac foi lido por um uid não privilegiado dentro do container — artefato do virtiofs. Toda defesa
  de segredo baseada em permissão parece funcionar e não funciona. Por isso os segredos são
  materializados em tmpfs **dentro da VM** (§6.4), nunca em caminho vindo do host, e os testes de
  permissão de segredo rodam contra esse tmpfs.

## 10. Testes

A parte crítica de segurança deste sistema é quase toda lógica pura, o que permite testá-la
exaustivamente e barato.

1. **Validador de labels** — table-driven sobre a saída de `docker compose config`: label
   faltando, valor inválido, typo em prefixo `homelab.`, role inexistente, serviço com rota fora
   da rede do Caddy, `auth: none` combinado com `exposure: public`, `build:` fora do modo dev. Cada caso com a mensagem de erro esperada.
2. **Gerador de Caddyfile** — golden files a partir de configs resolvidas, com `caddy validate`
   rodando sobre a saída. Um golden por variante: `auth: session`, `auth: none` (sem
   `forward_auth`, com a allowlist mantida), o serviço reservado `portal`, e `internal` (que
   não deve gerar bloco nenhum).
3. **`homelabctl image import`** — tarball local e remota, incluindo `--sha256` divergente, e
   verificação de que o digest sobrevive à importação.
4. **Materialização de segredos** — permissão `0600`, tmpfs, e que o conteúdo chega em
   `/run/secrets/<nome>` dentro do container.
5. **Autorização** — tabela cobrindo usuário × serviço × exposure × IP de origem → permite/nega.
6. **Propagação de identidade — o teste que mais importa.** Existe uma variante desta classe de
   bug em que o proxy responde **200 normalmente** e simplesmente não propaga a identidade, sem log
   de erro: um teste que checasse apenas status code passaria com o RBAC completamente quebrado. O
   serviço piloto expõe um endpoint que ecoa os headers recebidos, e o teste afirma duas coisas:
   que `X-Homelab-User` chegou correto, **e** que um `X-Homelab-User: admin` enviado pelo cliente
   foi descartado.
7. **Apply end-to-end** contra o Docker real na VM: escrever `compose.yml`, aplicar, conferir
   container e rota; mudar e conferir a recriação; remover a entry e conferir `--remove-orphans`.

Desenvolvimento por TDD: teste antes da implementação em cada unidade acima.

## 11. Escopo da v1

**Entra:** VM Lima e checklist de bootstrap · dnsmasq com wildcard · Caddy com `tls internal`,
forward-auth e allowlist de IP · zot-minimal · `homelabd` (watch, materialização de segredos,
validação, geração do Caddyfile, apply via Compose, stream de eventos, restart de `unhealthy`,
API em socket unix, `portal.json`) · `homelabctl` incluindo `image import` · portal (HTML embutido, `/login`,
`/auth/verify`, catálogo com sidebar, aba de Diagnóstico com log ao vivo, status e config
resolvida, botões de restart e redeploy) · roles, usuários e `homelab.auth` · o app de relatórios semanais como
serviço piloto.

**Fica de fora — decisão, não esquecimento:** `homelab.exposure: public` (recusado no apply com
erro explicativo) · token de CLI (definido no design, não implementado) · SOPS · edição de config
pela web · Tailscale · blue-green e rollback automático · busca em histórico longo de log · barra
injetada no topo dos serviços · 2FA, reset de senha e auto-cadastro · rastreio de pico de memória
por container e os avisos de 80% do limite (§6.7) — implementar de verdade exige parsear
`mem_limit` de cada `compose.Service` e um laço de polling de `docker stats`, escopo de Marco 2;
um protótipo (`MemoryTracker`) foi escrito e removido no Marco 1 porque nada o instanciava e os
testes verdes davam a impressão contrária.

## 12. Marcos de implementação

**Marco 1 — plano de controle.** Bootstrap da VM, dnsmasq, Caddy, zot, `homelabd` e `homelabctl`.
Entrega verificável: `compose.yml` → containers rodando, roteados por subdomínio com TLS,
controláveis por linha de comando.

As labels `homelab.*` já são as definitivas do §6.3 e já são validadas. O que muda é só a geração
do Caddyfile: enquanto o portal não existe, o `homelabd` **omite o bloco `forward_auth`** e emite
apenas a allowlist de IP. Apontar `forward_auth` para um serviço inexistente faria toda rota
responder 502. A allowlist já vale desde o Marco 1, então nada fica alcançável de fora da LAN em
momento nenhum.

**Marco 2 — portal.** Portal com login, RBAC, catálogo com sidebar e aba de Diagnóstico; o
`forward_auth` passa a ser emitido; o serviço piloto entra atrás dele.

Cada marco é verificável isoladamente.

## 13. Riscos

**R1 — O cgroup de memória vem desabilitado no Pi OS, e falha em silêncio.** `mem_limit` e
`MemoryMax=` são aceitos sem erro e ignorados; `docker stats` mostra `0B`. Todo o isolamento
desenhado evapora. A issue RPi-Distro/pi-gen#917 pedindo o default foi aberta em 2026-04-18 e
fechada como `not_planned` em 2026-04-22 — seguirá sendo passo manual. Agravante: **a VM de
desenvolvimento aplica os limites**, então o comportamento se inverte exatamente na migração.
*Mitigação:* itens 2 e 3 do checklist §14, com verificação obrigatória.

**R2 — Pico de memória acionável de fora no endpoint de login.** Medição de controle: 6 POSTs
paralelos ao `/api/firstfactor` do Authelia, **com senha errada e sem sessão**, levaram o container
de 52 a 437MiB anon, com o `available` do sistema caindo de 510 para 136MB. O argon2 roda no
caminho da senha errada (defesa contra timing oracle), então o custo é pago pelo atacante não
autenticado. *Mitigação:* é a razão da escolha de bcrypt em vez de argon2, mais rate limit no
portal, mais `mem_limit` no container. As três, não duas.

**R3 — Morte do cartão SD por escrita.** Três causas somadas: driver `json-file` não rotaciona por
padrão; cada import de tarball custa cerca de 2× o tamanho em disco; swap em SD é escrita
aleatória. *Mitigação:* rotação no dia zero (§7.3), `noatime` e `commit=600`, journald volátil,
zram em vez de swapfile, microSD High Endurance. **Não** mover `/var/lib/docker` para SSD USB — no
Pi 3 a Ethernet é USB, e disco e rede passariam a competir no caminho de servir HTTP.

**R4 — O orçamento inteiro é extrapolação.** Ver §3. *Mitigação:* refazer o orçamento com `free -m`
no hardware antes de finalizar a config de produção.

**R5 — OOM killer sem swap escolhe a vítima errada.** Ele reage ao pico, não à média, e mira a
maior RSS — que é o `dockerd`. O serviço que vazou não é necessariamente o que morre. O momento de
maior aperto é o boot, quando tudo sobe junto. *Mitigação:* `mem_limit` em todo container,
`oom_score_adj` protegendo `dockerd` e o Caddy, e `auto_apply: false` se o pico do Compose apertar.

**R6 — O bootstrap de TLS pode atritar com o requisito de APIs consumidas por CLIs.** CA local
significa instalar a raiz em cada dispositivo, e cada runtime tem sua própria trust store: Node
exige `NODE_EXTRA_CA_CERTS`, Python usa o bundle do `certifi`, Java tem keystore próprio; só Go usa
a do sistema. No iOS são dois passos e o segundo é frequentemente esquecido (Ajustes > Geral >
Sobre > Ajustes de Confiança do Certificado). No Android a raiz vai para o user store e apps
nativos não confiam nela desde o Android 7. *Mitigação:* aceitar o atrito na v1, já que as CLIs
previstas serão em Go. Se doer, a alternativa é um domínio público real com ACME DNS-01, que
elimina o problema ao custo de ~US$12/ano e da exposição de todos os hostnames nos logs públicos
de Certificate Transparency.

**R7 — RBAC que falha aberto.** Ver §7.2. *Mitigação:* o teste de propagação de identidade
(§10.6), que verifica propagação e não status code.

**R8 — Label é string sem schema.** Consequência aceita da §4.1. *Mitigação:* falha fechada mais
recusa de label desconhecida com prefixo `homelab.` (§6.3), mais `homelabctl validate` no fluxo de
edição.

**R9 — O Pi vira ponto único de falha da casa.** Se ele for o DNS, quando o cartão morrer a
resolução de nomes da casa inteira para. Agravantes: Private DNS do Android ignora o resolver da
rede; Firefox com DoH ignora o DNS local; RDNSS por IPv6 pode contornar a option 6 do DHCP.
*Mitigação:* **nunca** anunciar um DNS secundário público junto — clientes não fazem failover
ordenado, e metade das consultas a `portal.denanis.lan` iria para o resolver público e voltaria
NXDOMAIN.

**R10 — IPv6 contorna a allowlist de IP por baixo.** A allowlist do Caddy é de CIDRs IPv4;
verificado empiricamente que `[::1]` toma 403. A mitigação é o dnsmasq publicar só `A`, o que
força os clientes a IPv4. O risco não é o 403 — é o inverso: se um dia alguém adicionar um
AAAA, ou se um cliente descobrir o IPv6 do host por outro caminho e o Caddy estiver escutando
em `::`, a proteção que parecia existir some ou passa a barrar todo mundo. *Mitigação:* o
passo de end-to-end que afirma o comportamento IPv6, mais a nota em §7.4.

**R11 — O Docker reescreve o IP de origem do tráfego local, e a allowlist não o vê.** Medido
na VM: uma requisição do próprio host para uma porta publicada chega ao Caddy com origem
`172.18.0.1`, o gateway da bridge, não `127.0.0.1`. Com a allowlist estrita, tudo que roda no
próprio Pi e fala com um serviço pelo proxy toma 403 — healthcheck, script local, `homelabctl`.
Cliente remoto não é afetado, porque o DNAT do Docker preserva o IP de origem de quem vem de
fora. *Mitigação:* `deploy/homelab.yml` inclui `172.16.0.0/12` com o porquê no comentário.
**Vale confirmar:** admitir a faixa da bridge significa aceitar que qualquer container alcança
qualquer serviço `private` pelo proxy. A postura estrita é remover a faixa e aceitar que nada
rodando no Pi alcança serviço pelo proxy.

**R12 — O bloco catch-all não devolve 421 sobre HTTPS, e isso é mais forte que o previsto.**
Medido: um host desconhecido não completa nem o handshake TLS, porque `tls internal` só emite
certificado para os nomes presentes na configuração e não há emissão sob demanda. O erro é de
SSL, não HTTP. A propriedade que importa — host desconhecido não chega em backend — é satisfeita
de forma mais forte do que o 421 previsto no §7.4, que segue valendo para tráfego que chegue com
SNI de um nome conhecido mas Host divergente.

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
9. Medir o pico do `docker compose up` sob carga, e decidir `auto_apply`.
10. Repetir o teste de POSTs paralelos no endpoint de login antes de expor qualquer coisa.
11. `vcgencmd get_throttled` após a primeira carga sustentada.

## 15. Procedência

O orçamento de memória, as comparações de componentes e os riscos vêm de uma pesquisa de 10
agentes conduzida em 2026-09-08, com uma passada adversarial que refutou vários números da própria
pesquisa (notadamente o consumo de `dockerd` e o do Authelia sob pressão). Onde o cético refutou, o
número do cético prevaleceu. Nenhuma medição foi feita em Raspberry Pi 3 real — ver §3.

A decisão de adotar Compose em vez de um formato próprio (§4.1) veio de revisão do design, não da
pesquisa, e reverteu a arquitetura original deste documento.

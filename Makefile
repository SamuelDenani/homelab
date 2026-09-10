BIN := bin/homelab
PORTAL_BIN := bin/portal
PORTAL_IMAGE := registry.denanis.lan/portal:dev
RELATORIOS_BIN := bin/relatorios
RELATORIOS_IMAGE := registry.denanis.lan/relatorios:dev

.PHONY: test test-integration build build-portal build-relatorios image-portal image-relatorios lint clean

test:
	go test ./...

test-integration:
	go test -tags=integration ./...

# Baseline ARMv8.0: nao definir GOARM64. O Cortex-A53 do Pi 3 nao tem LSE atomics.
build:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o $(BIN) ./cmd/homelab

# Mesmo baseline do target build: ARMv8.0, sem GOARM64. O binario roda dentro
# de um container FROM scratch (deploy/portal.Dockerfile), entao CGO_ENABLED=0
# nao e opcional.
build-portal:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o $(PORTAL_BIN) ./cmd/portal

# Mesmo baseline dos outros targets de build: ARMv8.0, sem GOARM64. Roda dentro
# de um container FROM scratch (services/relatorios/Dockerfile), sem shell,
# wget ou curl -- e por isso que o proprio binario sabe responder ao seu
# HEALTHCHECK via "relatorios -healthcheck" em vez de um comando externo.
build-relatorios:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o $(RELATORIOS_BIN) ./services/relatorios

# Builda no Mac com buildx --platform linux/arm64 e carrega no Docker local do
# Mac (--load). NUNCA builda no Pi -- o cartao SD faria isto levar dezenas de
# minutos. Depois de "make image-portal" falta levar a imagem ate a maquina
# alvo -- NAO com `docker push` contra registry.denanis.lan (ver deploy/
# README.md, secao Marco 2, passo 11, para o motivo e o comando real: `docker
# save` + `docker load` por tarball).
image-portal: build-portal
	cp deploy/portal.Dockerfile bin/Dockerfile
	docker buildx build --platform linux/arm64 -t $(PORTAL_IMAGE) --load -f bin/Dockerfile bin

# Mesmo padrao do image-portal, mesma razao: builda no Mac, NUNCA no Pi. O
# Dockerfile mora junto do codigo-fonte (services/relatorios/Dockerfile, nao
# deploy/), porque foi la que a Task 13 ja colocou -- so uma copia trivial
# para bin/, como o image-portal ja faz com o dele. A propria imagem custa
# quase nada para montar (FROM scratch + COPY: e so um tar), o caro e o
# "build-relatorios" que roda antes (o go build cross-compilado).
image-relatorios: build-relatorios
	cp services/relatorios/Dockerfile bin/Dockerfile
	docker buildx build --platform linux/arm64 -t $(RELATORIOS_IMAGE) --load -f bin/Dockerfile bin

lint:
	go vet ./...

clean:
	rm -rf bin

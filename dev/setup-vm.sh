#!/usr/bin/env bash
# Cria a VM Lima que emula o Pi 3: Debian 13 trixie, arm64 nativo, 1GiB, sem swap.
# NAO usar Docker Desktop: nele um container com -m 1g ve free -m = RAM do Mac
# inteira, e --platform linux/amd64 roda em silencio via Rosetta.
set -euo pipefail

# Guarda de idempotência: se a VM já existe, pula para verificação
if limactl list --format '{{.Name}}' | grep -qx pios; then
	echo "VM pios já existe. Pulando para verificação de fidelidade."
else
	limactl start --name=pios --vm-type=vz --cpus=4 --memory=1 --disk=16 \
	  --mount-type=virtiofs --tty=false template://debian-13

	limactl shell pios -- sudo bash -euo pipefail <<'REMOTE'
apt-get update
apt-get install -y ca-certificates curl dnsmasq
install -m 0755 -d /etc/apt/keyrings
curl -fsSL https://download.docker.com/linux/debian/gpg -o /etc/apt/keyrings/docker.asc
chmod a+r /etc/apt/keyrings/docker.asc
echo "deb [arch=arm64 signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/debian trixie stable" \
  > /etc/apt/sources.list.d/docker.list
apt-get update
apt-get install -y docker-ce docker-ce-cli containerd.io docker-compose-plugin

# O template do Lima liga containerd e buildkit rootless, que o Pi nao teria:
# ~47MB de buildkitd + 17-23MB de rootlesskit falseariam o orcamento de memoria.
systemctl --machine=lima@.host --user disable --now containerd.service buildkit.service 2>/dev/null || true
loginctl disable-linger lima 2>/dev/null || true

# Rotacao de log no dia zero: o driver json-file nao rotaciona por padrao e
# enche o cartao SD do Pi ate ele morrer.
mkdir -p /etc/docker
cat > /etc/docker/daemon.json <<'JSON'
{"log-driver":"json-file","log-opts":{"max-size":"10m","max-file":"2"}}
JSON
systemctl restart docker

mkdir -p /etc/homelab /run/homelab/secrets
chmod 0700 /run/homelab/secrets
REMOTE
fi

echo "VM pronta. Verificacao de fidelidade:"
limactl shell pios -- free -m
limactl shell pios -- sh -c 'cat /sys/fs/cgroup/cgroup.controllers'
limactl shell pios -- docker run --rm --memory 128m alpine cat /sys/fs/cgroup/memory.max
echo "O ultimo comando DEVE imprimir 134217728. Se imprimir 'max', o limite nao esta sendo aplicado."

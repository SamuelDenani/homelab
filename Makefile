BIN := bin/homelab

.PHONY: test test-integration build lint clean

test:
	go test ./...

test-integration:
	go test -tags=integration ./...

# Baseline ARMv8.0: nao definir GOARM64. O Cortex-A53 do Pi 3 nao tem LSE atomics.
build:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o $(BIN) ./cmd/homelab

lint:
	go vet ./...

clean:
	rm -rf bin

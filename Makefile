BIN := bin/homelab

.PHONY: test test-integration build lint clean

test:
	go test ./...

test-integration:
	go test -tags=integration ./...

build:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o $(BIN) ./cmd/homelab

lint:
	go vet ./...

clean:
	rm -rf bin

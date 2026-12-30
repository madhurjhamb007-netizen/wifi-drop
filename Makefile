GO ?= go
BIN_DIR := bin
BINARY := $(BIN_DIR)/wifi-drop

.PHONY: run build test race cover fmt vet check clean

run:
	$(GO) run ./cmd/wifi-drop

build:
	CGO_ENABLED=0 $(GO) build -trimpath -o $(BINARY) ./cmd/wifi-drop

test:
	$(GO) test ./...

race:
	$(GO) test -race ./...

cover:
	$(GO) test ./... -cover

fmt:
	gofmt -w .

vet:
	$(GO) vet ./...

check:
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed on:" && gofmt -l . && exit 1)
	$(GO) vet ./...
	$(GO) test ./...

clean:
	rm -rf $(BIN_DIR) dist coverage.out coverage.html

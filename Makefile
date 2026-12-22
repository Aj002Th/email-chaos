GO ?= go
BIN := mail-chaos
GOENV := CGO_ENABLED=0

.PHONY: all build build-race test vet race test-e2e test-e2e-race clean

all: build

build:
	$(GOENV) $(GO) build -o $(BIN) .

build-race:
	$(GO) build -race -o $(BIN)-race .

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

race:
	$(GO) test -race ./...

test-e2e: build
	$(GO) test -tags=e2e ./tests/e2e -v -timeout 5m

test-e2e-race: build-race
	MAIL_CHAOS_BIN=./$(BIN)-race $(GO) test -tags=e2e ./tests/e2e -v -timeout 10m

clean:
	rm -f $(BIN) $(BIN)-race coverage.out

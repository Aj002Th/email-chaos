GO ?= go
BIN := mail-chaos
GOENV := CGO_ENABLED=0

.PHONY: all build test vet race clean

all: build

build:
	$(GOENV) $(GO) build -o $(BIN) .

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

race:
	$(GO) test -race ./...

clean:
	rm -f $(BIN) $(BIN)-race coverage.out

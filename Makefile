GO ?= go
BIN := mail-chaos
GOENV := CGO_ENABLED=0
VERSION ?= dev

.PHONY: all build build-race release test vet race test-e2e test-e2e-race test-fuzz test-bench coverage check clean

all: build

build:
	$(GOENV) $(GO) build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o $(BIN) .

release:
	./scripts/build-release.sh "$(VERSION)"

build-race:
	$(GO) build -race -o $(BIN)-race .

test:
	$(GO) test -race ./...

vet:
	$(GO) vet ./...

race:
	$(GO) test -race ./...

test-e2e: build
	$(GO) test -tags=e2e ./tests/e2e -v -timeout 5m

test-e2e-race: build-race
	MAIL_CHAOS_BIN=./$(BIN)-race $(GO) test -tags=e2e ./tests/e2e -v -timeout 10m

test-fuzz:
	go test ./internal/messagegen -run '^$$' -fuzz FuzzMessagegenParseRaw -fuzztime 5s
	go test ./internal/graph -run '^$$' -fuzz FuzzGraphFilter -fuzztime 5s
	go test ./internal/ews -run '^$$' -fuzz FuzzEWSSOAPAction -fuzztime 5s

test-bench:
	go test ./internal/messagegen -bench . -benchmem -run '^$$'

coverage:
	go test ./... -coverprofile=coverage.out
	go tool cover -func=coverage.out | tail -n 15

check: test vet test-e2e
	@if go list -m all | grep -E 'ksogit|kingsoft'; then echo "private dependency found"; exit 1; else echo "dependency check ok"; fi

clean:
	rm -f $(BIN) $(BIN)-race coverage.out

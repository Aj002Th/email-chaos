# The binary name is fixed here, so it does not depend on the cmd directory name.
BINARY := imap-chaos
CMD := ./cmd/imap-chaos

.PHONY: build test run clean

build:
	go build -o $(BINARY) $(CMD)

test:
	go test ./...

run: build
	./$(BINARY) -config config.json

clean:
	rm -f $(BINARY)

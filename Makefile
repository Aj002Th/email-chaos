BINARY := imap-chaos

.PHONY: build test run clean

build:
	go build -o $(BINARY) .

test:
	go test ./...

run: build
	./$(BINARY) -config config.json

clean:
	rm -f $(BINARY)

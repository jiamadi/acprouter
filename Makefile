GO ?= go
BINARY := bin/acp-router

.PHONY: build test vet clean

build:
	mkdir -p bin
	$(GO) build -o $(BINARY) ./cmd/acp-router

test:
	$(GO) test -race ./...

vet:
	$(GO) vet ./...

clean:
	rm -f $(BINARY)

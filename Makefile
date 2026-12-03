GO ?= go
BINARY := bin/acpcli

.PHONY: build test vet clean

build:
	mkdir -p bin
	$(GO) build -o $(BINARY) .

test:
	$(GO) test -race ./...

vet:
	$(GO) vet ./...

clean:
	rm -f $(BINARY)

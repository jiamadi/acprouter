GO ?= go
BINARY := bin/acp-router
COMPAT_BINARY := bin/acpcli

.PHONY: build test vet clean

build:
	mkdir -p bin
	$(GO) build -o $(BINARY) .
	ln -sfn $(notdir $(BINARY)) $(COMPAT_BINARY)

test:
	$(GO) test -race ./...

vet:
	$(GO) vet ./...

clean:
	rm -f $(BINARY) $(COMPAT_BINARY)

GO ?= go
BINARY := bin/acp-router

.PHONY: build test vet clean

# On native macOS, cgo links the FSEvents bridge against Apple's SDK.
# If Go enables cgo by default but the SDK is missing, build ordinary mode.
# Explicit CGO_ENABLED settings and cross-compilation use Go's normal behavior.
build:
	mkdir -p bin
	@set -e; \
	target=$$($(GO) env GOOS); \
	host=$$($(GO) env GOHOSTOS); \
	if [ "$$target" = darwin ] && [ "$$host" = darwin ] && [ -z "$${CGO_ENABLED+x}" ]; then \
		if [ "$$($(GO) env CGO_ENABLED)" = 0 ]; then \
			echo "macOS Review disabled: Go has cgo disabled. Use CGO_ENABLED=1 make build to enable it." >&2; \
		elif ! xcode-select -p >/dev/null 2>&1 || ! xcrun --sdk macosx --show-sdk-path >/dev/null 2>&1 \
		      || ! xcrun --sdk macosx --find clang >/dev/null 2>&1; then \
			echo "macOS Review disabled: Apple Command Line Tools or macOS SDK unavailable. Building ordinary mode." >&2; \
			export CGO_ENABLED=0; \
		fi; \
	fi; \
	$(GO) build -o $(BINARY) ./cmd/acp-router

test:
	$(GO) test -race ./...

vet:
	$(GO) vet ./...

clean:
	rm -f $(BINARY)

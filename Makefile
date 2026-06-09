.PHONY: build build-gindog build-viz build-dot install install-gindog install-viz install-dot \
        test test-integration test-viz lint lint-viz fmt fmt-viz \
        tidy generate clean

# Override with `make install PREFIX=$HOME/.local` for a no-sudo install.
PREFIX ?= /usr/local
BINDIR  = $(PREFIX)/bin

build: build-gindog build-viz

build-gindog:
	go build -o bin/gindog ./cmd/gindog

build-viz:
	cd gindog-viz && cargo build --release

# Static graphviz `dot` for Diagram mode. Slow (2-5 min) — only run
# when you actually want the bundle. Output: dist-dot/<host>/dot.
# Skip if you'd rather rely on a system-installed graphviz.
build-dot:
	scripts/build-dot.sh

# `make install` ships both binaries — they're a bundle. gindog's
# sibling-binary lookup expects gindog-viz next to gindog, so they
# MUST land in the same directory.
install: install-gindog install-viz

install-gindog: build-gindog
	install -d $(BINDIR)
	install bin/gindog $(BINDIR)/gindog

install-viz: build-viz
	install -d $(BINDIR)
	install gindog-viz/target/release/gindog-viz $(BINDIR)/gindog-viz

# Drops the bundled dot next to gindog-viz; sibling-binary lookup will
# pick it up over anything on PATH. Run `make build-dot` first.
install-dot:
	install -d $(BINDIR)
	@if [ ! -f dist-dot/*/dot ] && [ ! -f dist-dot/dot ]; then \
		echo "no dist-dot/<host>/dot found — run 'make build-dot' first"; exit 1; \
	fi
	install $$(ls dist-dot/*/dot 2>/dev/null | head -1) $(BINDIR)/dot

test:
	go test -race ./...

test-integration:
	TESTCONTAINERS_RYUK_DISABLED=true go test -race -tags=integration ./...

test-viz:
	cd gindog-viz && cargo test

lint:
	golangci-lint run

lint-viz:
	cd gindog-viz && cargo fmt --check && cargo clippy --all-targets -- -D warnings

fmt:
	gofmt -w -s .

fmt-viz:
	cd gindog-viz && cargo fmt

tidy:
	go mod tidy

generate:
	sqlc generate

clean:
	rm -rf bin/ coverage.* dist-viz/ dist-dot/ build/
	cd gindog-viz && cargo clean

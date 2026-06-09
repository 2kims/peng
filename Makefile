.PHONY: build build-gindog build-tui build-dot install install-gindog install-tui install-dot \
        test test-integration test-viz lint lint-viz fmt fmt-viz \
        tidy generate clean

# Auto-detect install dir: check known locations for an existing `gindog`
# binary (in priority order) so reinstalls always land next to the active
# binary. Both binaries MUST be in the same directory — gindog uses a
# sibling lookup to find gindog-tui.
# Override: make install BINDIR=$HOME/.local/bin
_CANDIDATES := $(HOME)/.local/bin $(HOME)/bin /usr/local/bin
_LIVE_DIR   := $(firstword $(foreach d,$(_CANDIDATES),$(if $(wildcard $(d)/gindog),$(d),)))
BINDIR      ?= $(if $(_LIVE_DIR),$(_LIVE_DIR),/usr/local/bin)

build: build-gindog build-tui

build-gindog:
	go build -o bin/gindog ./cmd/gindog

build-tui:
	cd gindog-tui && /Users/mk/.cargo/bin/cargo build --release

# Static graphviz `dot` for Diagram mode. Slow (2-5 min) — only run
# when you actually want the bundle. Output: dist-dot/<host>/dot.
# Skip if you'd rather rely on a system-installed graphviz.
build-dot:
	scripts/build-dot.sh

# `make install` ships both binaries — they're a bundle. gindog's
# sibling-binary lookup expects gindog-tui next to gindog, so they
# MUST land in the same directory.
install: install-gindog install-tui

install-gindog: build-gindog
	install -d $(BINDIR)
	install bin/gindog $(BINDIR)/gindog

install-tui: build-tui
	install -d $(BINDIR)
	install gindog-tui/target/release/gindog-tui $(BINDIR)/gindog-tui

# Drops the bundled dot next to gindog-tui; sibling-binary lookup will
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
	cd gindog-tui && /Users/mk/.cargo/bin/cargo test

lint:
	golangci-lint run

lint-viz:
	cd gindog-tui && /Users/mk/.cargo/bin/cargo fmt --check && cargo clippy --all-targets -- -D warnings

fmt:
	gofmt -w -s .

fmt-viz:
	cd gindog-tui && /Users/mk/.cargo/bin/cargo fmt

tidy:
	go mod tidy

generate:
	sqlc generate

clean:
	rm -rf bin/ coverage.* dist-tui/ dist-dot/ build/
	cd gindog-tui && /Users/mk/.cargo/bin/cargo clean

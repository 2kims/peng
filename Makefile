.PHONY: build build-peng build-tui build-lint build-dot install install-peng install-tui install-lint install-dot \
        test test-integration test-viz test-peng-lint lint lint-viz lint-peng-lint fmt fmt-viz \
        release-check tidy generate clean

# Auto-detect install dir: check known locations for an existing `peng`
# binary (in priority order) so reinstalls always land next to the active
# binary. Both binaries MUST be in the same directory — peng uses a
# sibling lookup to find peng-tui.
# Override: make install BINDIR=$HOME/.local/bin
_CANDIDATES := $(HOME)/.local/bin $(HOME)/bin /usr/local/bin
_LIVE_DIR   := $(firstword $(foreach d,$(_CANDIDATES),$(if $(wildcard $(d)/peng),$(d),)))
BINDIR      ?= $(if $(_LIVE_DIR),$(_LIVE_DIR),/usr/local/bin)
CARGO       ?= cargo

build: build-peng build-tui build-lint

build-peng:
	go build -o bin/peng ./cmd/peng

build-tui:
	cd peng-tui && $(CARGO) build --release

# peng-lint, the migration linter (peng-lint/, its own toolchain pin).
# `peng lint` finds it next to peng, like peng-tui.
build-lint:
	cd peng-lint && $(CARGO) build --release

# Static graphviz `dot` for Diagram mode. Slow (2-5 min) — only run
# when you actually want the bundle. Output: dist-dot/<host>/dot.
# Skip if you'd rather rely on a system-installed graphviz.
build-dot:
	scripts/build-dot.sh

# `make install` ships both binaries — they're a bundle. peng's
# sibling-binary lookup expects peng-tui next to peng, so they
# MUST land in the same directory.
install: install-peng install-tui install-lint

install-peng: build-peng
	install -d $(BINDIR)
	install bin/peng $(BINDIR)/peng

install-tui: build-tui
	install -d $(BINDIR)
	install peng-tui/target/release/peng-tui $(BINDIR)/peng-tui

install-lint: build-lint
	install -d $(BINDIR)
	install peng-lint/target/release/peng-lint $(BINDIR)/peng-lint

# Drops the bundled dot next to peng-tui; sibling-binary lookup will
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
	cd peng-tui && $(CARGO) test

test-peng-lint:
	cd peng-lint && $(CARGO) test

lint:
	golangci-lint run

lint-viz:
	cd peng-tui && $(CARGO) fmt --check && $(CARGO) clippy --all-targets -- -D warnings

lint-peng-lint:
	cd peng-lint && $(CARGO) fmt --check && $(CARGO) clippy --all-targets -- -D warnings

release-check:
	docker run --rm -v $(CURDIR):/work -w /work goreleaser/goreleaser:v2.16.0 check

fmt:
	gofmt -w -s .

fmt-viz:
	cd peng-tui && $(CARGO) fmt

tidy:
	go mod tidy

generate:
	sqlc generate

clean:
	rm -rf bin/ coverage.* dist-tui/ dist-lint/ dist-dot/ build/
	cd peng-tui && $(CARGO) clean
	cd peng-lint && $(CARGO) clean

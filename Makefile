BINARY  := pipefire
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo 0.1.0-dev)
LDFLAGS := -s -w -X github.com/Szmelc-INC/pipefire/internal/cli.Version=$(VERSION)
PREFIX  ?= /usr/local
DESTDIR ?=

.PHONY: build test race vet fmt fmt-check completions completions-check install uninstall render livecheck smoke clean

build: ## compile bin/pipefire
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/$(BINARY) .

test: ## run the test suite (never touches the live PipeWire graph)
	go test ./...

race:
	go test -race ./...

vet:
	go vet ./...

fmt:
	gofmt -w $$(git ls-files '*.go' | grep -v '^vendor/')

fmt-check:
	@out=$$(gofmt -l $$(git ls-files '*.go' | grep -v '^vendor/')); \
	if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

completions: build ## regenerate completions/ from the CLI
	./bin/$(BINARY) completion bash > completions/pipefire.bash
	./bin/$(BINARY) completion zsh  > completions/_pipefire
	./bin/$(BINARY) completion fish > completions/pipefire.fish

completions-check: completions
	git diff --exit-code completions/

install: build ## install binary, completions, license and docs under $(DESTDIR)$(PREFIX)
	install -Dm755 bin/$(BINARY) $(DESTDIR)$(PREFIX)/bin/$(BINARY)
	install -Dm644 completions/pipefire.bash $(DESTDIR)$(PREFIX)/share/bash-completion/completions/pipefire
	install -Dm644 completions/_pipefire $(DESTDIR)$(PREFIX)/share/zsh/site-functions/_pipefire
	install -Dm644 completions/pipefire.fish $(DESTDIR)$(PREFIX)/share/fish/vendor_completions.d/pipefire.fish
	install -Dm644 LICENSE $(DESTDIR)$(PREFIX)/share/licenses/$(BINARY)/LICENSE
	install -Dm644 README.md $(DESTDIR)$(PREFIX)/share/doc/$(BINARY)/README.md
	install -Dm644 DESIGN.md $(DESTDIR)$(PREFIX)/share/doc/$(BINARY)/DESIGN.md

uninstall:
	rm -f $(DESTDIR)$(PREFIX)/bin/$(BINARY) \
	  $(DESTDIR)$(PREFIX)/share/bash-completion/completions/pipefire \
	  $(DESTDIR)$(PREFIX)/share/zsh/site-functions/_pipefire \
	  $(DESTDIR)$(PREFIX)/share/fish/vendor_completions.d/pipefire.fish
	rm -rf $(DESTDIR)$(PREFIX)/share/licenses/$(BINARY) $(DESTDIR)$(PREFIX)/share/doc/$(BINARY)

render: build ## print one read-only TUI frame: make render VIEW=mixer SIZE=120x40
	./bin/$(BINARY) tui --render $(or $(SIZE),120x40) --view $(or $(VIEW),overview)

livecheck: ## read-only: native dump must match pw-dump on the live graph
	go test -tags livecheck -run TestLiveParity -v ./internal/pw/native/

smoke: build ## mutations against a private PipeWire+WirePlumber: make smoke BACKEND=native|tools
	scripts/smoke-private.sh bin/$(BINARY) $(or $(BACKEND),native)

clean:
	rm -rf bin

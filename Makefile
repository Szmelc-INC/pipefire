BINARY  := pipefire
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo 0.1.0-dev)
LDFLAGS := -s -w -X github.com/Szmelc-INC/pipefire/internal/cli.Version=$(VERSION)
PREFIX  ?= /usr/local
DESTDIR ?=
LAUNCHER := szmelc-pipefire.desktop
ICONS   := $(DESTDIR)$(PREFIX)/share/icons/hicolor
# DESKTOP=1 makes `make install` also put a shortcut on your desktop.
DESKTOP ?=

.PHONY: build test race vet fmt fmt-check completions completions-check install desktop-shortcut uninstall render livecheck smoke clean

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
	install -d $(DESTDIR)$(PREFIX)/share/applications
	# Full path in Exec: the PATH of a desktop session may lack $(PREFIX)/bin.
	sed -E '/^(Try)?Exec=/s,=pipefire,=$(PREFIX)/bin/pipefire,' packaging/desktop/$(LAUNCHER) > $(DESTDIR)$(PREFIX)/share/applications/$(LAUNCHER)
	chmod 644 $(DESTDIR)$(PREFIX)/share/applications/$(LAUNCHER)
	install -Dm644 packaging/desktop/pipefire.svg $(ICONS)/scalable/apps/pipefire.svg
	for s in 256 128 64 32; do install -Dm644 packaging/desktop/pipefire-$$s.png $(ICONS)/$${s}x$$s/apps/pipefire.png || exit 1; done
	@if [ "$(DESKTOP)" = 1 ]; then $(MAKE) --no-print-directory desktop-shortcut; fi

desktop-shortcut: ## copy the installed launcher to your desktop (run as yourself, not root)
	@for d in $(DESTDIR)$(PREFIX)/share /usr/share; do \
	  src=$$d/applications/$(LAUNCHER); [ -f "$$src" ] && break; src=; \
	done; \
	[ -n "$$src" ] || { echo "launcher not installed; run 'make install' first" >&2; exit 1; }; \
	dir=$$(xdg-user-dir DESKTOP 2>/dev/null); dir=$${dir:-$$HOME/Desktop}; \
	install -Dm755 "$$src" "$$dir/$(LAUNCHER)" && echo "shortcut: $$dir/$(LAUNCHER)"

uninstall:
	rm -f $(DESTDIR)$(PREFIX)/bin/$(BINARY) \
	  $(DESTDIR)$(PREFIX)/share/bash-completion/completions/pipefire \
	  $(DESTDIR)$(PREFIX)/share/zsh/site-functions/_pipefire \
	  $(DESTDIR)$(PREFIX)/share/applications/$(LAUNCHER) \
	  $(ICONS)/scalable/apps/pipefire.svg \
	  $(foreach s,256 128 64 32,$(ICONS)/$(s)x$(s)/apps/pipefire.png) \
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

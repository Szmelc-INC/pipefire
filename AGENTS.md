# AGENTS.md

Guidance for coding agents working in this repository. The user's global rules win any
conflict with this file.

## Status

Phases 1 (CLI, doctor, snapshots, init-agnostic restart, TUI), 1b (native PipeWire protocol
client in pure Go, `internal/pw/native`), 2a (virtual nodes) and 2b (routing rules via a
WirePlumber hook, plugin workshop) of `DESIGN.md` are done. Next: Phase 3.
`README.md` documents what exists;
`DESIGN.md` / `DESIGN-RAW.md` / `AGENTIC-NOTES.md` are the vision.

## Commands

```sh
make build            # bin/pipefire
make test / race      # full suite, headless, never touches the live graph
make vet fmt fmt-check
make completions      # regenerate completions/ (CI checks they are current)
make render VIEW=mixer SIZE=120x40   # one read-only TUI frame from the live graph
make livecheck        # read-only: native dump must equal pw-dump on the live graph
make smoke BACKEND=native|tools      # mutations on a private PipeWire+WirePlumber pair
```

Dependencies are vendored (`vendor/`, `vendorHash = null` in the flake). After changing
`go.mod`, run `go mod tidy && go mod vendor`; CI fails if vendor is out of sync.

## Hard rules

- **Never mutate the user's live audio graph from tests or while verifying.** Live use is
  limited to read-only commands (`status`, `graph`, `device list`, `doctor` without
  `--fix`, `clock` without flags, `services`, any `--dry-run`, `tui --render`, `make livecheck`). Every
  mutation path is tested through `pw.FakeRunner` + `testdata/dump.json` (tools driver) or
  the native fake server, and smoke-tested on a private daemon pair.
- `testdata/dump.json` is synthetic. Never commit a real `pw-dump` (it contains device
  names and Bluetooth MAC addresses).
- All file writes go through `internal/paths` (`WriteFile`, `MkdirAll`, `Move`, `Remove`), which
  refuses anything outside the XDG config/state/cache homes. Do not call `os.WriteFile`
  elsewhere.
- Every routing/default/profile/clock change goes through `state.Mutator` (snapshot
  first, rollback on failure). Volume and mute are deliberately exempt.
- `systemctl` only when `initsys.Detect` returns `systemd`.
- Virtual nodes are drop-ins rendered by `internal/virt` (pure). Only files named
  `60-pipefire-<name>.conf` with a `# pipefire-spec:` line are PipeFire's; never list,
  rewrite or remove anything else in `pipewire.conf.d`. Removal moves files to
  `$XDG_STATE_HOME/pipefire/removed`, never deletes.
- Routing rules are WirePlumber 0.5 fragments rendered by `internal/wp` (pure). PipeFire
  owns `wireplumber.conf.d/60-pipefire-hook.conf` (`# pipefire-hook:` line),
  `61-pipefire-rule-NN-<name>.conf` (`# pipefire-rule:` line) and
  `$XDG_CONFIG_HOME/wireplumber/pipefire/`; nothing else there. The hook script is loaded by
  absolute path and must stay *wanted* (never *required*) so a broken script cannot stop
  WirePlumber. Applying rules restarts only WirePlumber, without restoring snapshot links.
  Smoke-test hook changes on a private PipeWire+WirePlumber (see below), never with `--apply`.
- Plugins are rendered by `internal/plugin` (pure except `Fetch`). PipeFire owns
  `wireplumber.conf.d/62-pipefire-plugin-<name>.conf`, `pipewire.conf.d/65-pipefire-plugin-*.conf`
  (both with a `# pipefire-plugin:` line), `$XDG_CONFIG_HOME/wireplumber/pipefire/plugins/`
  and `$XDG_STATE_HOME/pipefire/plugins.json`. Manifests may ship only scripts, rules and
  virtual nodes; never accept raw config, `context.exec` or shared objects. Git sources are
  read from the bare object store at a pinned commit (no checkout, no symlinks/submodules).
  Install/update must show the review and write nothing without `--yes`.
- **Testing drop-ins against a real daemon:** loopback and filter-chain modules connect to
  the default remote `pipewire-0`, not to the daemon that loaded them. A private test
  daemon must run with its own `XDG_RUNTIME_DIR` *and* `PIPEWIRE_RUNTIME_DIR` (temp dir)
  and `core.name = pipewire-0`, or its streams appear in the user's live graph.
- **Testing the WirePlumber hook:** run a private `wireplumber` next to that daemon with
  temp `XDG_CONFIG_HOME`/`XDG_STATE_HOME`/`XDG_DATA_HOME`, an unreachable
  `DBUS_SESSION_BUS_ADDRESS`, and a fragment that sets `hardware.audio`,
  `hardware.bluetooth`, `hardware.video-capture`, `support.dbus` and
  `support.reserve-device` to `disabled` in `main`. Otherwise it reserves the user's audio
  devices. Use `support.null-audio-sink` nodes as targets and `pw-cat -p -a -P '{ … }' -
  < /dev/zero` as streams; check `pw-link -l` and `WIREPLUMBER_DEBUG=s-linking:4`.

- **Native protocol tests.** Unit tests use the in-process fake server
  (`internal/pw/native/fake_test.go`), never a real socket. `livecheck` (build tag) may only
  bind objects and enumerate params on the live graph; never add a mutation to it, and never
  commit its output (device names, MACs). Changes are verified with
  `scripts/smoke-private.sh`, which refuses to mutate unless pipefire reports the temp socket.
  Never call `pipefire restart`/`reload` from it: they reach the user's init system.
- **An injected Runner always gets the tools driver** (`cli.App.setup`); only a nil Runner
  may select the native driver. Keep `TestInjectedRunnerNeverUsesNativeDriver` passing.
- The socket is resolved like libpipewire (`native.SocketCandidates`): `PIPEWIRE_REMOTE`,
  `-manager` first, `PIPEWIRE_RUNTIME_DIR` *instead of* `XDG_RUNTIME_DIR`, then
  `/run/pipewire`. Do not "simplify" it; private test daemons depend on it.

## Architecture decisions (keep)

- **Graph I/O goes through `pw.Driver`** (`pw.Tools` or `native.Driver`); `pw.Backend`
  delegates. Both must produce the same `pw.Graph` from `pw.BuildGraph`: the native driver
  converts values exactly like pw-dump prints them (`native/spajson.go`). Changes mirror
  the tools: link-factory + `object.linger`, `default.configured.*` JSON metadata, Profile
  `{index, save}`, volume/mute like WirePlumber's mixer-api (device `Route` with `save`,
  else node `Props`, cubic).
- **Native ids:** proxy ids are allocated like `pw_map` (sequential, reused only after the
  server's `remove_id`). Before acting on a registry id the native driver compares the live
  `object.serial` with the one from its last dump and re-resolves by name or fails with
  ESTALE. Constants come from the libspa headers; check new ones with a C program, and
  extend `testdata/golden.c` for new POD shapes.

- **Objects are stored by name, not id.** PipeWire reuses registry ids; snapshots key links
  by `node.name` + `port.name`, devices by `device.name`. Resolve to ids right before a
  call.
- **One Runner interface for every external program.** `pw.ExecRunner` in production,
  `pw.FakeRunner` in tests (canned output keyed by full command line, records calls).
- **Checks are pure.** `doctor.Run(env)` reads only its `Env`; fixes are `state.Action`s the
  caller runs through the mutator. New check = one function + a registry line + a test.
- **CLI renderers take an `io.Writer`** (`RenderGraph`, `RenderLinks`, `RenderReport`) so the
  TUI reuses them. The TUI's command palette runs real CLI commands in-process via
  `App.Exec`, so new CLI commands appear in the TUI for free.
- **TUI never blocks on a tool call.** Reads and mutations run as `tea.Cmd`s; `Update` only
  applies results. Test through `Update`/`View` (see `internal/tui/tui_test.go`).
- **Colours come from `ui.S`** (palette in `internal/ui`, overridable in config). Accent
  `#105c5c`/`#1f8a8a`, danger `#750f0f`/`#b83a3a`, silver `#c0c0c0`, aquamarine only for
  the cursor marker. No purple.

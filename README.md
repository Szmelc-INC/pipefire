# 🔥 PipeFire

[![CI](https://github.com/Szmelc-INC/pipefire/actions/workflows/ci.yml/badge.svg)](https://github.com/Szmelc-INC/pipefire/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-105c5c.svg)](LICENSE)
![Go](https://img.shields.io/badge/go-1.26%2B-1f8a8a.svg)
![PipeWire](https://img.shields.io/badge/PipeWire-1.x-c0c0c0.svg)
![WirePlumber](https://img.shields.io/badge/WirePlumber-0.5-c0c0c0.svg)

**One tool for the whole Linux audio stack.** PipeFire is a control plane, router and
self-healing wizard for PipeWire + WirePlumber, with a rich CLI and a TUI. It does not
replace PipeWire; it drives it.

- Inspect everything: daemons, clock, defaults, every node, port, link and device.
- Route anything to anything: channel-aware links, splitters (mono → many), mixers (many → mono).
- Mix: per-node volume and mute, default sink/source, device profiles, forced clock.
- Repair in flight: `pipefire wizard --fix` finds broken states and fixes the safe ones.
- Never lose your routing: every change takes a snapshot first; failures roll back by themselves.
- Works with or without systemd: systemd user units, runit/s6/OpenRC/dinit supervisors, or plain processes.

> Status: Phases **1**, **1b** (native PipeWire protocol client), **2a** and **2b** of
> [DESIGN.md](DESIGN.md) are done; Phases 3–4 are still to come. See the [roadmap](#roadmap).

## Install

**Arch Linux** via [SAUR](https://github.com/Szmelc-INC/SAUR) (signed, rebuilt from `main`
every night):

```sh
curl -fsSL https://szmelc-inc.github.io/SAUR/add | pkexec bash   # once: adds [saur] to pacman.conf
pkexec pacman -S saur/pipefire
```

Experimental builds of other branches are `pipefire-ex` in `[saur-ex]`. Or build the
PKGBUILD yourself:

```sh
git clone https://github.com/Szmelc-INC/pipefire && cd pipefire/packaging/arch && makepkg -si
```

**Nix:**

```sh
nix run github:Szmelc-INC/pipefire -- status
nix profile install github:Szmelc-INC/pipefire
```

**From source** (Go 1.26+):

```sh
make build
make install PREFIX=$HOME/.local     # system-wide: pkexec make install
```

Every install method adds a menu entry with an icon that opens the TUI. For a shortcut on the
desktop too, run `make desktop-shortcut` in a checkout as yourself (add the same `PREFIX=` you
installed with), or install with `make install DESKTOP=1 PREFIX=$HOME/.local`.

PipeFire talks to PipeWire over its native protocol, so no PipeWire tool is required. A few
stay useful: `pw-top` (`top`, the wizard's xrun check), `pw-config` (syntax check of
drop-ins), `pw-jack`, and the rest (`pw-dump`, `pw-link`, `pw-metadata`, `wpctl`) for the
`tools` backend. A missing tool only disables the feature that uses it.

## Backend

By default (`--backend auto`, `[backend] mode = "auto"`) PipeFire speaks the PipeWire native
protocol (version 3) itself, in pure Go: no libpipewire, no cgo, no `pw-*` processes. It
finds the socket the way libpipewire does (`$PIPEWIRE_REMOTE`, then `pipewire-0-manager`
and `pipewire-0` in `$PIPEWIRE_RUNTIME_DIR` or `$XDG_RUNTIME_DIR`, then `/run/pipewire`).
If that socket cannot be reached when PipeFire starts, it falls back to the stock tools.

| mode | graph reads and changes |
|------|-------------------------|
| `auto` | native protocol; the stock tools if the socket cannot be reached |
| `native` | native protocol only; an unreachable socket is an error |
| `tools` | `pw-dump`, `pw-link`, `pw-metadata`, `wpctl` (the Phase 1 adapter) |

- **Same results.** The native dump yields the same graph as `pw-dump`: values are
  converted the way `pw-dump` prints them. `make livecheck` compares both on your live graph,
  read-only. Changes write what the tools write: links through `link-factory` with
  `object.linger`, defaults as `default.configured.*` metadata, profiles with `save`, and
  volume and mute like WirePlumber's mixer API (a device node's `Route`, saved, or the
  node's own `Props`, cubic scale). `make smoke` runs links, volume, mute, default and clock
  against a private daemon. That daemon has no hardware, so the device `Route` write is
  checked differently: `make livecheck` confirms, read-only, that PipeFire picks the same
  route as `wpctl get-volume` for every node, and the encoded param matches libspa byte for
  byte. The write itself has not been run against a real device yet. `--backend tools`
  switches back to `wpctl`.
- **Registry ids are reused, serials are not.** PipeFire remembers the `object.serial` and
  name of every object it read. If an id now belongs to another object, the object is found
  again by name, but only when that name is unique (`node.name` often is not). Otherwise
  the change is refused with ESTALE instead of hitting the wrong node. The connection also
  echoes the registry generation to the server, so stale binds fail with ESTALE there too.
- **Long-lived use.** The TUI keeps one connection. After a daemon restart, PipeFire
  reconnects on the next call. `status` and `wizard` show which backend is active.
- `top` still samples `pw-top`.

## Quick tour

```sh
pipefire                      # opens the TUI on a terminal
pipefire status               # daemons, bridges, init system, clock, defaults, health
pipefire graph --ports        # tree of nodes, ports and links
pipefire wizard               # full audit with readable fixes
pipefire wizard --fix         # apply safe repairs (snapshot first, rollback on failure)

pipefire link Firefox "Music Bus"          # any-to-any, channels matched by name
pipefire link mic OBS --dry-run            # show the plan, change nothing
pipefire unlink "Music Bus"                # drop every link of a node
pipefire volume @sink 40%                  # also: +5%, -5%, 0.4
pipefire mute Firefox toggle
pipefire default "Test Headphones"
pipefire device profile headphones a2dp-sink
pipefire clock --quantum 256               # live, streams keep playing
pipefire clock --reset

pipefire create sink stream-mix -d "Stream mix"           # persistent virtual sink
pipefire create filter quiet --preset gain --gain -12 --apply
pipefire virtual list                      # live or pending restart

pipefire rule add music --app Spotify --to "USB DAC" --apply   # persistent routing rule
pipefire rule test                         # which rule routes each live stream

pipefire snapshot list
pipefire snapshot restore --dry-run        # what would change
pipefire reload                            # restart WirePlumber only, re-create links
pipefire restart --clean                   # whole stack; WirePlumber state backed up first
```

Every command accepts `--json` for scripting, `--no-color` (or `NO_COLOR`), `--timeout`
and `--config`. Mutating commands accept `--dry-run`. Nodes can be named by id, `#serial`,
exact `node.name`, or any unique part of the name/description; `@sink` and `@source`
mean the current defaults.

## Virtual nodes

`pipefire create <kind> <name>` (also `pipefire virtual create`) writes one persistent
drop-in per node to `$XDG_CONFIG_HOME/pipewire/pipewire.conf.d/60-pipefire-<name>.conf`.

| kind | what it makes | notable flags |
|------|---------------|---------------|
| `sink` | null sink: apps play into it, its monitor can be recorded or linked | `--description`, `--channels` |
| `source` | virtual microphone: link audio into it, apps record from it | `--channels mono` |
| `loopback` | `libpipewire-module-loopback`; `--mode sink` (new sink that plays to `--to`), `source` (new source fed from `--from`, a sink's monitor if it is a sink) or `bridge` | `--from`, `--to`, `--delay` |
| `filter` | `libpipewire-module-filter-chain` with a builtin preset: `gain`, `lowpass`, `highpass`; `--mode sink` or `source` | `--preset`, `--gain`, `--freq`, `--q` |

```sh
pipefire create loopback desktop-mic --mode source --from @sink   # record what you hear
pipefire create loopback monitor --mode bridge --from 57 --to @sink --delay 0.1
pipefire create filter mic-hp --mode source --preset highpass --freq 100 --dry-run
pipefire virtual show desktop-mic
pipefire virtual remove desktop-mic --apply
```

The file is checked with `pw-config` before it is written. Nothing changes in the running
graph until the PipeWire daemon restarts: `--apply` restarts the stack right away (running
streams drop for a moment; links are restored from a snapshot), otherwise run
`pipefire restart` when convenient. If the daemon does not come back with a new file,
`--apply` moves it aside (`$XDG_STATE_HOME/pipefire/removed/*.broken`), puts the previous
version back and restarts again. `--from`/`--to` accept ids, names and descriptions,
pinned to the node's `node.name`; `@sink`/`@source` (or no `--to`) follow whatever the
default device is at the time. Only files PipeFire wrote are
listed or removed, and removal moves them to `$XDG_STATE_HOME/pipefire/removed`.

## Routing rules

A rule sends every stream whose properties match to a fixed node: now, for streams that
start later, and after every restart. PipeFire installs one Lua hook into WirePlumber 0.5
(`select-target`, after the stock `find-defined-target`) and writes one fragment per rule:

```
$XDG_CONFIG_HOME/wireplumber/pipefire/route.lua                      the hook (PipeFire's copy)
$XDG_CONFIG_HOME/wireplumber/wireplumber.conf.d/60-pipefire-hook.conf  loads it
$XDG_CONFIG_HOME/wireplumber/wireplumber.conf.d/61-pipefire-rule-NN-<name>.conf
```

```sh
pipefire rule add music --app Spotify --to alsa_output.usb-dac.analog-stereo
pipefire rule add browsers --binary 'firefox*' --to Headphones --priority 10
pipefire rule add calls --role Communication --to headset --apply
pipefire rule add obs --match 'node.name=~^OBS' --to stream-mix
pipefire rule list                         # load order, target present?, streams routed now
pipefire rule test [stream]                # read-only: which rule wins for each stream
pipefire rule remove music --apply
pipefire rule sync --apply                 # after upgrading PipeFire: refresh the hook
```

- **Matching:** `--app` (`application.name`), `--binary` (`application.process.binary`),
  `--role` (`media.role`), `--class` (`media.class`), `--node` (`node.name`) and
  `--match key=value` for any property. All must match. A value is exact, a glob (`*`,
  `?`, whole value), or `~regex`.
- **Who wins:** an app's own target and a stream you moved by hand in a mixer (WirePlumber
  remembers that move) win over rules. Among rules, the lowest `--priority` (0–99, default
  50), then the name, goes first. A rule whose target is missing (an unplugged headset) is
  skipped, and the default device is used until the target comes back.
- **Applying:** rules load when WirePlumber starts. `--apply` restarts only WirePlumber.
  PipeWire and the audio keep running, and existing streams are re-routed. Links from the
  pre-restart snapshot are deliberately not restored, because they would pin streams to
  their old targets. If WirePlumber does not come back, the change is moved aside
  (`*.broken`) and WirePlumber restarts again. Every other restart (`pipefire restart`,
  `reload`, `virtual … --apply`) restores links too, but leaves out the streams a rule
  routes.
- **Safety:** the script is *wanted*, not *required*, by a required virtual feature. A
  script that fails to load is logged and ignored, and WirePlumber keeps routing with its
  stock hooks. Each fragment is checked with `pw-config` before it is written. Versions
  older than 0.5 are refused.
- `pipefire wizard` reports a missing or outdated hook (fixable), unreadable rule files
  and rules whose target is absent.

## Plugin workshop

A plugin is a Git repository (or a local directory) with a `pipefire-plugin.toml` that
ships WirePlumber Lua scripts, routing rules and virtual nodes. Nothing else: no raw
config fragments, no shared objects, no `context.exec`. PipeFire renders every file itself.

```toml
name = "streaming-kit"
version = "1.2.0"
description = "Stream mix bus, OBS routing and a ducking hook"
license = "MIT"

[[script]]                 # WirePlumber Lua script
file = "scripts/duck.lua"
feature = "duck"
hook = true                # registers event hooks: load before events are dispatched

[[rule]]                   # same fields as `pipefire rule add`
name = "obs"
priority = 40
target = "stream-mix"
match = { "node.name" = "~^OBS" }

[[virtual]]                # same fields as `pipefire create`
kind = "sink"
name = "stream-mix"
channels = "FL,FR"
```

```sh
pipefire plugin install https://example.org/you/pf-streaming.git           # review only, exits 1
pipefire plugin install https://example.org/you/pf-streaming.git --ref v1.2.0 --yes --apply
pipefire plugin install ./my-plugin --yes                                   # local directory
pipefire plugin install streaming-kit                                       # name from an index
pipefire plugin list | show <name>
pipefire plugin disable <name> | enable <name>
pipefire plugin update <name>              # shows the new commit for review; --yes writes it
pipefire plugin remove <name> --apply
pipefire plugin search [term]              # configured indexes only
```

- **Review first.** `install` and `update` fetch, validate and print the commit, every file
  to be written and every script in full. Nothing is written without `--yes`. Scripts run
  inside WirePlumber with your privileges: read them before you confirm.
- **Pinned sources.** Git sources (`https://`, `ssh://`, `file://`) are bare clones under
  `$XDG_CACHE_HOME/pipefire/plugins`, pinned to one commit and read straight from the
  object store. There is no checkout, and symlinks and submodules are refused. A local
  directory is not pinned; `update` re-reads it.
- **Files.** Scripts go to `$XDG_CONFIG_HOME/wireplumber/pipefire/plugins/<name>/`, scripts
  and rules are registered by `wireplumber.conf.d/62-pipefire-plugin-<name>.conf`, and
  each virtual node is `pipewire.conf.d/65-pipefire-plugin-<name>--<node>.conf`. Each file
  carries a `# pipefire-plugin:` marker. Plugin rules load after your own (`61-`), so your
  rule wins a tie. `pipefire virtual` never lists or removes plugin drop-ins.
- **Safety.** Scripts are *wanted*, never *required*, like the routing hook, so a broken
  script cannot stop WirePlumber. A virtual node name already used in the graph, by your
  virtual nodes or by another plugin is refused. `disable` parks the config files under `$XDG_STATE_HOME/pipefire/plugins/disabled`;
  `remove` moves every file to `$XDG_STATE_HOME/pipefire/removed`, never deletes.
  `--apply` restarts WirePlumber, or the whole stack when the plugin ships virtual nodes.
- **Indexes.** `pipefire plugin search` reads Git repositories listed in `[plugins] indexes`
  (none by default). An index is a `pipefire-index.toml` with `[[plugin]]` tables
  (`name`, `description`, `source`, `ref`, `tags`).

## TUI

`pipefire` (or `pipefire tui`) opens six views: **overview**, **graph**, **mixer**,
**devices**, **wizard** and a live **log** of graph changes.

| key | action |
|-----|--------|
| `1`–`6`, `tab` | switch view |
| `j`/`k` | move |
| `←`/`→`, `m`, `d` | mixer: volume ±5 %, mute, make default |
| `←`/`→`, `enter` | devices: pick and apply a profile |
| `f` | wizard: repair everything auto-fixable |
| `:` | command palette: every CLI command works here |
| `?` | help |

`pipefire tui --render 120x40 --view mixer` prints one frame without a terminal.

## Safety model

- **Never touches system files.** Every write goes through one guard that only allows the
  user's XDG config/state/cache homes and refuses `/etc`, `/usr` and friends, even through
  symlinks.
- **Snapshot first.** Links, defaults, device profiles and the forced clock are snapshotted
  (by node and port *name*, never by registry id) before any change, under
  `$XDG_STATE_HOME/pipefire/snapshots`. If a step fails, the finished steps are rolled back.
  `pipefire snapshot restore` undoes anything. Volume and mute are instantly reversible, so
  they skip snapshots.
- **Drop-ins, not system config.** Virtual nodes are user drop-ins that PipeFire owns by
  file name and an embedded spec line; anything else in `pipewire.conf.d` is never touched.
  Routing rules follow the same rule in `wireplumber.conf.d` (`60-pipefire-hook.conf`,
  `61-pipefire-rule-*.conf` with a marker line); other fragments are never touched.
  Plugin files carry their own marker (`62-`/`65-pipefire-plugin-*`) and are only ever
  rendered by PipeFire from a reviewed, pinned manifest.
- **No init lock-in.** `systemctl` is used only when systemd is the running user manager.
  Supervised processes are signalled and left to their supervisor; free-standing ones are
  respawned with their original command line.
- **Right object or nothing.** Ids are checked against `object.serial` before every change
  (see [Backend](#backend)).
- **Readable errors.** Raw tool and protocol errors (ESTALE, EBUSY, "Host is down", missing
  tools) are translated into a sentence and a fix command.

## Configuration

`pipefire config init` writes `$XDG_CONFIG_HOME/pipefire/config.toml`:

```toml
[ui]
color = "auto"            # auto | always | never
[ui.colors]               # override any palette colour
# accent = "#105c5c"
[snapshots]
keep = 50
[doctor]                  # settings of `pipefire wizard` (the section keeps its old name)
skip = []                 # check ids from `pipefire wizard --list`
[backend]
mode = "auto"             # auto | native | tools (--backend overrides)
[exec]
timeout = "8s"            # per PipeWire call (protocol round trip or tool run)
[tui]
refresh = "2s"
start_view = "overview"
[plugins]
indexes = []              # Git repos with a pipefire-index.toml (trusted only)
```

Unknown keys are errors, so typos never pass silently.

## Completions

Generated scripts live in `completions/` and are installed by the PKGBUILD, the flake and
`make install`. Or generate them: `pipefire completion bash|zsh|fish`. Node, device and
profile names complete from the live graph.

## Architecture

```
main.go             entry: CLI + TUI wiring
internal/pw         Backend + Driver API, graph model, tools driver (Runner exec / fake, pw-dump parser), error translation
internal/pw/native  native protocol: SPA POD codec, connection, registry, native Driver (serial tracking)
internal/state      snapshots (name-keyed), restore planner, snapshot-first mutator with rollback
internal/doctor     checks + fix plans (pure functions of an Env)
internal/initsys    init detection, per-service restart strategies
internal/virt       virtual node specs → pipewire.conf.d drop-ins (pure render/parse)
internal/wp         routing rules → wireplumber.conf.d fragments + embedded Lua hook (pure)
internal/plugin     plugin manifests, pinned Git/dir sources, fragment rendering, indexes
internal/paths      XDG paths + write guard
internal/config     TOML config
internal/cli        cobra commands, coloured grouped help
internal/tui        bubbletea UI
```

Graph reads and changes go through one `Driver` interface with two implementations: the
native protocol client and the stock-tools driver. Programs no driver replaces (`pw-top`,
`pw-config`, `systemctl`) go through one `Runner` interface. Tests run on fixtures, a fake
runner and an in-process fake PipeWire server, so they never touch a live graph. An App
with an injected runner always gets the tools driver.

## Roadmap

| Phase | Scope | State |
|-------|-------|-------|
| 1 | status, graph, top, wizard `--fix`, devices, init-agnostic restart/reload, snapshots, TUI | **done** |
| 1b | native PipeWire protocol client (`pipewire-0` socket, `object.serial` tracking, ESTALE recovery) behind the same `Backend` API | **done** (`top` still uses `pw-top`) |
| 2a | virtual sinks / sources / loopbacks / filter-chain drop-ins (`pipefire create`, `pipefire virtual`) | **done** |
| 2b | WirePlumber Lua hook injection + persistent routing rules (`pipefire rule`); plugin "workshop" (`pipefire plugin …`) | **done** |
| 3 | TUI patchbay matrix, live VU meters, FFT spectrum visualizer, live event stream instead of polling | planned |
| 4 | parametric EQ builder, LADSPA/LV2 templates, RTP/VBAN/AirPlay/ROC managers, Bluetooth codec forcing, WebUI | planned |

## Development

```sh
make build test race vet fmt
make render VIEW=wizard SIZE=120x40   # eyeball a TUI frame
make completions                      # regenerate completions/
make livecheck                        # read-only: native dump vs pw-dump on your live graph
make smoke BACKEND=native             # changes against a private PipeWire+WirePlumber pair
```

Tests must never mutate the live graph: use `pw.FakeRunner` and `testdata/dump.json`, or the
fake server in `internal/pw/native/fake_test.go` for the protocol.
`internal/pw/native/testdata/golden.c` regenerates the POD fixtures with libspa's encoder.

## License

[MIT](LICENSE)

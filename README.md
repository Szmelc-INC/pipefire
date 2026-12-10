# 🔥 PipeFire

[![CI](https://github.com/Szmelc-INC/pipefire/actions/workflows/ci.yml/badge.svg)](https://github.com/Szmelc-INC/pipefire/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-105c5c.svg)](LICENSE)
![Go](https://img.shields.io/badge/go-1.26%2B-1f8a8a.svg)
![PipeWire](https://img.shields.io/badge/PipeWire-1.x-c0c0c0.svg)
![WirePlumber](https://img.shields.io/badge/WirePlumber-0.5-c0c0c0.svg)

**One tool for the whole Linux audio stack.** PipeFire is a control plane, router and
self-healing doctor for PipeWire + WirePlumber, with a rich CLI and a TUI. It does not
replace PipeWire; it drives it.

- Inspect everything: daemons, clock, defaults, every node, port, link and device.
- Route anything to anything: channel-aware links, splitters (mono → many), mixers (many → mono).
- Mix: per-node volume and mute, default sink/source, device profiles, forced clock.
- Repair in flight: `pipefire doctor --fix` finds broken states and fixes the safe ones.
- Never lose your routing: every change takes a snapshot first; failures roll back by themselves.
- Works with or without systemd: systemd user units, runit/s6/OpenRC/dinit supervisors, or plain processes.

> Status: **Phase 1** of [DESIGN.md](DESIGN.md) (diagnostics, routing, snapshots, TUI), built on
> an adapter over the stock PipeWire tools. The native protocol client and Phases 2–4 are still
> to come; see the [roadmap](#roadmap).

## Install

**Arch Linux** (from the repo):

```sh
git clone https://github.com/Szmelc-INC/pipefire && cd pipefire/packaging && makepkg -si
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

Runtime needs the stock PipeWire tools: `pw-dump` (required), `pw-link`, `pw-metadata`,
`wpctl`, `pw-top` (optional; a missing tool only disables the features that use it).

## Quick tour

```sh
pipefire                      # opens the TUI on a terminal
pipefire status               # daemons, bridges, init system, clock, defaults, health
pipefire graph --ports        # tree of nodes, ports and links
pipefire doctor               # full audit with readable fixes
pipefire doctor --fix         # apply safe repairs (snapshot first, rollback on failure)

pipefire link Firefox "Music Bus"          # any-to-any, channels matched by name
pipefire link mic OBS --dry-run            # show the plan, change nothing
pipefire unlink "Music Bus"                # drop every link of a node
pipefire volume @sink 40%                  # also: +5%, -5%, 0.4
pipefire mute Firefox toggle
pipefire default "Test Headphones"
pipefire device profile headphones a2dp-sink
pipefire clock --quantum 256               # live, streams keep playing
pipefire clock --reset

pipefire snapshot list
pipefire snapshot restore --dry-run        # what would change
pipefire reload                            # restart WirePlumber only, re-create links
pipefire restart --clean                   # whole stack; WirePlumber state backed up first
```

Every command accepts `--json` for scripting, `--no-color` (or `NO_COLOR`), `--timeout`
and `--config`. Mutating commands accept `--dry-run`. Nodes can be named by id, `#serial`,
exact `node.name`, or any unique part of the name/description; `@sink` and `@source`
mean the current defaults.

## TUI

`pipefire` (or `pipefire tui`) opens six views: **overview**, **graph**, **mixer**,
**devices**, **doctor** and a live **log** of graph changes.

| key | action |
|-----|--------|
| `1`–`6`, `tab` | switch view |
| `j`/`k` | move |
| `←`/`→`, `m`, `d` | mixer: volume ±5 %, mute, make default |
| `←`/`→`, `enter` | devices: pick and apply a profile |
| `f` | doctor: repair everything auto-fixable |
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
- **No init lock-in.** `systemctl` is used only when systemd is the running user manager.
  Supervised processes are signalled and left to their supervisor; free-standing ones are
  respawned with their original command line.
- **Readable errors.** Raw tool errors (ESTALE, EBUSY, "Host is down", missing tools) are
  translated into a sentence and a fix command.

## Configuration

`pipefire config init` writes `$XDG_CONFIG_HOME/pipefire/config.toml`:

```toml
[ui]
color = "auto"            # auto | always | never
[ui.colors]               # override any palette colour
# accent = "#105c5c"
[snapshots]
keep = 50
[doctor]
skip = []                 # check ids from `pipefire doctor --list`
[exec]
timeout = "8s"
[tui]
refresh = "2s"
start_view = "overview"
```

Unknown keys are errors, so typos never pass silently.

## Completions

Generated scripts live in `completions/` and are installed by the PKGBUILD, the flake and
`make install`. Or generate them: `pipefire completion bash|zsh|fish`. Node, device and
profile names complete from the live graph.

## Architecture

```
main.go             entry: CLI + TUI wiring
internal/pw         adapter: Runner (exec / fake), pw-dump parser, graph model, backend ops, error translation
internal/state      snapshots (name-keyed), restore planner, snapshot-first mutator with rollback
internal/doctor     checks + fix plans (pure functions of an Env)
internal/initsys    init detection, per-service restart strategies
internal/paths      XDG paths + write guard
internal/config     TOML config
internal/cli        cobra commands, coloured grouped help
internal/tui        bubbletea UI
```

The adapter currently drives the stock tools (`pw-dump`, `pw-link`, `pw-metadata`,
`wpctl`, `pw-top`). Everything external goes through one `Runner` interface, so the test
suite runs on fixtures and a fake runner and never touches a live graph. A native protocol
client (or a Rust core, as DESIGN.md sketches) can replace the adapter behind the same
`Backend` API.

## Roadmap

| Phase | Scope | State |
|-------|-------|-------|
| 1 | status, graph, top, doctor `--fix`, devices, init-agnostic restart/reload, snapshots, TUI | **done via the stock-tools adapter** |
| 1b | native PipeWire protocol client (`pipewire-0` socket, `object.serial` tracking, ESTALE recovery) behind the same `Backend` API | pending |
| 2 | virtual sinks / loopbacks / filter-chain drop-ins, WirePlumber Lua hook injection, plugin "workshop" (`pipefire plugin …`), persistent routing rules | planned |
| 3 | TUI patchbay matrix, live VU meters, FFT spectrum visualizer, live event stream instead of polling | planned |
| 4 | parametric EQ builder, LADSPA/LV2 templates, RTP/VBAN/AirPlay/ROC managers, Bluetooth codec forcing, WebUI | planned |

## Development

```sh
make build test race vet fmt
make render VIEW=doctor SIZE=120x40   # eyeball a TUI frame
make completions                      # regenerate completions/
```

Tests must never mutate the live graph: use `pw.FakeRunner` and `testdata/dump.json`.

## License

[MIT](LICENSE)

# ARCHITECTURAL & CONCEPTUAL REPORT: PIPEFIRE (`pipefire`)

## 1. What is PipeFire?
PipeFire is not another sound server or a replacement for PipeWire. It is a **unified control plane, routing engine, and self-healing diagnostic suite (CLI/TUI/WebUI)** for Linux/Unix multimedia that binds PipeWire, WirePlumber, and their compatibility layers into a single, deterministic tool.

It consolidates the capabilities of a dozen fragmented utilities (such as `qpwgraph`, `Helvum`, `pwvucontrol`, `alsamixer`, `cava`, `Pulsemeeter`, `QjackCtl`, `pacat`, and `pw-top`) into one cohesive ecosystem built on the **Szmelc Methodology**: absolute modularity, total configurability, and uncompromising terminal-first ergonomics (CLI + TUI) backed by an optional WebUI.

---

## 2. What is the Problem & Why Must This Exist?
While the modern Linux multimedia stack (PipeWire + WirePlumber) is technologically superior, the user and administrator experience suffers from severe fragmentation:

- **Tooling Fragmentation:** You need one app to adjust per-stream volume, another to wire graph nodes, a third for parametric EQ, a fourth for profiling/diagnostics, and a fifth for audio spectrum visualization.
- **Configuration Friction:** Building persistent routing rules, virtual devices, or DSP filter chains requires manually writing WirePlumber Lua scripts or editing deeply nested SPA-JSON files.
- **"In-Flight" Fragility:** Switching Bluetooth codecs, hot-plugging USB interfaces, or hitting sample-rate mismatches frequently deadlocks the graph or mutes outputs. Recovery usually requires restarting daemons and losing active connections.
- **No Standardized Extension Ecosystem:** Community DSP presets, routing scripts, and device profiles are scattered across forums and repos with no unified way to install, update, or toggle them.

PipeFire must exist to eliminate this cognitive and technical overhead—providing a single interface that discovers everything, routes anything to anything, and automatically heals broken states.

---

## 3. How Do We Solve It?
Instead of building a rigid monolith, PipeFire operates as a **modular, plugin-driven orchestrator** modeled after *Steam Workshop* mechanics:

1. **Native Low-Level Integration:** Communicates directly with the PipeWire server via the native Unix socket protocol (`libpipewire-module-protocol-native`) and dynamically injects policies into WirePlumber without requiring users to hand-code Lua.
2. **Any-to-Any Graph Routing:** A routing engine supporting arbitrary connections (many-to-many, splitters, mixers, loopbacks), hot-plugged DSP chains (LADSPA/LV2/Parametric EQ/Echo Cancel), network audio streams (RTP, VBAN, AirPlay, Snapcast), and V4L2 camera feeds.
3. **"Workshop" Plugin Ecosystem:** A built-in package manager (`pipefire plugin`) that fetches, updates, and toggles verified modules, Lua routing hooks, and DSP templates directly from Git repositories in one command.
4. **Self-Healing Watchdog Engine:** Continuously monitors graph health, quantum/latency drift, XRUNs, and permissions. `pipefire doctor --fix` automatically detects stale objects, stuck profiles, or missing dependencies and repairs them without dropping active audio.
5. **Terminal-First Interface (CLI + TUI):** Rich, color-coded, structured console output (with `--json` flags for scripting) paired with a multi-pane TUI combining a live patchbay matrix, VU mixer, FFT spectrum visualizer, and real-time log inspector.

---

## 4. How MUST It Work? (Critical Requirements)
- **Zero-Downtime & "In-Flight" Execution:** Configuration reloads, filter insertions, Bluetooth codec switches, and automated repairs must happen live without killing active audio/video streams.
- **Atomic & Reversible Operations:** Every graph mutation or config write must be preceded by a state snapshot, enabling instant rollback if anything breaks.
- **Init-System Agnostic:** Must provide first-class `systemd` user service integration while remaining completely independent of it—running seamlessly as a standalone process or under OpenRC, runit, or s6.
- **Graceful Degradation:** If a subsystem is missing (e.g., no JACK support or no Bluetooth adapter), PipeFire must never crash; it disables that specific plugin module and operates at peak capacity with available components.
- **Strict User-Space Isolation:** All generated configurations must live exclusively inside `$XDG_CONFIG_HOME/pipewire/` and `$XDG_CONFIG_HOME/wireplumber/` as clean, modular drop-in files.

---

## 5. How MUST It NOT Work? (Anti-Patterns & Hard Prohibitions)
- **NEVER Overwrite System Files:** PipeFire must never touch `/etc/pipewire` or `/usr/share/wireplumber`. System package updates must never wipe user configurations.
- **NEVER Hardcode Distro or Init Lock-In:** No hardcoded `systemctl` or `pacman` calls without environment detection and fallback paths. While Arch Linux is the primary testbed, the architecture must remain universal across Linux/Unix.
- **NEVER Leave Orphaned State:** Shutting down or restarting PipeFire must never leave zombie virtual nodes or stale registry references (`ESTALE`) behind in the PipeWire graph.
- **NEVER Block the UI or Audio Thread:** Network operations (fetching plugins) and FFT spectrum analysis (via lock-free shared ringbuffers) must run asynchronously so they never stutter the TUI or cause XRUNs in real-time audio threads.
- **NEVER Expose Cryptic Errors:** Raw stack traces or obscure C/SPA errno codes must be translated into human-readable diagnostics paired with an actionable fix command.


---

# SYSTEM SPECIFICATION: PIPEFIRE (`pipefire`)
## 1. CORE OBJECTIVE & PHILOSOPHY
Build a universal, self-healing, modular Linux/Unix multimedia orchestration daemon, CLI, TUI, and WebUI wrapping PipeWire and WirePlumber. Target OS: Arch Linux first, portable across all Linux/Unix distributions.
- **Absolute Modularity (Szmelc Methodology):** Decoupled plugin architecture. Runs as a full-stack daemon manager, standalone TUI patchbay, headless CLI routing tool, or diagnostic wrapper. Adapts dynamically to available backends without hard failures.
- **Total Configurability:** Declarative configuration via SPA-JSON, TOML, and Lua drop-ins (`$XDG_CONFIG_HOME/pipewire/*.conf.d/`, `$XDG_CONFIG_HOME/wireplumber/*.conf.d/`). Enforce `.editorconfig` formatting (LF, UTF-8, `insert_final_newline = true`).
- **Init-System Agnostic:** Native `systemd` user service support alongside process supervision for OpenRC, runit, s6, or standalone foreground execution.

## 2. TECH STACK & ARCHITECTURE
- **Core / Daemon:** Rust (`pipewire-rs` FFI bindings for native SPA/PipeWire graph state, real-time monitoring, lock-free ringbuffer audio taps, self-healing engine).
- **CLI / TUI / Workshop / Web Backend:** Go (`cobra` CLI, `bubbletea`/`lipgloss` TUI, embedded HTTP/WebSocket server for WebUI) OR unified Rust (`clap` + `ratatui` + `axum`) to avoid IPC overhead.
- **Plugin / Workshop System:** Steam-Workshop-style modular manager (`pipefire plugin search|install|remove|update|toggle`) pulling verified `.so` modules, WirePlumber Lua scripts, DSP chains, and routing profiles from remote Git repositories.

## 3. BACKEND & PROTOCOL INTEGRATION
- **PipeWire Native IPC:** Connect via Unix sockets (`$PIPEWIRE_RUNTIME_DIR/pipewire-0`, `pipewire-0-manager`). Implement `libpipewire-module-protocol-native` tracking `Core`, `Registry`, `Node`, `Port`, `Link`, `Device`, `Client`, `Factory`, `Module`, and `Metadata` globals using `PW_KEY_OBJECT_SERIAL` for persistent object tracking across `ESTALE` events.
- **WirePlumber (0.5+) Session Engine:**
  - Interface with `WpObjectManager`, `WpLink`, `WpNode`, and `WpMetadata`.
  - Inject custom Lua hooks into `select-target` and `rescan-for-linking` events (ordered `before`/`after` stock hooks like `linking/find-defined-target`) to enforce deterministic routing and client access permissions.
- **Compatibility Bridges:** Auto-detect, configure, and monitor `pipewire-alsa` (hardware PCM), `pipewire-pulse` (`pulse.cmd` drop-ins for `module-null-sink`, `module-loopback`), `pipewire-jack` (`pw-jack` DAW graph), and `pw-v4l2` / `xdg-desktop-portal` video streams.

## 4. UNIFIED FEATURE MODULES (REPLACING FRAGMENTED TOOLS)
Consolidates `qpwgraph`, `Helvum`, `pwvucontrol`, `alsamixer`, `cava`, `Pulsemeeter`, `QjackCtl`, `pacat`, and `pw-top`:
1. **Omnipotent Graph & Matrix Router:** Many-to-many, one-to-many (splitters), and many-to-one (mixers) port linking regardless of sample rate/channel mismatches. One-command virtual sinks, null sinks, loopbacks (`libpipewire-module-loopback`), and combine-streams (`libpipewire-module-combine-stream`).
2. **DSP, FX & Network Audio:** Native `libpipewire-module-filter-chain`, `Parametric-Equalizer`, and `Echo Cancel` (LADSPA/LV2/SOF). Built-in management for RTP, ROC, VBAN, Snapcast, AirPlay (`RAOP`), and Netjack2 streams.
3. **Hardware, Bluetooth & Video Control:** Per-app/per-device volume, mute, channel mapping, ALSA profile switching, BlueZ5 profile toggling (A2DP vs. HSP/HFP), codec forcing (LDAC, aptX, AAC, SBC), configurable BT auto-switch delays (`linking/bluez-stream-removed`), and V4L2 camera routing.
4. **Real-Time Metering & Visualizer:** Lock-free ringbuffer tap bound to any monitor port for live peak/RMS dBFS meters and FFT spectrum analysis (`cava`-style).

## 5. SELF-HEALING & "IN-FLIGHT" RECOVERY ENGINE
- **Live Profiling (`libpipewire-module-profiler`):** Track XRUNs, quantum/sample-rate latency, and node CPU/DSP load in real time.
- **Zero-Downtime Hot-Reloads:** Reload WirePlumber scripts, re-trigger `rescan-for-linking` hooks, adjust `clock.force-rate` / `clock.force-quantum` via `pw-metadata`, or flush stale registry objects without dropping active audio streams.
- **Automated Diagnostics & Repair (`pipefire doctor [--fix]`):** Audit sockets, permissions, groups, ALSA/JACK conflicts, muted master channels, stuck BT profiles, and missing modules; apply atomic, snapshot-backed fixes automatically.

## 6. USER INTERFACES (PRIORITY ORDER)
1. **CLI (Rich, Color-Coded, `--json` Support):**
   - `pipefire status` | `pipefire top` | `pipefire doctor [--fix]`
   - `pipefire graph` | `pipefire link <src> <dst>` | `pipefire unlink <src> <dst>` | `pipefire create sink|loopback|filter <name>`
   - `pipefire device list` | `pipefire device profile <id> <profile>` | `pipefire bt codec <dev> <codec>`
   - `pipefire plugin <search|install|toggle|remove>` | `pipefire reload` | `pipefire restart [--clean]`
2. **TUI (Primary Interactive UI - `pipefire` / `pipefire tui`):**
   - *Pane 1 (Patchbay/Matrix):* Keyboard-driven ASCII/Unicode node/port wiring & matrix grid toggle.
   - *Pane 2 (Mixer & Profiles):* Live VU meters, per-stream gain sliders, hardware/BT profile selectors.
   - *Pane 3 (Visualizer):* Real-time FFT spectrum analyzer.
   - *Pane 4 (Inspector & Workshop):* Live event/log tailer (`Registry::Global`, `Node::Info`, profiler stats) + plugin switchboard.
3. **WebUI (Secondary UI):** Optional local web server mirroring TUI state and controls over WebSockets.

## 7. AGENT EXECUTION CONSTRAINTS
- **Non-Destructive:** Never modify `/etc/pipewire` or `/usr/share/wireplumber`; strictly write modular drop-ins to `$XDG_CONFIG_HOME/pipewire/` and `$XDG_CONFIG_HOME/wireplumber/`.
- **Atomic & Reversible:** Snapshot graph and config states before any mutation (`fix`, `link`, `reload`) for instant rollback.
- **No Init Lock-in:** Dynamically detect init system; never hardcode `systemctl` calls without a standalone process fallback.

## 8. IMPLEMENTATION PHASES
- **Phase 1 (Core & Diagnostics CLI):** Native `libpipewire` socket client, `PW_KEY_OBJECT_SERIAL` state tracker, graph tree printer, `status`, `top`, `doctor --fix`, and init-agnostic daemon supervision.
- **Phase 2 (Routing, Virtual Nodes & Workshop):** Dynamic `link`/`unlink`, virtual sink/loopback/filter-chain generators, WirePlumber Lua `select-target` hook injection, state snapshots, and Git-based plugin manager.
- **Phase 3 (Unified TUI):** Multi-pane TUI with interactive patchbay matrix, live VU meters, stream mixer, log inspector, and FFT spectrum visualizer.
- **Phase 4 (Pro-DSP, Network & WebUI):** Parametric EQ builder, LADSPA/LV2 templates, RTP/VBAN/AirPlay stream managers, and embedded WebSocket WebUI.

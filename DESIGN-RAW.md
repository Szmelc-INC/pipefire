# PipeFire
> TECH STACK: Go and/or Rust + anything else that's needed.
> KEY CONCEPT: Everything is modular & pretty much everything is a plugin of sorts that can be easily toggled, added, removed, fixed, and generally pulled on demand from the repo itself via built in function, so it is as easy to expand & evolve as possible, giving everyone the right to decide what they need, so it is like some sort of "steam workshop" for modularność, modowalność i dostępność wszystkiego.
> IMPORTANT TO NOTE: this project is being built and tested on Arch, but our goal is to make it a universal Linux/Unix package so it has to eventually work for all of them too.
> ANOTHER IMPORTANT NOTE: this has to do everything for you and do it flawlessly, even finds own bugs and fixes, ability to find & get what it needs on any case & situation.

### This is my FINAL SOLUTION TO THE AUDIO SINK/SERVER PROBLEMS ON LINUX...
> It uses primarly pipewire, wireplumber + all pipewire plugins like pipewire-alsa, pipewire-pulse, pipewire-jack and so on, as a backend and base.
> It has excellent CLI & TUI + even better error-handling and simple commands for self fixing, diagnosing, debugging, quickly restarting, refreshing etc "in flight" without a hussle!
> It flawlessly finds, understands and uses ALL inputs, outputs, sources, sinks, and EVERYTHING else, so much so you can literally route anything & everything hoever you want, multiple inputs, multiple outputs, super weird and needy? NO PROBLEM!
> It has everything like alsa-mixer, cava, pacat, jack_simple_client,  pwvucontrol, qpwgraph, Helvum, QjackCtl, Pulsemeeter, AudioRoute, FXRoute, Ardour AND EVERYTHING ELSE ANY SELF RESPECTING USER OR AUDIOPHILE WOULD EVER NEED, AND IT IS MADE IN SO FUCKING FLAWLESS WAY, IT'S UNHEARD OF IN THE MOST LEGENDARY WAY POSSIBLE!
> Everything from: Stream configuration, Bluetooth configuration, Video & camera configuration and so on is built in, and works flawlessly.
> Works with SystemD as daemon, BUT systemd is NOT mandatory, and it can just as well work without it, standalone, or in any other way!
> Built with most recent szmelc metodology for software engineering ~ ABSOLUTE AND TOTAL MODULARITY (it can work with everything, anything or pretty much nothing, and it will work at it's best in any way) + FULL CONFIGURABILITY (everything can and will be configurable) + EXCELLENT CLI/TUI (plenty of features (all of them), commands, and everything else! ESPECIALLY IN A NICE, EASILY READABLE, USABLE, AND UNDERSTANDABLE WAY! (colored, formated, rich & pretty outputs, logs and CLI commands & flags)
> First "interfacing" priority: CLI + TUI, because thanks to solid projects like ultimate-tui and so on. Second interfacing order is: proper WebUI for everything too)

# USEFULL TO KNOW:
- https://gitlab.freedesktop.org/pipewire/pipewire/-/wikis/FAQ
- https://docs.pipewire.org/page_modules.html
- https://docs.pipewire.org/page_pulse_modules.html
- https://docs.pipewire.org/page_programs.html
- https://docs.pipewire.org/page_design.html
- https://docs.pipewire.org/page_module_protocol_native.html
- https://docs.pipewire.org/page_native_protocol.html
- https://pipewire.pages.freedesktop.org/wireplumber/
- https://editorconfig.org/
- https://pipewire.pages.freedesktop.org/wireplumber/scripting/existing_scripts/linking.html
- https://pipewire.pages.freedesktop.org/wireplumber/scripting/existing_scripts/default_streams.html
- https://pipewire.pages.freedesktop.org/wireplumber/scripting/existing_scripts/device.html
- https://pipewire.pages.freedesktop.org/wireplumber/library/c_api.html
- https://pipewire.pages.freedesktop.org/wireplumber/policies/client_access.html
- https://pipewire.pages.freedesktop.org/wireplumber/index.html
- https://pipewire.org/
- https://docs.pipewire.org/
- https://docs.pipewire.org/page_api.html
- https://gitlab.freedesktop.org/pipewire/pipewire/-/wikis/home
- Reference documentation: https://docs.pipewire.org/
- Program manual pages: https://docs.pipewire.org/page_programs.html
- Configuration reference: https://docs.pipewire.org/page_config.html
- Pipewire module documentation: https://docs.pipewire.org/page_modules.html
- Pulseaudio module documentation: https://docs.pipewire.org/page_pulse_modules.html

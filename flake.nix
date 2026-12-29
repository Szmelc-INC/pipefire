{
  description = "PipeFire: control plane, router and self-healing wizard for PipeWire + WirePlumber (CLI + TUI)";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    flake-utils.url = "github:numtide/flake-utils";
  };

  outputs = { self, nixpkgs, flake-utils }:
    flake-utils.lib.eachDefaultSystem (system:
      let
        pkgs = import nixpkgs { inherit system; };
        version = "0.1.1";
        pipefire = pkgs.buildGoModule {
          pname = "pipefire";
          inherit version;
          src = self;
          # Dependencies are vendored in-repo (go mod vendor), so no
          # separate vendor hash is needed.
          vendorHash = null;
          env.CGO_ENABLED = 0;
          ldflags = [ "-s" "-w" "-X github.com/Szmelc-INC/pipefire/internal/cli.Version=${version}" ];
          nativeBuildInputs = [ pkgs.installShellFiles pkgs.makeWrapper ];
          postInstall = ''
            # PipeFire drives the stock PipeWire tools (pw-dump, pw-link, wpctl, ...).
            wrapProgram $out/bin/pipefire --suffix PATH : ${pkgs.lib.makeBinPath [ pkgs.pipewire pkgs.wireplumber ]}
            installShellCompletion --cmd pipefire \
              --bash ${self}/completions/pipefire.bash \
              --zsh ${self}/completions/_pipefire \
              --fish ${self}/completions/pipefire.fish
            install -Dm644 ${self}/LICENSE $out/share/licenses/pipefire/LICENSE
            install -Dm644 ${self}/README.md $out/share/doc/pipefire/README.md
            install -Dm644 ${self}/DESIGN.md $out/share/doc/pipefire/DESIGN.md
            install -Dm644 ${self}/packaging/desktop/szmelc-pipefire.desktop -t $out/share/applications
            install -Dm644 ${self}/packaging/desktop/pipefire.svg -t $out/share/icons/hicolor/scalable/apps
            for s in 256 128 64 32; do
              install -Dm644 ${self}/packaging/desktop/pipefire-$s.png $out/share/icons/hicolor/''${s}x$s/apps/pipefire.png
            done
          '';
          meta = with pkgs.lib; {
            description = "Control plane, router and self-healing wizard for PipeWire + WirePlumber";
            homepage = "https://github.com/Szmelc-INC/pipefire";
            license = licenses.mit;
            mainProgram = "pipefire";
            platforms = platforms.linux;
          };
        };
      in {
        packages.default = pipefire;
        packages.pipefire = pipefire;

        apps.default = {
          type = "app";
          program = "${pipefire}/bin/pipefire";
        };

        devShells.default = pkgs.mkShell {
          packages = with pkgs; [ go gopls gnumake pipewire wireplumber ];
        };
      });
}

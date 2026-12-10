package cli

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"time"

	"github.com/spf13/cobra"

	"github.com/sernik77/pipefire/internal/config"
	"github.com/sernik77/pipefire/internal/paths"
	"github.com/sernik77/pipefire/internal/pw"
	"github.com/sernik77/pipefire/internal/ui"
)

func (a *App) tuiCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "tui",
		Short: "Open the interactive terminal UI",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if a.RunTUI == nil {
				return fmt.Errorf("TUI not available in this build")
			}
			return a.RunTUI(a)
		},
	}
}

func (a *App) configCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "config",
		Short: "Show, locate or create the PipeFire config file",
	}
	path := &cobra.Command{
		Use: "path", Short: "Print the config file path", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if a.JSON {
				return a.emitJSON(map[string]any{"path": a.CfgPath, "exists": fileExists(a.CfgPath)})
			}
			a.printf("%s\n", a.CfgPath)
			return nil
		},
	}
	show := &cobra.Command{
		Use: "show", Short: "Print the effective configuration", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if _, _, err := config.Load(a.cfgFlag); err != nil {
				return err
			}
			if a.JSON {
				return a.emitJSON(a.Cfg)
			}
			s, err := config.Encode(a.Cfg)
			if err != nil {
				return err
			}
			a.printf("%s %s\n\n%s", ui.S.Muted.Render("#"), ui.S.Muted.Render(a.CfgPath), s)
			return nil
		},
	}
	var force bool
	initC := &cobra.Command{
		Use: "init", Short: "Write a commented default config file", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			p := a.CfgPath
			if fileExists(p) && !force {
				return &pw.Diagnosis{Summary: p + " already exists", Hint: "Use --force to overwrite it.", Fix: "pipefire config init --force"}
			}
			if err := paths.WriteFile(p, []byte(config.Template), 0o644); err != nil {
				return err
			}
			if a.JSON {
				return a.emitJSON(map[string]string{"path": p})
			}
			a.printf("%s wrote %s\n", ui.Glyph(ui.OK), p)
			return nil
		},
	}
	initC.Flags().BoolVar(&force, "force", false, "overwrite an existing file")
	c.AddCommand(path, show, initC)
	return c
}

func (a *App) versionCmd() *cobra.Command {
	return &cobra.Command{
		Use: "version", Short: "Print version information", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			info := map[string]string{"pipefire": Version, "go": runtime.Version(), "os": runtime.GOOS + "/" + runtime.GOARCH}
			ctx, cancel := context.WithTimeout(cmd.Context(), 3*time.Second)
			defer cancel()
			if g, err := a.B.Dump(ctx); err == nil {
				info["pipewire"] = g.Core.Version
			}
			if a.JSON {
				return a.emitJSON(info)
			}
			a.printf("pipefire %s (%s, %s)\n", Version, info["go"], info["os"])
			if v := info["pipewire"]; v != "" {
				a.printf("pipewire %s\n", v)
			}
			return nil
		},
	}
}

// Main is the process entry point used by cmd/pipefire.
func Main(runTUI func(*App) error) {
	os.Exit(Execute(&App{RunTUI: runTUI}, os.Args[1:]))
}

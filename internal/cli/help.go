package cli

import (
	"regexp"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/Szmelc-INC/pipefire/internal/ui"
)

var flagLine = regexp.MustCompile(`^(\s+)(\S.*?)(\s{2,})(.*)$`)

// templateFuncs registers cobra's global template functions exactly once;
// cobra keeps them in an unsynchronised package map.
var templateFuncs sync.Once

func installHelp(root *cobra.Command) {
	templateFuncs.Do(registerTemplateFuncs)
	root.SetUsageTemplate(usageTemplate)
	root.SetHelpTemplate(`{{with (or .Long .Short)}}{{. | trimTrailingWhitespaces}}

{{end}}{{if or .Runnable .HasSubCommands}}{{.UsageString}}{{end}}`)
}

func registerTemplateFuncs() {
	cobra.AddTemplateFunc("heading", func(s string) string { return ui.S.Title.Render(s) })
	cobra.AddTemplateFunc("cmd", func(s string) string { return ui.S.Accent.Render(s) })
	cobra.AddTemplateFunc("muted", func(s string) string { return ui.S.Muted.Render(s) })
	cobra.AddTemplateFunc("example", func(s string) string {
		var b strings.Builder
		for i, l := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
			if i > 0 {
				b.WriteByte('\n')
			}
			t := strings.TrimSpace(l)
			switch {
			case strings.HasPrefix(t, "#"):
				b.WriteString("  " + ui.S.Muted.Render(t))
			case t == "":
			default:
				b.WriteString("  " + ui.S.Silver.Render("$ ") + t)
			}
		}
		return b.String()
	})
	cobra.AddTemplateFunc("flags", func(s string) string {
		lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
		for i, l := range lines {
			if m := flagLine.FindStringSubmatch(l); m != nil {
				lines[i] = m[1] + ui.S.Accent.Render(m[2]) + m[3] + m[4]
			}
		}
		return strings.Join(lines, "\n")
	})
}

const usageTemplate = `{{heading "Usage"}}{{if .Runnable}}
  {{cmd .UseLine}}{{end}}{{if .HasAvailableSubCommands}}
  {{cmd (print .CommandPath " <command>")}}{{end}}{{if gt (len .Aliases) 0}}

{{heading "Aliases"}}
  {{.NameAndAliases}}{{end}}{{if .HasExample}}

{{heading "Examples"}}
{{example .Example}}{{end}}{{if .HasAvailableSubCommands}}{{$cmds := .Commands}}{{if eq (len .Groups) 0}}

{{heading "Commands"}}{{range $cmds}}{{if (or .IsAvailableCommand (eq .Name "help"))}}
  {{cmd (rpad .Name .NamePadding)}} {{.Short}}{{end}}{{end}}{{else}}{{range $group := .Groups}}

{{heading $group.Title}}{{range $cmds}}{{if (and (eq .GroupID $group.ID) (or .IsAvailableCommand (eq .Name "help")))}}
  {{cmd (rpad .Name .NamePadding)}} {{.Short}}{{end}}{{end}}{{end}}{{if not .AllChildCommandsHaveGroup}}

{{heading "Other"}}{{range $cmds}}{{if (and (eq .GroupID "") (or .IsAvailableCommand (eq .Name "help")))}}
  {{cmd (rpad .Name .NamePadding)}} {{.Short}}{{end}}{{end}}{{end}}{{end}}{{end}}{{if .HasAvailableLocalFlags}}

{{heading "Flags"}}
{{flags .LocalFlags.FlagUsages}}{{end}}{{if .HasAvailableInheritedFlags}}

{{heading "Global flags"}}
{{flags .InheritedFlags.FlagUsages}}{{end}}{{if .HasAvailableSubCommands}}

{{muted (print "Run '" .CommandPath " <command> --help' for details.")}}{{end}}
`

// Command pipefire is a control plane, router and self-healing doctor for the
// PipeWire + WirePlumber multimedia stack.
package main

import (
	"github.com/sernik77/pipefire/internal/cli"
	"github.com/sernik77/pipefire/internal/tui"
)

func main() {
	cli.Main(tui.Run, tui.Render)
}

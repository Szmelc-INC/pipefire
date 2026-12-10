// Command pipefire is a control plane, router and self-healing doctor for the
// PipeWire + WirePlumber multimedia stack.
package main

import (
	"github.com/Szmelc-INC/pipefire/internal/cli"
	"github.com/Szmelc-INC/pipefire/internal/tui"
)

func main() {
	cli.Main(tui.Run, tui.Render)
}

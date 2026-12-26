package native

import (
	"context"
	"testing"

	"github.com/Szmelc-INC/pipefire/internal/pw"
)

type ctxProbe struct {
	pw.Driver
	got context.Context
}

func (p *ctxProbe) Dump(ctx context.Context) (*pw.Graph, error) {
	p.got = ctx
	return &pw.Graph{}, nil
}

// Without a reachable daemon the fallback must receive a live context.
func TestFallbackKeepsContext(t *testing.T) {
	p := &ctxProbe{}
	d := &Driver{Fallback: p, Sockets: func() []string { return []string{t.TempDir() + "/none"} }}
	if _, err := d.Dump(context.Background()); err != nil {
		t.Fatal(err)
	}
	if p.got == nil || p.got.Err() != nil {
		t.Fatalf("fallback got context %v", p.got)
	}
}

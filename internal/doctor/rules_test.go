package doctor

import (
	"context"
	"strings"
	"testing"

	"github.com/Szmelc-INC/pipefire/internal/state"
	"github.com/Szmelc-INC/pipefire/internal/ui"
	"github.com/Szmelc-INC/pipefire/internal/wp"
)

func TestCheckRules(t *testing.T) {
	sink := "alsa_output.pci-0000_00_1f.3.analog-stereo"
	live := wp.Rule{Name: "web", Priority: 50, Match: map[string]string{"application.name": "Firefox"}, Target: sink}
	gone := wp.Rule{Name: "bt", Priority: 50, Match: map[string]string{"media.role": "Music"}, Target: "bluez_output.unplugged"}
	sync := []state.Action{{Desc: "install the routing hook script", Run: func(context.Context) error { return nil }}}

	cases := []struct {
		name    string
		ri      *RulesInfo
		levels  []ui.Level // one per emitted check, in order
		fixable bool       // first check
		detail  string     // substring of the first check
	}{
		{"not collected", nil, nil, false, ""},
		{"nothing installed", &RulesInfo{}, nil, false, ""},
		{"foreign hook", &RulesInfo{Rules: []wp.Rule{live}, HookInstalled: true, HookForeign: true},
			[]ui.Level{ui.Warn}, false, "not written by PipeFire"},
		{"hook without rules", &RulesInfo{HookInstalled: true, HookCurrent: true},
			[]ui.Level{ui.Info}, false, "no rules"},
		{"missing hook", &RulesInfo{Rules: []wp.Rule{live}, Sync: sync},
			[]ui.Level{ui.Warn}, true, "missing"},
		{"outdated hook", &RulesInfo{Rules: []wp.Rule{live}, HookInstalled: true, Sync: sync},
			[]ui.Level{ui.Warn}, true, "outdated"},
		{"unreadable file", &RulesInfo{Rules: []wp.Rule{live}, HookInstalled: true, HookCurrent: true, Unreadable: []string{"61-pipefire-rule-50-x.conf"}},
			[]ui.Level{ui.OK, ui.Warn}, false, "1 rule(s), hook current"},
		{"absent target", &RulesInfo{Rules: []wp.Rule{live, gone}, HookInstalled: true, HookCurrent: true},
			[]ui.Level{ui.OK, ui.Info}, false, "2 rule(s)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, _ := env(t)
			var restarted []string
			e.Restart = func(names ...string) []state.Action {
				restarted = append(restarted, names...)
				return []state.Action{{Desc: "restart " + strings.Join(names, ",")}}
			}
			e.Rules = c.ri
			got := checkRules(e)
			if len(got) != len(c.levels) {
				t.Fatalf("want %d checks, got %+v", len(c.levels), got)
			}
			for i, l := range c.levels {
				if got[i].Level != l {
					t.Errorf("check %d: level %v, want %v (%s)", i, got[i].Level, l, got[i].Detail)
				}
			}
			if len(got) == 0 {
				return
			}
			if got[0].Fixable() != c.fixable {
				t.Errorf("fixable = %v", got[0].Fixable())
			}
			if !strings.Contains(got[0].Detail, c.detail) {
				t.Errorf("detail %q lacks %q", got[0].Detail, c.detail)
			}
			if c.fixable {
				// The fix installs the hook, then restarts WirePlumber (only).
				if len(got[0].Fixes) != 2 || len(restarted) != 1 || restarted[0] != "wireplumber" {
					t.Errorf("fixes %v, restarted %v", got[0].Fixes, restarted)
				}
			}
			if c.name == "absent target" && !strings.Contains(got[1].Detail, "bt → bluez_output.unplugged") {
				t.Errorf("absent target not named: %s", got[1].Detail)
			}
		})
	}
}

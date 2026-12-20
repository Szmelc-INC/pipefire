package tui

import "testing"

func TestViewByNameKeepsOldDoctorName(t *testing.T) {
	for _, s := range []string{"wizard", "wiz", "doctor"} {
		if v, ok := viewByName(s); !ok || v != vDoctor {
			t.Errorf("viewByName(%q) = %v, %v", s, v, ok)
		}
	}
}

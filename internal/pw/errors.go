package pw

import (
	"context"
	"errors"
	"strings"
)

// Diagnosis is a human-readable explanation of an error with the command that
// most likely fixes it.
type Diagnosis struct {
	Summary string `json:"summary"`
	Hint    string `json:"hint,omitempty"`
	Fix     string `json:"fix,omitempty"`
	Raw     string `json:"raw,omitempty"`
}

func (d *Diagnosis) Error() string { return d.Summary }

// Translate turns a raw error from the stack into a Diagnosis. It never
// returns nil for a non-nil error: unknown errors keep their text as the
// summary.
func Translate(err error) *Diagnosis {
	if err == nil {
		return nil
	}
	var d *Diagnosis
	if errors.As(err, &d) {
		return d
	}
	raw := err.Error()
	low := strings.ToLower(raw)
	out := &Diagnosis{Summary: raw, Raw: raw}

	var nf *NotFoundError
	var amb *AmbiguousError
	switch {
	case errors.As(err, &nf):
		out.Summary = raw
		out.Hint = "List what exists and use an id, a #serial or an exact name."
		switch nf.Kind {
		case "device", "profile":
			out.Fix = "pipefire device list"
		default:
			out.Fix = "pipefire graph"
		}
	case errors.As(err, &amb):
		out.Summary = raw
		out.Hint = "Pick one candidate by its numeric id."
	case errors.Is(err, ErrToolMissing):
		tool := toolName(err)
		out.Summary = "Required program is not installed: " + tool
		out.Hint = "PipeFire drives the stock PipeWire tools. Install the package that ships " + tool + "."
		out.Fix = InstallHint(tool)
	case errors.Is(err, context.DeadlineExceeded):
		out.Summary = "The PipeWire stack did not answer in time"
		out.Hint = "The daemon may be hung or overloaded. Raise --timeout, or restart the stack."
		out.Fix = "pipefire restart"
	case containsAny(low, "host is down", "connection refused") ||
		(containsAny(low, "connect") && containsAny(low, "no such file", "failed", "can't")):
		out.Summary = "PipeWire daemon is not reachable"
		out.Hint = "No server answers on $XDG_RUNTIME_DIR/pipewire-0. The daemon is stopped or crashed."
		out.Fix = "pipefire restart"
	case containsAny(low, "stale file handle", "estale"):
		out.Summary = "The object disappeared while PipeFire was using it"
		out.Hint = "Its registry id is no longer valid (ESTALE). Ids are reused; re-read the graph and retry."
		out.Fix = "pipefire graph"
	case containsAny(low, "file exists", "eexist"):
		out.Summary = "That link already exists"
		out.Hint = "Nothing to do. Use `pipefire graph --links` to see current links."
	case containsAny(low, "permission denied", "eacces", "operation not permitted"):
		out.Summary = "Permission denied by PipeWire or the OS"
		out.Hint = "Check socket ownership and WirePlumber client access rules."
		out.Fix = "pipefire doctor"
	case containsAny(low, "invalid argument", "einval"):
		out.Summary = "PipeWire rejected the request as invalid"
		out.Hint = "Usually incompatible ports (wrong direction or media type) or a bad value."
		out.Fix = "pipefire graph --ports"
	case containsAny(low, "device or resource busy", "ebusy"):
		out.Summary = "The device is busy"
		out.Hint = "Another program (often a raw ALSA app or JACK) holds the device exclusively."
		out.Fix = "pipefire doctor"
	case containsAny(low, "no such device", "enodev"):
		out.Summary = "The device is gone"
		out.Hint = "It was unplugged or powered off, or its driver failed."
		out.Fix = "pipefire device list"
	}
	return out
}

func toolName(err error) string {
	var te *ToolError
	if errors.As(err, &te) {
		return te.Tool
	}
	return "unknown"
}

// InstallHint returns a package-manager command that installs tool, chosen by
// detected package manager. It never runs anything.
func InstallHint(tool string) string {
	pkg := map[string]map[string]string{
		"pacman": {"wpctl": "wireplumber", "pw-jack": "pipewire-jack", "*": "pipewire"},
		"apt":    {"wpctl": "wireplumber", "pw-jack": "pipewire-jack", "*": "pipewire-bin"},
		"dnf":    {"wpctl": "wireplumber", "pw-jack": "pipewire-jack-audio-connection-kit", "*": "pipewire-utils"},
		"zypper": {"wpctl": "wireplumber", "pw-jack": "pipewire-libjack-0_3", "*": "pipewire-tools"},
		"apk":    {"wpctl": "wireplumber", "pw-jack": "pipewire-jack", "*": "pipewire-tools"},
		"xbps":   {"wpctl": "wireplumber", "*": "pipewire"},
	}
	pm := DetectPackageManager()
	m, ok := pkg[pm]
	if !ok {
		return "install the PipeWire tools package that provides " + tool
	}
	p, ok := m[tool]
	if !ok {
		p = m["*"]
	}
	switch pm {
	case "pacman":
		return "pkexec pacman -S " + p
	case "apt":
		return "pkexec apt install " + p
	case "dnf":
		return "pkexec dnf install " + p
	case "zypper":
		return "pkexec zypper install " + p
	case "apk":
		return "pkexec apk add " + p
	case "xbps":
		return "pkexec xbps-install " + p
	}
	return ""
}

// lookPath is swapped in tests.
var lookPath = ExecRunner{}.Has

// DetectPackageManager returns the first known package manager on PATH.
func DetectPackageManager() string {
	for _, pm := range []struct{ bin, name string }{
		{"pacman", "pacman"}, {"apt-get", "apt"}, {"dnf", "dnf"},
		{"zypper", "zypper"}, {"apk", "apk"}, {"xbps-install", "xbps"},
	} {
		if lookPath(pm.bin) {
			return pm.name
		}
	}
	return ""
}

func containsAny(s string, subs ...string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

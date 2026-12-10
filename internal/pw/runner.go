// Package pw is PipeFire's adapter to the PipeWire / WirePlumber stack.
//
// The current adapter drives the stock command-line tools (pw-dump, pw-link,
// pw-metadata, pw-top, wpctl) through a Runner. Every external call goes
// through that interface, so tests swap in FakeRunner and never touch the live
// graph. A native protocol client can replace the adapter later behind the
// same Backend API.
package pw

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
)

// Runner executes external programs. Implementations must be safe for
// concurrent use.
type Runner interface {
	// Run executes name with args and returns stdout. A non-zero exit returns
	// a *ToolError that carries stderr.
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
	// Has reports whether the program is available on this system.
	Has(name string) bool
}

// ToolError is returned when an external program fails.
type ToolError struct {
	Tool   string
	Args   []string
	Stderr string
	Err    error
}

func (e *ToolError) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if msg == "" && e.Err != nil {
		msg = e.Err.Error()
	}
	return fmt.Sprintf("%s: %s", e.Tool, msg)
}

func (e *ToolError) Unwrap() error { return e.Err }

// ErrToolMissing is wrapped when a program is not installed.
var ErrToolMissing = errors.New("program not installed")

// ExecRunner runs real programs via os/exec.
type ExecRunner struct{}

// Run implements Runner.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return nil, &ToolError{Tool: name, Args: args, Err: fmt.Errorf("%w: %s", ErrToolMissing, name)}
	}
	cmd := exec.CommandContext(ctx, path, args...)
	if name == "git" {
		// Never block on a credential prompt: fail with git's own message.
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=true", "SSH_ASKPASS=true")
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return stdout.Bytes(), &ToolError{Tool: name, Args: args, Stderr: stderr.String(), Err: err}
	}
	return stdout.Bytes(), nil
}

// Has implements Runner.
func (ExecRunner) Has(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// FakeResponse is a canned result for FakeRunner.
type FakeResponse struct {
	Stdout string
	Stderr string
	Err    error
}

// FakeRunner is a Runner for tests. It returns canned responses keyed by the
// full command line ("pw-link -d 42") and records every call, so tests can
// assert which mutations would have run without touching a real graph.
type FakeRunner struct {
	mu        sync.Mutex
	Responses map[string]FakeResponse
	Missing   map[string]bool
	Calls     []string
}

// NewFakeRunner returns an empty FakeRunner.
func NewFakeRunner() *FakeRunner {
	return &FakeRunner{Responses: map[string]FakeResponse{}, Missing: map[string]bool{}}
}

// On registers a canned stdout for a command line.
func (f *FakeRunner) On(cmdline, stdout string) *FakeRunner {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Responses[cmdline] = FakeResponse{Stdout: stdout}
	return f
}

// Fail registers a failure (stderr + error) for a command line.
func (f *FakeRunner) Fail(cmdline, stderr string) *FakeRunner {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Responses[cmdline] = FakeResponse{Stderr: stderr, Err: errors.New("exit status 1")}
	return f
}

// Run implements Runner. Unknown command lines succeed with empty output.
func (f *FakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	line := strings.TrimSpace(name + " " + strings.Join(args, " "))
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, line)
	if f.Missing[name] {
		return nil, &ToolError{Tool: name, Args: args, Err: fmt.Errorf("%w: %s", ErrToolMissing, name)}
	}
	r, ok := f.Responses[line]
	if !ok {
		return nil, nil
	}
	if r.Err != nil {
		return []byte(r.Stdout), &ToolError{Tool: name, Args: args, Stderr: r.Stderr, Err: r.Err}
	}
	return []byte(r.Stdout), nil
}

// Has implements Runner.
func (f *FakeRunner) Has(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.Missing[name]
}

// CallsWithPrefix returns recorded calls starting with prefix.
func (f *FakeRunner) CallsWithPrefix(prefix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.Calls {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

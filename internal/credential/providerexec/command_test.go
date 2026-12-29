package providerexec

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
)

func TestCommandRequestDoesNotSignIn(t *testing.T) {
	runner := &fakeOnePasswordRunner{errs: []error{errors.New("not signed in")}}
	e := NewExecutor()
	e.Register1Password("op", OnePasswordProviderConfig{Runner: runner})
	_, err := e.HandleProviderRequest(context.Background(), ProviderRequest{Provider: "op", Action: "get", Ref: "op://vault/item/password", Username: "admin", NonInteractive: true})
	if err == nil || !strings.Contains(err.Error(), "authentication before") {
		t.Fatalf("err=%v", err)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("unexpected signin attempts: %v", runner.calls)
	}
}

func TestCommandProviderTerminalIsolation(t *testing.T) {
	if os.Getenv("NSSH_PROVIDER_TTY_HELPER") == "1" {
		runProviderTerminalHelper(t)
		return
	}

	dir := t.TempDir()
	logPath := filepath.Join(dir, "tty.log")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCommandProviderTerminalIsolation$")
	cmd.Env = append(os.Environ(), "NSSH_PROVIDER_TTY_HELPER=1", "NSSH_PROVIDER_TTY_LOG="+logPath, "NSSH_PROVIDER_TTY_DIR="+dir)
	terminal, err := pty.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	readDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(&output, terminal)
		close(readDone)
	}()
	err = cmd.Wait()
	_ = terminal.Close()
	<-readDone
	if err != nil {
		t.Fatalf("helper: %v\n%s", err, output.String())
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Fields(string(data)), []string{"tty", "no-tty", "tty", "tty", "no-tty", "tty"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("terminal access = %q, want %q", got, want)
	}
}

func runProviderTerminalHelper(t *testing.T) {
	t.Helper()
	dir := os.Getenv("NSSH_PROVIDER_TTY_DIR")
	logPath := os.Getenv("NSSH_PROVIDER_TTY_LOG")
	if dir == "" || logPath == "" {
		t.Fatal("missing provider PTY helper environment")
	}
	const body = `#!/bin/sh
if ( : < /dev/tty ) 2>/dev/null; then
  echo tty >> "$NSSH_PROVIDER_TTY_LOG"
else
  echo no-tty >> "$NSSH_PROVIDER_TTY_LOG"
fi
echo dummy-warning >&2
if [ "$1" = read ]; then echo value; else echo '{"secret":"value"}'; fi
`
	t.Setenv("PATH", dir)
	executor := NewExecutor()
	executor.RegisterSOPSAge("sops", SOPSAgeProviderConfig{File: "fixture.sops"})
	executor.Register1Password("op", OnePasswordProviderConfig{})
	for provider, ref := range map[string]string{"sops": "secret", "op": "op://vault/item/password"} {
		if err := os.WriteFile(filepath.Join(dir, provider), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
		for _, action := range []string{"get", "get_noninteractive", "get"} {
			response, err := executor.HandleProviderRequest(t.Context(), ProviderRequest{Provider: provider, Action: action, Ref: ref})
			if err != nil || !response.Found || string(response.Secret) != "value" {
				t.Fatalf("%s %s returned an unexpected result: %v", provider, action, err)
			}
		}
	}
}

func TestAutomaticProviderDeadlineWithInheritedPipes(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	e := NewExecutor()
	e.Register1Password("op", OnePasswordProviderConfig{})
	e.RegisterSOPSAge("sops", SOPSAgeProviderConfig{File: "fixture.sops"})
	for _, name := range []string{"op", "sops"} {
		t.Run(name, func(t *testing.T) {
			// A child retaining the output pipes must not hold up cancellation.
			if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n/bin/sleep 3 &\nwait\n"), 0700); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			_, err := e.HandleProviderRequest(ctx, ProviderRequest{Provider: name, Action: "get_noninteractive", Ref: "fixture"})
			if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
				t.Fatalf("deadline after %v: %v", time.Since(start), err)
			}
		})
	}
}

func TestOnePasswordPrivateDiagnostics(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	e := NewExecutor()
	e.Register1Password("op", OnePasswordProviderConfig{Account: "dummy-account", Vault: "dummy-vault"})
	request := ProviderRequest{Provider: "op", Action: "get_noninteractive", Ref: "dummy-item"}
	_, err := e.HandleProviderRequest(t.Context(), request)
	if !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("missing CLI: %v", err)
	}
	for _, tc := range []struct{ name, body, want string }{
		{"exit", "echo dummy-output; echo dummy-diagnostic >&2; exit 7", "exit status 7"},
		{"authentication", "echo 'not signed in dummy-diagnostic' >&2; exit 7", "requires authentication"},
		{"invalid JSON", "echo dummy-output", "invalid 1Password item JSON"},
		{"absent", "echo 'dummy-item is not an item' >&2; exit 7", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(dir, "op"), []byte("#!/bin/sh\n"+tc.body+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			resp, err := e.HandleProviderRequest(t.Context(), request)
			if tc.want == "" {
				if err != nil || resp.Found {
					t.Fatal("missing item was not recognized")
				}
				return
			}
			if err == nil || strings.Contains(err.Error(), "dummy-") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("unexpected diagnostic: %v", err)
			}
			var exitErr *exec.ExitError
			if tc.name != "invalid JSON" && (!errors.As(err, &exitErr) || exitErr.ExitCode() != 7 || len(exitErr.Stderr) != 0) {
				t.Fatal("expected a typed exit error without private output")
			}
		})
	}
}

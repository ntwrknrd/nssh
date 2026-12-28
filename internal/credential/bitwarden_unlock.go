package credential

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/ntwrknrd/nssh/internal/credential/providerexec"
	"github.com/ntwrknrd/nssh/internal/secret"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

const bitwardenUnlockAttempts = 3

// ErrUnlockRequired reports a lookup that would need an interactive unlock.
var ErrUnlockRequired = errors.New("bitwarden requires authentication before starting nssh repl")

// ErrUnlockCanceled reports that the operator interrupted a provider unlock.
var ErrUnlockCanceled = errors.New("bitwarden unlock canceled")

var unlockBitwardenProvider = runBitwardenUnlock

// UnlockRequired reports whether a provider needs an interactive unlock before
// it can answer lookups. It reads no credential.
func UnlockRequired(provider Provider) (bool, error) {
	p, ok := provider.(*bitwardenProvider)
	if !ok || p.session != "" {
		return false, nil
	}
	// The session check precedes the item check, so an empty ref only probes.
	_, err := p.providerTransport().ProviderRequest(providerexec.ProviderRequest{Provider: p.name, Action: "get"})
	if isBitwardenAuthRequired(err) {
		return true, nil
	}
	return false, err
}

// Unlock prompts for a provider session. The provider CLI reads the terminal,
// so the caller must not start ssh or read stdin until Unlock returns.
func Unlock(provider Provider) error {
	p, ok := provider.(*bitwardenProvider)
	if !ok {
		return nil
	}
	_, err := p.unlock()
	return err
}

// unlock retains the session in the agent when the provider keeps it warm, and
// otherwise only in this provider instance.
func (p *bitwardenProvider) unlock() (string, error) {
	session, err := unlockBitwardenProvider()
	if err != nil {
		return "", err
	}
	if !p.warmSession {
		p.session = session
		return session, nil
	}
	_, err = p.providerTransport().ProviderRequest(providerexec.ProviderRequest{
		Provider: p.name,
		Action:   "auth",
		Session:  session,
	})
	return session, err
}

// runBitwardenUnlock lets bw own the master password prompt, so the password
// never enters nssh, argv, or the environment.
func runBitwardenUnlock() (session string, err error) {
	restoreInterrupts := secret.SuspendInterrupts()
	defer restoreInterrupts()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	// bw hides input only while its prompt is open. Keep echo off from before it
	// starts until after it exits, including between attempts.
	restoreTerminal, err := disableTerminalEcho(int(os.Stdin.Fd()))
	if err != nil {
		return "", fmt.Errorf("hide bitwarden unlock input: %w", err)
	}
	defer restoreTerminal()

	for attempt := 1; ; attempt++ {
		cmd := bitwardenCommand(ctx, "unlock", "--raw")
		cmd.Stdin = os.Stdin
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		session := strings.TrimSpace(string(out))
		switch {
		case ctx.Err() != nil, interrupted(err):
			return "", ErrUnlockCanceled
		case err == nil && session == "":
			// bw exits 0 without a session when Ctrl-C closes its prompt.
			return "", ErrUnlockCanceled
		case err == nil:
			return session, nil
		case attempt == bitwardenUnlockAttempts:
			return "", fmt.Errorf("bw unlock --raw: %w", err)
		}
		locked, statusErr := bitwardenVaultLocked(ctx)
		if ctx.Err() != nil || interrupted(statusErr) {
			return "", ErrUnlockCanceled
		}
		if !locked {
			return "", fmt.Errorf("bw unlock --raw: %w", err)
		}
	}
}

func bitwardenCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "bw", args...)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

// bitwardenVaultLocked separates a wrong password, which is worth another
// attempt, from failures such as a signed-out account.
func bitwardenVaultLocked(ctx context.Context) (bool, error) {
	out, err := bitwardenCommand(ctx, "status").Output()
	var status struct {
		Status string `json:"status"`
	}
	return err == nil && json.Unmarshal(out, &status) == nil && status.Status == "locked", err
}

func interrupted(err error) bool {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return false
	}
	status, ok := exitErr.Sys().(syscall.WaitStatus)
	return exitErr.ExitCode() == 130 || (ok && status.Signaled() && status.Signal() == syscall.SIGINT)
}

// disableTerminalEcho returns a function that restores the original modes and
// discards unread input, so leftover keystrokes cannot reach a later reader.
func disableTerminalEcho(fd int) (func(), error) {
	if !term.IsTerminal(fd) {
		return func() {}, nil
	}
	original, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		return nil, err
	}
	hidden := *original
	hidden.Lflag &^= unix.ECHO | unix.ECHONL
	if err := unix.IoctlSetTermios(fd, ioctlSetTermios, &hidden); err != nil {
		return nil, err
	}
	return func() { _ = unix.IoctlSetTermios(fd, ioctlSetTermiosFlush, original) }, nil
}

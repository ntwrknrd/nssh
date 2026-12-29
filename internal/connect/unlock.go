package connect

import (
	"context"
	"errors"
	"log/slog"
	"os"

	"github.com/ntwrknrd/nssh/internal/config"
	"github.com/ntwrknrd/nssh/internal/credential"
	"github.com/ntwrknrd/nssh/internal/exit"
	"github.com/ntwrknrd/nssh/internal/ui"
	"golang.org/x/term"
)

// unlockCredentials opens locked provider sessions for an interactive
// connection. It must finish before ssh starts: from then on nssh relays stdin
// to the ssh PTY, which would echo and forward part of a typed master password.
func unlockCredentials(ctx context.Context, resolved *ResolvedHost, sshArgs []string, cfg *config.Config, opts Options) error {
	// Only the outer process knows whether the original invocation had a
	// terminal. A recorder-created PTY must never enable a vault prompt.
	if os.Getenv("NSSH_RECORDING_INNER") == "1" {
		return nil
	}
	terminal := term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stderr.Fd()))
	if resolved.registry == nil || !manualFallbackAllowed("", terminal, sshArgs, resolved.SSH) {
		return nil
	}
	for _, name := range passwordProviders(resolved) {
		provider := resolved.registry.Provider(name)
		required, err := credential.UnlockRequired(provider)
		if err != nil {
			slog.Debug("credential session check failed", "provider", name, "err", err)
			continue
		}
		if !required {
			continue
		}
		if muxHot, _ := checkMuxSessionFunc(ctx, muxCheckRequest(resolved, sshArgs, cfg, opts)); muxHot {
			return nil
		}
		if err := credential.Unlock(provider); err != nil {
			if errors.Is(err, credential.ErrUnlockCanceled) {
				destroyImmediateResolvedPasswords(resolved)
				return &exit.ExitError{Code: 130, Message: err.Error(), Cause: err}
			}
			// The later lookup fails and follows the configured auth fallback.
			ui.Warning("unlock %s: %s", name, err)
			continue
		}
		resolved.unlocked = true
	}
	if resolved.unlocked {
		return resolved.refreshCredentials(resolved.registry)
	}
	return nil
}

// passwordProviders lists the providers that can supply an automatic password.
func passwordProviders(resolved *ResolvedHost) []string {
	var names []string
	add := func(authMode string, credential *ResolvedCredential) {
		if authMode != config.AuthModeKey && credential != nil && credential.Provider != "" {
			names = append(names, credential.Provider)
		}
	}
	if !hasUnmanagedProxyTransport(resolved) {
		add(resolved.AuthMode, resolved.Credential)
	}
	if resolved.Proxy != nil && manualFallbackAllowed("", true, nil, resolved.Proxy.ssh) {
		add(resolved.Proxy.AuthMode, resolved.Proxy.Credential)
	}
	return names
}

// refreshCredentials resolves again through a registry that has open sessions.
func (r *ResolvedHost) refreshCredentials(registry providerRegistry) error {
	if r.resolveWith == nil {
		return nil
	}
	next, err := r.resolveWith(registry)
	if err != nil {
		return err
	}
	destroyImmediateResolvedPasswords(r)
	next.registry, next.resolveWith, next.unlocked = registry, r.resolveWith, true
	*r = *next
	return nil
}

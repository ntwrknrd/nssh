//go:build unix

package connect

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/ntwrknrd/nssh/internal/config"
	"github.com/ntwrknrd/nssh/internal/exit"
	"github.com/ntwrknrd/nssh/internal/recording"
	"github.com/ntwrknrd/nssh/internal/secret"
	"github.com/ntwrknrd/nssh/internal/ssh/askpass"
	"github.com/ntwrknrd/nssh/internal/ui"
)

// maybeWrapWithRecording checks if recording is enabled and wraps the connection.
// Returns true if recording was started (caller should exit), false to continue normally.
func maybeWrapWithRecording(ctx context.Context, resolved *ResolvedHost, hostname string, args []string, opts Options) (bool, error) {
	// Check if we're already inside a recording
	if os.Getenv("NSSH_RECORDING_INNER") == "1" {
		return false, nil
	}

	settings := recording.LoadRecordingSettings()
	plan, err := recording.BuildRecordingPlan(hostname, settings)
	if err != nil {
		return false, err
	}

	if !plan.Enabled {
		if plan.Warn {
			ui.Warning("Recording skipped: %s", plan.Reason)
		} else {
			slog.Debug("recording disabled", "reason", plan.Reason)
		}
		return false, nil
	}

	defer destroyImmediateResolvedPasswords(resolved)

	// Acquire session lock
	lock, err := recording.AcquireSessionLock(plan.LockDirectory)
	if err != nil {
		return false, fmt.Errorf("failed to acquire session lock: %w", err)
	}
	defer lock.Release()

	// Get current executable
	exe, err := os.Executable()
	if err != nil {
		exe = "nssh"
	}

	innerCmd := recordingInnerCommand(exe, hostname, args, opts)

	// Build asciinema command
	asciinemaCmd := recording.BuildAsciinemaCommand(plan, innerCmd)

	// Execute with NSSH_RECORDING_INNER set
	cmd := exec.Command(asciinemaCmd[0], asciinemaCmd[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = append(os.Environ(), "NSSH_RECORDING_INNER=1")

	// A cold session belongs to this process. Serve only the selected device
	// password over a separate authenticated askpass socket for each role.
	if resolved.unlocked {
		var workers sync.WaitGroup
		defer workers.Wait()
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		resolvers := interactiveAskpassResolvers(resolved, nil, nil)
		if err := serveRecordingPassword(ctx, &workers, cmd, resolved.Config, recordTarget, resolved.Canonical, resolved.Credential, resolvers.target); err != nil {
			return false, err
		}
		if proxy := resolved.Proxy; proxy != nil {
			if err := serveRecordingPassword(ctx, &workers, cmd, resolved.Config, recordProxy, proxy.Canonical, proxy.Credential, resolvers.proxy); err != nil {
				return false, err
			}
		}
	}
	startedAt := time.Now()
	err = cmd.Run()
	finishedAt := time.Now()

	// Determine exit code
	exitCode := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		}
	}

	// Write index file with session metadata for fast duration lookups
	if plan.CastPath != "" {
		sessionLabel := recording.ExtractSessionLabel(plan.CastPath)
		if indexErr := recording.WriteIndex(plan.CastPath, hostname, startedAt, finishedAt, exitCode, "", args, sessionLabel); indexErr != nil {
			slog.Debug("failed to write recording index", "err", indexErr)
		}
	}

	// Export to text if enabled (do this before handling exit errors)
	if settings.AutoExportTxt && plan.CastPath != "" {
		if exportErr := recording.ExportToText(plan.CastPath); exportErr != nil {
			slog.Debug("failed to export recording to text", "err", exportErr)
		}
	}

	if err != nil {
		if exitCode != 0 {
			return true, &exit.ExitError{Code: exitCode, Cause: err}
		}
		return true, err
	}

	return true, nil
}

func recordingInnerCommand(exe, hostname string, args []string, opts Options) []string {
	innerCmd := []string{exe}
	if opts.Verbosity > 0 {
		innerCmd = append(innerCmd, "-"+strings.Repeat("v", opts.Verbosity))
	}
	innerCmd = append(innerCmd, hostname)
	innerCmd = append(innerCmd, args...)
	return innerCmd
}

const (
	recordTarget = "NSSH_RECORD_TARGET"
	recordProxy  = "NSSH_RECORD_PROXY"
)

// This descriptor carries no password or vault session.
type recordingPassword struct {
	Host, Provider, Ref, Username, Socket, Nonce string
}

func serveRecordingPassword(ctx context.Context, workers *sync.WaitGroup, cmd *exec.Cmd, cfg *config.Config, key, host string, cred *ResolvedCredential, resolve func(context.Context) (*secret.Secret, error)) error {
	if cred == nil || resolve == nil {
		return nil
	}
	provider := cfg.Credential.Provider[cred.Provider]
	if provider.Type != config.CredentialProviderBitwarden || provider.WarmSession {
		return nil
	}
	var password *secret.Secret
	server, err := askpass.NewServerWithResolver(func(ctx context.Context) (*secret.Secret, error) {
		var err error
		password, err = resolve(ctx)
		return password, err
	})
	if err != nil {
		return err
	}
	info, _ := json.Marshal(recordingPassword{
		Host: host, Provider: cred.Provider, Ref: cred.Ref, Username: cred.Username,
		Socket: server.SocketPath(), Nonce: server.Nonce(),
	})
	cmd.Env = append(cmd.Env, key+"="+string(info))
	workers.Go(func() {
		defer func() { _ = server.Close() }()
		_ = server.ServeOnce(ctx)
		if password != nil && password != cred.Password {
			password.Destroy()
		}
	})
	return nil
}

func recordedCredential(key, host, user string, auth config.InventoryAuthResolution) *ResolvedCredential {
	if os.Getenv("NSSH_RECORDING_INNER") != "1" || auth.Disabled {
		return nil
	}
	var info recordingPassword
	descriptor := os.Getenv(key)
	if descriptor == "" {
		return nil
	}
	_ = os.Unsetenv(key)
	if json.Unmarshal([]byte(descriptor), &info) != nil || info.Host != host ||
		info.Provider != auth.CredentialProvider || info.Ref != auth.PasswordRef || info.Ref == "" ||
		(user != "" && user != info.Username) || (auth.Username != "" && auth.Username != info.Username) {
		return nil
	}
	return &ResolvedCredential{Provider: info.Provider, Ref: info.Ref, Username: info.Username, PasswordResolver: func(ctx context.Context) (*secret.Secret, error) {
		data, err := askpass.RequestPassword(ctx, info.Socket, info.Nonce)
		if err != nil {
			return nil, fmt.Errorf("recorded connection credential unavailable")
		}
		return secret.NewFromBytes(data), nil
	}}
}

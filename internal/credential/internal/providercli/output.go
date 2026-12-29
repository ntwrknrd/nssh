// Package providercli separates private provider diagnostics from successful data.
package providercli

import (
	"bytes"
	"context"
	"os/exec"
	"syscall"
	"time"
)

// Output returns stdout on success. On failure both streams are private input
// for provider-specific error classification and must never be printed.
func Output(ctx context.Context, cmd *exec.Cmd, automatic bool) ([]byte, error) {
	if automatic {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		// An identity helper can inherit pipes and outlive the provider.
		cmd.WaitDelay = 250 * time.Millisecond
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr // Keep private output out of exec.ExitError.Stderr.
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return append(append(out, '\n'), stderr.Bytes()...), err
	}
	return out, nil
}

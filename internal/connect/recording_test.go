//go:build unix

package connect

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ntwrknrd/nssh/internal/config"
	"github.com/ntwrknrd/nssh/internal/secret"
)

func TestRecordingWrapperSkipsInsideRecording(t *testing.T) {
	t.Setenv("NSSH_RECORDING_INNER", "1")

	got, err := maybeWrapWithRecording(t.Context(), &ResolvedHost{}, "edge01", []string{"--", "show version"}, Options{})
	if err != nil {
		t.Fatalf("maybeWrapWithRecording() error = %v", err)
	}
	if got {
		t.Fatal("maybeWrapWithRecording() = true, want false inside recording")
	}
}

func TestRecordingWrapperContinuesWhenDisabled(t *testing.T) {
	t.Setenv("NSSH_RECORD", "0")

	got, err := maybeWrapWithRecording(t.Context(), &ResolvedHost{}, "edge01", nil, Options{})
	if err != nil {
		t.Fatalf("maybeWrapWithRecording() error = %v", err)
	}
	if got {
		t.Fatal("maybeWrapWithRecording() = true, want false when disabled")
	}
}

func TestRecordingInnerCommandPreservesNSSHVerbosity(t *testing.T) {
	got := recordingInnerCommand("/bin/nssh", "edge01", []string{"-o", "BatchMode=yes"}, Options{Verbosity: 2})
	want := []string{"/bin/nssh", "-vv", "edge01", "-o", "BatchMode=yes"}
	if !slices.Equal(got, want) {
		t.Fatalf("recordingInnerCommand() = %#v, want %#v", got, want)
	}
}

func TestRecordingPasswordIsRoleBoundAndSingleUse(t *testing.T) {
	t.Setenv("NSSH_RECORDING_INNER", "1")
	t.Setenv(recordProxy, "")
	cfg := config.DefaultConfig()
	cfg.Credential.Provider = map[string]config.CredentialProviderConfig{"bw": {Type: config.CredentialProviderBitwarden}}
	auth := config.InventoryAuthResolution{CredentialProvider: "bw", PasswordRef: "item"}
	cred := &ResolvedCredential{Username: "operator", Provider: "bw", Ref: "item"}
	var cmd exec.Cmd
	var workers sync.WaitGroup
	ctx, cancel := context.WithCancel(t.Context())
	defer workers.Wait()
	defer cancel()
	resolve := func(context.Context) (*secret.Secret, error) { return secret.NewFromString("dummy-password"), nil }
	if err := serveRecordingPassword(ctx, &workers, &cmd, cfg, recordTarget, "host", cred, resolve); err != nil {
		t.Fatal(err)
	}
	_, descriptor, ok := strings.Cut(cmd.Env[0], "=")
	if !ok || strings.Contains(descriptor, "dummy-password") {
		t.Fatal("unsafe descriptor")
	}
	t.Setenv(recordTarget, descriptor)
	if recordedCredential(recordProxy, "host", "operator", auth) != nil {
		t.Fatal("proxy accepted target channel")
	}
	for _, tc := range []struct{ host, user string }{{"other", "operator"}, {"host", "other"}} {
		t.Setenv(recordTarget, descriptor)
		if recordedCredential(recordTarget, tc.host, tc.user, auth) != nil {
			t.Fatal("accepted mismatched identity")
		}
	}
	t.Setenv(recordTarget, descriptor)
	resolved := recordedCredential(recordTarget, "host", "operator", auth)
	if resolved == nil || os.Getenv(recordTarget) != "" {
		t.Fatal("channel was not consumed")
	}
	password, err := resolved.PasswordResolver(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer password.Destroy()
	if err := password.Use(func(data []byte) error {
		if string(data) != "dummy-password" {
			t.Error("wrong password")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	workers.Wait()
	if _, err := resolved.PasswordResolver(ctx); err == nil {
		t.Fatal("channel was reusable")
	}
}

package credential

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ntwrknrd/nssh/internal/config"
	"github.com/ntwrknrd/nssh/internal/credential/providerexec"
)

func TestBitwardenUnlockAttempts(t *testing.T) {
	for _, tc := range []struct {
		name, unlock, status string
		attempts             int
		session              string
		canceled             bool
	}{
		{name: "session", unlock: "printf dummy-session", attempts: 1, session: "dummy-session"},
		{name: "wrong password is bounded", unlock: "exit 1", status: "locked", attempts: 3},
		{name: "signed out does not repeat", unlock: "exit 1", status: "unauthenticated", attempts: 1},
		{name: "closed prompt", unlock: "exit 0", attempts: 1, canceled: true},
		{name: "interrupted process", unlock: "kill -INT $$", attempts: 1, canceled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			script := "#!/bin/sh\nif [ \"$1\" = status ]; then printf '{\"status\":\"" + tc.status + "\"}'; exit 0; fi\n" +
				"echo unlock >> \"" + dir + "/log\"\n" + tc.unlock + "\n"
			if err := os.WriteFile(filepath.Join(dir, "bw"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+":/usr/bin:/bin")
			session, err := runBitwardenUnlock()
			if session != tc.session || (err == nil) != (tc.session != "") || errors.Is(err, ErrUnlockCanceled) != tc.canceled {
				t.Errorf("session=%q err=%v", session, err)
			}
			log, _ := os.ReadFile(filepath.Join(dir, "log"))
			if got := strings.Count(string(log), "unlock"); got != tc.attempts {
				t.Errorf("attempts=%d want %d", got, tc.attempts)
			}
		})
	}
}

type recordingTransport struct {
	requests []providerexec.ProviderRequest
}

func (r *recordingTransport) ProviderRequest(req providerexec.ProviderRequest) (*providerexec.ProviderResponse, error) {
	r.requests = append(r.requests, req)
	if req.Action != "auth" && req.Session == "" {
		return nil, errors.New(providerexec.ErrBitwardenNotAuthenticated)
	}
	return &providerexec.ProviderResponse{Found: true, Username: "operator", Secret: []byte("dummy")}, nil
}

func TestUnlockKeepsRequestScopedSessionForContextLookups(t *testing.T) {
	previous := unlockBitwardenProvider
	defer func() { unlockBitwardenProvider = previous }()
	unlockBitwardenProvider = func() (string, error) { return "dummy-session", nil }

	transport := &recordingTransport{}
	provider := &bitwardenProvider{name: "bw-lab", transport: transport}
	ref := config.CredentialRefConfig{Ref: "lab-item"}
	if _, err := GetRefContext(t.Context(), provider, ref); !errors.Is(err, ErrUnlockRequired) {
		t.Fatalf("locked lookup err=%v", err)
	}
	if required, err := UnlockRequired(provider); err != nil || !required {
		t.Fatalf("required=%t err=%v", required, err)
	}
	if err := Unlock(provider); err != nil {
		t.Fatal(err)
	}
	if required, err := UnlockRequired(provider); err != nil || required {
		t.Fatalf("after unlock required=%t err=%v", required, err)
	}
	if record, err := GetRefContext(t.Context(), provider, ref); err != nil || record == nil {
		t.Fatalf("record=%v err=%v", record, err)
	}
	for _, req := range transport.requests {
		if req.Action == "auth" {
			t.Fatal("request-scoped session was sent to the agent")
		}
	}
}

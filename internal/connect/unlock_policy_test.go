package connect

import (
	"slices"
	"testing"

	"github.com/ntwrknrd/nssh/internal/config"
)

func TestPasswordProvidersProxyBatchMode(t *testing.T) {
	batch := true
	host := &ResolvedHost{
		Credential: &ResolvedCredential{Provider: "target"},
		Proxy: &ResolvedProxy{
			ssh:        config.SSHHostConfig{Options: config.SSHOptions{"BatchMode": {Bool: &batch}}},
			Credential: &ResolvedCredential{Provider: "jump"},
		},
	}
	if got := passwordProviders(host); !slices.Equal(got, []string{"target"}) {
		t.Fatalf("prompt providers = %v", got)
	}
	batch = false
	if got := passwordProviders(host); !slices.Equal(got, []string{"target", "jump"}) {
		t.Fatalf("prompt providers = %v", got)
	}
}

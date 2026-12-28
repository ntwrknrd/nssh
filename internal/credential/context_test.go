package credential

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ntwrknrd/nssh/internal/config"
	"github.com/ntwrknrd/nssh/internal/credential/providerexec"
)

type canceledLookupExecutor struct{ request providerexec.ProviderRequest }

func (e *canceledLookupExecutor) HandleProviderRequest(ctx context.Context, req providerexec.ProviderRequest) (providerexec.ProviderResponse, error) {
	e.request = req
	<-ctx.Done()
	return providerexec.ProviderResponse{}, ctx.Err()
}

func TestContextLookupRebindsCommandTransportWithoutMutatingProvider(t *testing.T) {
	for _, name := range []string{"op", "sops", "bw"} {
		t.Run(name, func(t *testing.T) {
			executor := &canceledLookupExecutor{}
			// Also cover providers already bound to a REPL command context.
			base := commandTransport(context.Background(), directProviderTransport{executor: executor, timeout: time.Second})
			op := &onePasswordProvider{name: name, transport: base}
			sops := &sopsAgeProvider{name: name, transport: base}
			bw := &bitwardenProvider{name: name, transport: base}
			provider := map[string]Provider{"op": op, "sops": sops, "bw": bw}[name]
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			_, err := GetRefContext(ctx, provider, config.CredentialRefConfig{Ref: "test.password"})
			if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() == nil {
				t.Fatalf("err=%v", err)
			}
			if op.transport != base || sops.transport != base || bw.transport != base || bw.noUnlock {
				t.Fatal("mutated shared provider")
			}
			if !executor.request.NonInteractive || executor.request.Action != "get_noninteractive" {
				t.Fatal("automatic lookup could open sign-in prompt")
			}
		})
	}
}

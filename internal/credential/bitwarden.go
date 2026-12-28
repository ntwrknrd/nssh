package credential

import (
	"strings"

	"github.com/ntwrknrd/nssh/internal/config"
	"github.com/ntwrknrd/nssh/internal/credential/providerexec"
	"github.com/ntwrknrd/nssh/internal/secret"
)

type bitwardenProvider struct {
	name        string
	hostRefs    map[string]config.CredentialRefConfig
	groupRefs   map[string]config.CredentialRefConfig
	warmSession bool
	noUnlock    bool
	session     string // request-scoped; warm sessions live in the agent
	transport   providerTransport
}

func newBitwardenProviderNamed(name string, cfg config.CredentialProviderConfig) Provider {
	return &bitwardenProvider{
		name:        name,
		hostRefs:    map[string]config.CredentialRefConfig{},
		groupRefs:   map[string]config.CredentialRefConfig{},
		warmSession: cfg.WarmSession,
		transport:   agentProviderTransport{autoStart: true},
	}
}

func (p *bitwardenProvider) GetHost(host string) (*Record, error) {
	if ref := p.refForScope(scopeHost, host); ref.Ref != "" {
		return p.transportGet(scopeHost, host, ref)
	}
	return nil, nil
}

func (p *bitwardenProvider) GetGroup(group string) (*Record, error) {
	if ref := p.refForScope(scopeGroup, group); ref.Ref != "" {
		return p.transportGet(scopeGroup, group, ref)
	}
	return nil, nil
}

func (p *bitwardenProvider) GetRef(ref config.CredentialRefConfig) (*Record, error) {
	return p.transportGet(scopeHost, "", ref)
}

func (p *bitwardenProvider) transportGet(scope credentialScope, name string, ref config.CredentialRefConfig) (*Record, error) {
	transport := p.providerTransport()
	resp, err := transport.ProviderRequest(providerexec.ProviderRequest{
		Provider:    p.name,
		Action:      "get",
		Scope:       string(scope),
		Name:        name,
		Ref:         ref.Ref,
		Username:    ref.Username,
		UsernameRef: ref.UsernameRef,
		Session:     p.session,
	})
	if isBitwardenAuthRequired(err) {
		if p.noUnlock {
			return nil, ErrUnlockRequired
		}
		session, unlockErr := p.unlock()
		if unlockErr != nil {
			return nil, unlockErr
		}
		resp, err = transport.ProviderRequest(providerexec.ProviderRequest{
			Provider:    p.name,
			Action:      "get",
			Scope:       string(scope),
			Name:        name,
			Ref:         ref.Ref,
			Username:    ref.Username,
			UsernameRef: ref.UsernameRef,
			Session:     session,
		})
	}
	if err != nil {
		return nil, err
	}
	if resp == nil || !resp.Found {
		return nil, nil
	}
	return &Record{Username: resp.Username, Secret: secret.NewFromString(string(resp.Secret)), Ref: resp.Ref}, nil
}

func (p *bitwardenProvider) providerTransport() providerTransport {
	if p.transport == nil {
		return agentProviderTransport{autoStart: true}
	}
	return p.transport
}

func isBitwardenAuthRequired(err error) bool {
	return err != nil && strings.Contains(err.Error(), providerexec.ErrBitwardenNotAuthenticated)
}

func (p *bitwardenProvider) refForScope(scope credentialScope, name string) config.CredentialRefConfig {
	switch scope {
	case scopeHost:
		return p.hostRefs[name]
	case scopeGroup:
		return p.groupRefs[name]
	default:
		return config.CredentialRefConfig{}
	}
}

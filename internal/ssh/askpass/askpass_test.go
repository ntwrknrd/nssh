package askpass

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ntwrknrd/nssh/internal/secret"
)

func TestResolverFailureClosesListenerForFurtherPrompts(t *testing.T) {
	failure := errors.New("decryption key unavailable")
	server, err := NewServerWithResolver(func(context.Context) (*secret.Secret, error) {
		return nil, failure
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close() }()
	done := make(chan error, 1)
	go func() { done <- server.Serve(context.Background()) }()
	if _, err := RequestPassword(context.Background(), server.SocketPath(), server.Nonce()); err == nil {
		t.Fatal("failed resolver returned a password")
	}
	select {
	case err := <-done:
		if !errors.Is(err, failure) {
			t.Fatalf("Serve error = %v, want resolver error", err)
		}
	case <-time.After(time.Second):
		t.Fatal("resolver failure did not stop server")
	}
	conn, err := net.DialTimeout("unix", server.SocketPath(), time.Second)
	if err == nil {
		_ = conn.Close()
		t.Fatal("another password prompt connected to failed server")
	}
}

func TestServerEnvDoesNotExposePasswordAndUsesPrivateDirectory(t *testing.T) {
	password := secret.NewFromString("super-secret")
	defer password.Destroy()

	server, err := NewServer(password)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = server.Close() }()

	info, err := os.Stat(server.Dir())
	if err != nil {
		t.Fatalf("stat server dir: %v", err)
	}
	if got := info.Mode().Perm(); got != 0700 {
		t.Fatalf("dir mode = %o, want 0700", got)
	}

	env := strings.Join(server.Env("/tmp/nssh-askpass"), "\n")
	if strings.Contains(env, "super-secret") {
		t.Fatalf("askpass env leaked password: %s", env)
	}
	if !strings.Contains(env, "SSH_ASKPASS=/tmp/nssh-askpass") {
		t.Fatalf("askpass env missing helper: %s", env)
	}
	if !strings.Contains(env, "SSH_ASKPASS_REQUIRE=force") {
		t.Fatalf("askpass env missing force mode: %s", env)
	}
}

func TestServerSendsPasswordOnceForMatchingNonce(t *testing.T) {
	password := secret.NewFromString("super-secret")
	defer password.Destroy()

	server, err := NewServer(password)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = server.Close() }()

	done := make(chan error, 1)
	go func() {
		done <- server.ServeOnce(context.Background())
	}()

	got, err := RequestPassword(context.Background(), server.SocketPath(), server.Nonce())
	if err != nil {
		t.Fatalf("RequestPassword: %v", err)
	}
	if !bytes.Equal(got, []byte("super-secret")) {
		t.Fatalf("password = %q", got)
	}
	if err := <-done; err != nil {
		t.Fatalf("ServeOnce: %v", err)
	}

	if _, err := RequestPassword(context.Background(), server.SocketPath(), server.Nonce()); err == nil {
		t.Fatal("second RequestPassword succeeded after one-shot server closed")
	}
}

func TestServerServesMultiplePasswordRequestsUntilCanceled(t *testing.T) {
	password := secret.NewFromString("super-secret")
	defer password.Destroy()

	server, err := NewServer(password)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = server.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- server.Serve(ctx)
	}()

	for i := 0; i < 2; i++ {
		got, err := RequestPassword(context.Background(), server.SocketPath(), server.Nonce())
		if err != nil {
			t.Fatalf("RequestPassword %d: %v", i+1, err)
		}
		if !bytes.Equal(got, []byte("super-secret")) {
			t.Fatalf("password %d = %q", i+1, got)
		}
	}

	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatalf("Serve = %v, want context canceled", err)
	}
}

func TestServerRejectsWrongNonce(t *testing.T) {
	password := secret.NewFromString("super-secret")
	defer password.Destroy()

	server, err := NewServer(password)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = server.Close() }()

	done := make(chan error, 1)
	go func() {
		done <- server.ServeOnce(context.Background())
	}()

	got, err := RequestPassword(context.Background(), server.SocketPath(), "wrong")
	if err == nil {
		t.Fatalf("RequestPassword succeeded with wrong nonce: %q", got)
	}
	if err := <-done; err == nil {
		t.Fatal("ServeOnce accepted wrong nonce")
	}
}

func TestCloseRemovesPrivateDirectory(t *testing.T) {
	password := secret.NewFromString("super-secret")
	defer password.Destroy()

	server, err := NewServer(password)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	dir := server.Dir()

	if err := server.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("server dir still exists or unexpected error: %v", err)
	}
}

func TestServerWithResolverWaitsForPassword(t *testing.T) {
	release := make(chan struct{})
	server, err := NewServerWithResolver(func(ctx context.Context) (*secret.Secret, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-release:
		}
		return secret.NewFromString("delayed-secret"), nil
	})
	if err != nil {
		t.Fatalf("NewServerWithResolver: %v", err)
	}
	defer func() { _ = server.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- server.ServeOnce(ctx)
	}()

	passwordCh := make(chan []byte, 1)
	errCh := make(chan error, 1)
	go func() {
		password, err := RequestPassword(ctx, server.SocketPath(), server.Nonce())
		if err != nil {
			errCh <- err
			return
		}
		passwordCh <- password
	}()

	select {
	case <-passwordCh:
		t.Fatal("askpass request returned before resolver completed")
	case err := <-errCh:
		t.Fatalf("RequestPassword: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	close(release)

	select {
	case password := <-passwordCh:
		if string(password) != "delayed-secret" {
			t.Fatalf("password = %q, want delayed-secret", password)
		}
	case err := <-errCh:
		t.Fatalf("RequestPassword: %v", err)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for askpass password")
	}

	if err := <-done; err != nil {
		t.Fatalf("ServeOnce: %v", err)
	}
}

func TestServerProxyEnvUsesIsolatedNames(t *testing.T) {
	password := secret.NewFromString("proxy-secret")
	defer password.Destroy()
	server, err := NewServer(password)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = server.Close() }()

	entries := server.ProxyEnv("/tmp/nssh-askpass")
	env := strings.Join(entries, "\n")
	for _, want := range []string{ProxyHelperEnv, ProxyRequireEnv, ProxySocketEnv, ProxyNonceEnv} {
		if !strings.Contains(env, want+"=") {
			t.Fatalf("proxy env missing %s: %s", want, env)
		}
	}
	for _, forbidden := range []string{"SSH_ASKPASS=", SocketEnv + "=", NonceEnv + "="} {
		for _, entry := range entries {
			if strings.HasPrefix(entry, forbidden) {
				t.Fatalf("proxy env contains target channel %q: %s", forbidden, env)
			}
		}
	}
}

func TestServeOnceCancellationDuringHandshake(t *testing.T) {
	server, err := NewServerWithResolver(func(context.Context) (*secret.Secret, error) { return nil, errors.New("unexpected lookup") })
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- server.ServeOnce(ctx) }()
	conn, err := net.Dial("unix", server.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	// ServeOnce unlinks the listening socket after accepting the client.
	for deadline := time.Now().Add(time.Second); ; {
		if _, err := os.Stat(server.SocketPath()); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("client was not accepted")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("canceled recording stuck waiting for askpass nonce")
	}
}

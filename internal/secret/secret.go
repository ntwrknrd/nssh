package secret

import (
	"fmt"
	"os"
	"os/signal"

	"github.com/awnumar/memguard"
)

func init() {
	// Initialize memguard's secure memory handling.
	// This sets up memory locking and secure allocation.
	memguard.CatchInterrupt()
}

// ManageInterrupts lets a foreground command own SIGINT and finish cleanup
// before secure memory is purged. The caller must wait for all request-owned
// workers before calling the returned restore function. Other commands retain
// memguard's immediate wipe-and-exit policy.
func ManageInterrupts() func() {
	signal.Reset(os.Interrupt)
	return func() {
		memguard.Purge()
		memguard.CatchInterrupt()
	}
}

// SuspendInterrupts lets a foreground prompt handle SIGINT and restore the
// terminal. Unlike ManageInterrupts, it keeps existing secrets usable afterward.
func SuspendInterrupts() func() {
	signal.Reset(os.Interrupt)
	return memguard.CatchInterrupt
}

// Secret wraps memguard.LockedBuffer with panic-on-misuse semantics.
// The API is designed to prevent accidental leaks:
//   - No String/GoString/Format methods (panic on fmt usage)
//   - Callback-based access via Use() prevents reference retention
type Secret struct {
	buf *memguard.LockedBuffer
}

// NewFromString creates a Secret from a string.
// NewFromBytes moves the password into locked memory and wipes the input.
func NewFromBytes(data []byte) *Secret {
	return &Secret{buf: memguard.NewBufferFromBytes(data)}
}

func NewFromString(s string) *Secret {
	return &Secret{buf: memguard.NewBufferFromBytes([]byte(s))}
}

// Use provides temporary access to secret bytes via callback.
// The byte slice is ONLY valid during the callback execution.
// Callers MUST NOT:
//   - Store the slice or any derived references
//   - Convert to string outside narrow test assertions
//   - Pass the slice to functions that retain it
//
// Example:
//
//	secret.Use(func(password []byte) error {
//	    _, err := conn.Write(password)
//	    return err
//	})
func (s *Secret) Use(fn func([]byte) error) error {
	if s.buf == nil {
		return fmt.Errorf("secret: already destroyed")
	}
	return fn(s.buf.Bytes())
}

// Destroy zeros and releases the secret memory.
func (s *Secret) Destroy() {
	if s.buf != nil {
		s.buf.Destroy()
		s.buf = nil
	}
}

// String panics to prevent accidental logging.
func (s *Secret) String() string {
	panic("secret: attempted to convert secret to string - this is a bug")
}

// GoString panics to prevent fmt.Printf("%#v", secret).
func (s *Secret) GoString() string {
	panic("secret: attempted to format secret - this is a bug")
}

// Format panics on any fmt.Formatter usage.
func (s *Secret) Format(f fmt.State, c rune) {
	panic("secret: attempted to format secret - this is a bug")
}

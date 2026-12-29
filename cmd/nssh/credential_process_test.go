package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Exercise the recording wrapper and its inner CLI using only local fixtures.
// The recorder captures the exact bytes the inner process would print.
func TestRecordedProviderFailure(t *testing.T) {
	binary := buildBinary(t)
	build := exec.Command("go", "build", "-buildvcs=false", "-o", filepath.Join(filepath.Dir(binary), "nssh-askpass"), "./cmd/nssh-askpass")
	build.Dir = repoRoot()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build askpass: %v\n%s", err, out)
	}
	for _, tc := range []struct{ name, cli, provider, ref, diagnostic, calls string }{
		{"op failure", "op", "type: 1password\n      vault: fixture", "op://fixture/item/password", "request failed", "read\n"},
		{"op signed out", "op", "type: 1password\n      vault: fixture", "op://fixture/item/password", "not signed in", "read\n"},
		{"sops", "sops", "type: sops-age\n      file: fixture.sops.json", "item.password", "Failed to get the data key required to decrypt", "--decrypt\n"},
		{"bw locked", "bw", "type: bitwarden", "fixture", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newREPLFixture(t, binary)
			writeProcessFile(t, filepath.Join(f.dir, "config", "nssh", "config.yaml"), `credential:
  provider:
    fixture:
      `+tc.provider+`
inventory:
  providers:
    local:
      type: local
      hosts:
        good:
          auth:
            mode: password
            username: fixture
            credential_provider: fixture
            password_ref: `+tc.ref+"\n", 0600)
			writeProcessFile(t, filepath.Join(f.dir, "bin", tc.cli), `#!/bin/sh
echo "$1" >> "$NSSH_TEST_LOG"
echo dummy-private-stdout
echo '`+tc.diagnostic+` dummy-private-stderr' >&2
exit 7
`, 0700)
			writeProcessFile(t, filepath.Join(f.dir, "bin", "ssh"), `#!/bin/sh
case "$*" in
  *PreferredAuthentications=none*) echo 'Permission denied' >&2; exit 255 ;;
esac
exec "$SSH_ASKPASS" "Password:" >/dev/null
`, 0700)
			writeProcessFile(t, filepath.Join(f.dir, "bin", "asciinema"), `#!/bin/sh
while [ "$#" -gt 0 ] && [ "$1" != --command ]; do shift; done
[ "$#" = 3 ] || exit 8
/bin/sh -c "$2" > "$3" 2>&1
status=$?
cat "$3"
exit "$status"
`, 0700)
			cmd := f.command()
			cmd.Args = []string{binary, "-v", "good"}
			dir := filepath.Join(f.dir, "record")
			cmd.Env = append(cmd.Env, "NSSH_RECORD=1", "NSSH_RECORD_DIR="+dir)
			output, err := cmd.CombinedOutput()
			if bytes.Contains(output, []byte("dummy-private")) {
				t.Fatal("provider output reached the terminal")
			}
			if processExitCode(err) != 3 || !bytes.Contains(output, []byte("resolve target credential")) {
				t.Fatalf("unexpected failure: %v\n%s", err, output)
			}
			if got := f.log(); got != tc.calls {
				t.Fatalf("unexpected provider calls: %q", got)
			}
			found := false
			err = filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
				if err != nil || entry.IsDir() {
					return err
				}
				data, err := os.ReadFile(path)
				if bytes.Contains(data, []byte("dummy-private")) {
					t.Fatal("provider output reached recording")
				}
				if filepath.Ext(path) == ".cast" && bytes.Contains(data, []byte("resolve target credential")) {
					found = true
				}
				return err
			})
			if err != nil || !found {
				t.Fatalf("missing recorded failure: %v", err)
			}
		})
	}
}

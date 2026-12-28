package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"golang.org/x/term"
)

const (
	unlockTestHost = "edge01.example.net"
	// The alphabet appears nowhere else in the terminal output, so a single
	// leaked character fails the test. A race can leak only part of a password.
	unlockTestMaster   = "ZQXJVZZQQXXJJVV"
	unlockTestWrong    = "VVJJ"
	unlockTestSession  = "dummy-session"
	unlockTestPassword = "dummy-device-password"
	unlockTestPrompt   = "[input is hidden]"
)

// TestBitwardenUnlockProcess runs the real binaries on a pseudo-terminal with a
// fake bw and a fake ssh. It uses no network, vault, or real credential.
func TestBitwardenUnlockProcess(t *testing.T) {
	switch os.Getenv("NSSH_UNLOCK_FAKE") {
	case "asciinema":
		os.Exit(fakeRecorder(os.Args[slices.Index(os.Args, "--")+1:]))
	case "bw":
		os.Exit(fakeBitwarden(os.Args[slices.Index(os.Args, "--")+1:]))
	case "ssh":
		os.Exit(fakeUnlockSSH(os.Args[slices.Index(os.Args, "--")+1:]))
	}

	binary := buildBinary(t)
	build := exec.Command("go", "build", "-buildvcs=false", "-o", filepath.Join(filepath.Dir(binary), "nssh-askpass"), "./cmd/nssh-askpass")
	build.Dir = repoRoot()
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build nssh-askpass: %v\n%s", err, output)
	}

	for _, tc := range []struct {
		name                    string
		record, statusInterrupt bool
		literal                 bool
		banner                  string // when the fake ssh prints its banner, relative to askpass
		cold                    bool   // warm_session: false
		eager                   bool   // no configured username, so lookup runs during resolution
		early                   bool   // type before bw shows its prompt
		typed                   []string
		exit                    int
		unlocks                 int
	}{
		{name: "record warm", record: true, typed: []string{unlockTestMaster + "\r"}, unlocks: 1},
		{name: "record literal", literal: true, cold: true, record: true, typed: []string{unlockTestMaster + "\r"}, unlocks: 1},
		{name: "record request scoped", record: true, cold: true, eager: true, typed: []string{unlockTestMaster + "\r"}, unlocks: 1},
		{name: "interrupt during status", statusInterrupt: true, typed: []string{unlockTestWrong + "\r", "\x03"}, unlocks: 1, exit: 130},
		{name: "banner before prompt", banner: "before", typed: []string{unlockTestMaster + "\r"}, unlocks: 1},
		{name: "banner during prompt", banner: "during", typed: []string{unlockTestMaster + "\r"}, unlocks: 1},
		{name: "typed before prompt", early: true, typed: []string{unlockTestMaster + "\r"}, unlocks: 1},
		{name: "wrong password then retry", typed: []string{unlockTestWrong + "\r", unlockTestMaster + "\r"}, unlocks: 2},
		{name: "interrupt at prompt", typed: []string{unlockTestWrong + "\x03"}, exit: 130, unlocks: 1},
		{name: "interrupt before prompt", early: true, typed: []string{"\x03"}, exit: 130, unlocks: 1},
		{name: "request-scoped session", cold: true, typed: []string{unlockTestMaster + "\r"}, unlocks: 1},
		{name: "username from provider", eager: true, typed: []string{unlockTestMaster + "\r"}, unlocks: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newUnlockFixture(t, binary, tc.banner, tc.cold, tc.eager)
			if tc.record {
				f.env = append(f.env, "NSSH_RECORD=1")
			}
			if tc.statusInterrupt {
				f.env = append(f.env, "NSSH_DELAY_STATUS=1")
			}
			var args []string
			if tc.literal {
				args = []string{"--target"}
			}
			output := f.connect(t, tc.typed, tc.early, args...)
			log := f.log()
			if tc.record {
				if !strings.Contains(log, "recorded ssh") || strings.Contains(log, "captured secret") {
					t.Error("recording missing or captured secret")
				}
			}
			if tc.statusInterrupt {
				var pid int
				_, after, _ := strings.Cut(log, "status pid ")
				if _, err := fmt.Sscan(after, &pid); err != nil || pid <= 0 || syscall.Kill(pid, 0) != syscall.ESRCH {
					t.Error("status did not start or was not reaped")
				}
			}

			// stty lists control characters such as ^V after the exit marker.
			session, _, _ := strings.Cut(output, "[exit=")
			if strings.ContainsAny(session, unlockTestMaster) {
				t.Errorf("typed password reached the terminal")
			}
			if !strings.Contains(output, fmt.Sprintf("[exit=%d]", tc.exit)) {
				t.Errorf("want exit %d", tc.exit)
			}
			// The shell reports the terminal modes after nssh returns.
			modes := strings.Fields(output[max(0, strings.LastIndex(output, "[exit=")):])
			for _, mode := range []string{"echo", "icanon", "isig"} {
				if !slices.Contains(modes, mode) {
					t.Errorf("terminal mode %q was not restored", mode)
				}
			}
			if got := strings.Count(log, "bw unlock\n"); got != tc.unlocks {
				t.Errorf("bw unlock ran %d times, want %d", got, tc.unlocks)
			}
			if tc.exit == 0 {
				if !strings.Contains(log, "bw received the master password intact\n") {
					t.Error("bw did not receive every typed character")
				}
				if !strings.Contains(log, "ssh authenticated\n") {
					t.Error("ssh did not receive the device password")
				}
				if !strings.Contains(log, "session input \"\"\n") {
					t.Error("typed characters reached the remote session")
				}
			} else if strings.Contains(log, "ssh connect\n") {
				t.Error("ssh connected after the unlock was canceled")
			}
			if active := strings.Contains(f.status(t), "bw-lab warm session active"); active != (tc.exit == 0 && !tc.cold) {
				t.Errorf("agent warm session active = %t", active)
			}

			// A warm session serves the next connection without a prompt.
			if tc.exit == 0 && !tc.cold && !t.Failed() {
				again := f.connect(t, nil, false)
				if strings.Contains(again, unlockTestPrompt) || strings.Count(f.log(), "ssh authenticated\n") != 2 {
					t.Errorf("second connection did not reuse the session:\n%s", again)
				}
			}
			if t.Failed() {
				t.Logf("terminal: %q\nlog:\n%s", output, log)
			}
		})
	}

	t.Run("unattended requests never prompt", func(t *testing.T) {
		for _, args := range [][]string{{unlockTestHost}, {unlockTestHost, "show version"}} {
			f := newUnlockFixture(t, binary, "before", false, false)
			cmd := exec.Command(binary, args...)
			cmd.Env = f.env
			output, err := cmd.CombinedOutput()
			if err == nil || strings.Contains(f.log(), "bw unlock") {
				t.Errorf("args=%q err=%v\n%s\n%s", args, err, output, f.log())
			}
		}
	})

	t.Run("recorder PTY does not make a pipe interactive", func(t *testing.T) {
		f := newUnlockFixture(t, binary, "before", false, false)
		cmd := exec.Command(binary, unlockTestHost)
		f.env = append(f.env, "NSSH_RECORD=1", "NSSH_FORBID_UNLOCK=1")
		cmd.Env = f.env
		output, err := cmd.CombinedOutput()
		if err == nil || strings.Contains(f.log(), "bw unlock") || !strings.Contains(f.log(), "recorded ssh") {
			t.Errorf("unexpected recorded pipe behavior: %v %s %s", err, output, f.log())
		}
	})
	t.Run("invalidated warm session", func(t *testing.T) {
		f := newUnlockFixture(t, binary, "before", false, false)
		f.connect(t, []string{unlockTestMaster + "\r"}, false)
		writeProcessFile(t, filepath.Join(f.dir, "invalidate"), "", 0600)
		output := f.connect(t, nil, false)
		log := f.log()
		if !strings.Contains(log, "warm session rejected") || strings.Count(log, "ssh authenticated") != 1 || strings.Count(log, "bw unlock\n") != 1 || !strings.Contains(output, "falling back to manual password entry") || strings.Contains(output, "Vault is locked") {
			t.Error("unexpected expired session fallback", log, output)
		}
	})
	t.Run("managed proxy BatchMode", func(t *testing.T) {
		f := newUnlockFixture(t, binary, "before", false, false)
		path := filepath.Join(f.dir, "config", "nssh", "config.yaml")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		config, _, _ := strings.Cut(string(data), "      hosts:")
		writeProcessFile(t, path, config+`      hosts:
        edge01.example.net:
          ssh:
            options:
              ProxyJump: jump.example.net
        jump.example.net:
          group: lab
          ssh:
            options:
              BatchMode: true
`, 0600)
		output := f.connect(t, []string{"\x03"}, false)
		if strings.Contains(f.log(), "bw unlock") || !strings.Contains(f.log(), "managed proxy") {
			t.Errorf("unexpected proxy policy: %s %s", output, f.log())
		}
	})
	t.Run("BatchMode never prompts", func(t *testing.T) {
		f := newUnlockFixture(t, binary, "before", false, false)
		output := f.connect(t, nil, false, "-o", "BatchMode=yes")
		if strings.Contains(f.log(), "bw unlock") {
			t.Errorf("BatchMode opened a prompt:\n%s", output)
		}
	})
}

type unlockFixture struct {
	dir, binary string
	env         []string
}

func newUnlockFixture(t *testing.T, binary, banner string, cold, eager bool) *unlockFixture {
	t.Helper()
	// Unix socket paths are limited to about 100 bytes; t.TempDir is too long.
	dir, err := os.MkdirTemp("/tmp", "nssh-unlock-")
	if err != nil {
		t.Fatal(err)
	}
	f := &unlockFixture{dir: dir, binary: binary}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	for _, name := range []string{"bin", "run", "config/nssh"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	username := "\n            username: operator"
	if eager {
		username = ""
	}
	writeProcessFile(t, filepath.Join(dir, "config", "nssh", "config.yaml"), fmt.Sprintf(`credential:
  provider:
    bw-lab:
      type: bitwarden
      warm_session: %t
inventory:
  providers:
    local:
      type: local
      groups:
        lab:
          auth:
            mode: password
            credential_provider: bw-lab
            password_ref: lab-item%s
      hosts:
        %s:
          group: lab
`, !cold, username, unlockTestHost), 0600)
	for _, name := range []string{"bw", "ssh", "asciinema"} {
		script := fmt.Sprintf("#!/bin/sh\nNSSH_UNLOCK_FAKE=%s exec \"$NSSH_UNLOCK_BINARY\" -test.run='^TestBitwardenUnlockProcess$' -- \"$@\"\n", name)
		writeProcessFile(t, filepath.Join(dir, "bin", name), script, 0700)
	}
	run := filepath.Join(dir, "run")
	f.env = []string{
		"PATH=" + filepath.Join(dir, "bin") + ":/usr/bin:/bin",
		"HOME=" + dir, "XDG_CONFIG_HOME=" + filepath.Join(dir, "config"), "XDG_DATA_HOME=" + filepath.Join(dir, "data"),
		"XDG_STATE_HOME=" + filepath.Join(dir, "state"), "XDG_RUNTIME_DIR=" + run, "TMPDIR=" + run,
		"TERM=dumb", "NO_COLOR=1",
		"NSSH_UNLOCK_BINARY=" + os.Args[0], "NSSH_UNLOCK_LOG=" + filepath.Join(dir, "log"), "NSSH_UNLOCK_BANNER=" + banner,
	}
	t.Cleanup(func() {
		stop := exec.Command(binary, "agent", "stop")
		stop.Env = f.env
		_ = stop.Run()
	})
	return f
}

// connect types each entry one byte at a time, as a person does, and returns
// everything the terminal showed.
func (f *unlockFixture) connect(t *testing.T, typed []string, early bool, args ...string) string {
	t.Helper()
	// The shell owns the terminal session, so its modes can be read after nssh
	// exits. It survives the interrupt that a terminal sends to the whole group.
	script := `trap : INT; "$0" "$@"; echo "[exit=$?]"; stty -a | tr ';' ' '`
	cmd := exec.Command("/bin/sh", append([]string{"-c", script, f.binary}, append(args, unlockTestHost)...)...)
	cmd.Env = f.env
	terminal, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = terminal.Close() }()
	var output processOutput
	drained := make(chan struct{})
	go func() { _, _ = io.Copy(&output, terminal); close(drained) }()
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()

	started := strings.Count(f.log(), "bw unlock\n")
	for i, text := range typed {
		ready := func() bool { return strings.Count(output.String(), unlockTestPrompt) > i }
		if text == "\x03" && i > 0 {
			ready = func() bool { return strings.Contains(f.log(), "status pid ") }
		} else if early {
			ready = func() bool { return strings.Count(f.log(), "bw unlock\n") > started+i }
		}
		// A build that never prompts exits here; the assertions report it.
		for deadline := time.Now().Add(10 * time.Second); !ready() && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			select {
			case <-exited:
				<-drained
				return output.String()
			default:
			}
		}
		for _, b := range []byte(text) {
			_, _ = terminal.Write([]byte{b})
			time.Sleep(10 * time.Millisecond)
		}
	}
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		// Lost keystrokes leave bw waiting for an Enter that never arrives.
		_ = terminal.Close()
		_ = cmd.Process.Kill()
		<-exited
		t.Error("nssh hung")
	}
	<-drained
	return output.String()
}

func (f *unlockFixture) log() string {
	data, _ := os.ReadFile(filepath.Join(f.dir, "log"))
	return string(data)
}

func (f *unlockFixture) status(t *testing.T) string {
	t.Helper()
	cmd := exec.Command(f.binary, "agent", "status")
	cmd.Env = f.env
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("agent status: %v\n%s", err, output)
	}
	return string(output)
}

func unlockLog(format string, args ...any) {
	file, err := os.OpenFile(os.Getenv("NSSH_UNLOCK_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		panic(err)
	}
	defer func() { _ = file.Close() }()
	_, _ = fmt.Fprintf(file, format+"\n", args...)
}

// fakeBitwarden copies the terminal behavior of the real CLI: it starts slowly,
// reads raw input after its prompt, writes the prompt to stderr, stops after one
// wrong password, and exits 0 without a session when Ctrl-C ends the prompt.
func fakeBitwarden(args []string) int {
	switch args[0] {
	case "status":
		if os.Getenv("NSSH_DELAY_STATUS") == "1" {
			unlockLog("status pid %d", os.Getpid())
			time.Sleep(6 * time.Second)
		}
		fmt.Print(`{"status":"locked"}`)
		return 0
	case "get":
		if _, err := os.Stat(filepath.Join(os.Getenv("HOME"), "invalidate")); err == nil {
			unlockLog("warm session rejected")
			fmt.Fprintln(os.Stderr, "Vault is locked.")
			return 1
		}
		if os.Getenv("BW_SESSION") != unlockTestSession {
			fmt.Fprintln(os.Stderr, "Vault is locked.")
			return 1
		}
		fmt.Printf(`{"name":"lab-item","login":{"username":"operator","password":%q}}`, unlockTestPassword)
		return 0
	case "unlock":
	default:
		return 1
	}
	unlockLog("bw unlock")
	if os.Getenv("NSSH_FORBID_UNLOCK") == "1" {
		return 0
	}
	time.Sleep(300 * time.Millisecond)
	state, err := term.MakeRaw(int(os.Stdin.Fd()))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Fprint(os.Stderr, "? Master password: "+unlockTestPrompt+" ")
	var typed []byte
	for {
		b := make([]byte, 1)
		if n, err := os.Stdin.Read(b); n == 0 || err != nil || b[0] == 3 {
			_ = term.Restore(int(os.Stdin.Fd()), state)
			return 0
		}
		if b[0] == '\r' || b[0] == '\n' {
			break
		}
		typed = append(typed, b[0])
	}
	_ = term.Restore(int(os.Stdin.Fd()), state)
	fmt.Fprintln(os.Stderr)
	if !bytes.Equal(typed, []byte(unlockTestMaster)) {
		fmt.Fprintln(os.Stderr, "Invalid master password.")
		return 1
	}
	unlockLog("bw received the master password intact")
	fmt.Print(unlockTestSession)
	return 0
}

// fakeUnlockSSH prints a pre-login banner around askpass, then records whatever
// the terminal sends to the remote session.
func fakeUnlockSSH(args []string) int {
	if slices.Contains(args, "BatchMode=yes") {
		fmt.Fprintln(os.Stderr, "Permission denied (password).")
		return 255
	}
	unlockLog("ssh connect")
	if strings.Contains(strings.Join(args, " "), "jump.example.net") {
		unlockLog("managed proxy")
	}
	banner := func() { fmt.Println("*** example banner ***") }
	if os.Getenv("NSSH_UNLOCK_BANNER") != "during" {
		banner()
	}
	if os.Getenv("SSH_ASKPASS_REQUIRE") != "force" {
		return 255
	}
	askpass := exec.Command(os.Getenv("SSH_ASKPASS"), "Password:")
	if os.Getenv("NSSH_UNLOCK_BANNER") == "during" {
		time.AfterFunc(500*time.Millisecond, banner)
	}
	password, err := askpass.Output()
	if err != nil || string(password) != unlockTestPassword {
		return 255
	}
	unlockLog("ssh authenticated")
	state, err := term.MakeRaw(int(os.Stdin.Fd()))
	if err != nil {
		return 255
	}
	defer func() { _ = term.Restore(int(os.Stdin.Fd()), state) }()
	input := make(chan []byte)
	go func() {
		for {
			b := make([]byte, 64)
			n, err := os.Stdin.Read(b)
			if err != nil {
				return
			}
			input <- b[:n]
		}
	}()
	var received []byte
	for timeout := time.After(600 * time.Millisecond); ; {
		select {
		case b := <-input:
			received = append(received, b...)
			continue
		case <-timeout:
		}
		break
	}
	unlockLog("session input %q", received)
	return 0
}

// fakeRecorder copies input to a nested PTY even when the child disables echo.
// Persist only evidence of capture, never the bytes themselves.
func fakeRecorder(args []string) int {
	i := slices.Index(args, "--command")
	if i < 0 {
		return 1
	}
	for _, value := range append(os.Environ(), args...) {
		for _, s := range []string{unlockTestMaster, unlockTestPassword, unlockTestSession} {
			if strings.Contains(value, s) {
				unlockLog("captured secret")
			}
		}
	}
	if term.IsTerminal(0) {
		state, err := term.MakeRaw(0)
		if err != nil {
			return 1
		}
		defer func() { _ = term.Restore(0, state) }()
	}
	cmd := exec.Command("/bin/sh", "-c", args[i+1])
	cmd.Env = append(os.Environ(), "NSSH_UNLOCK_FAKE=")
	terminal, err := pty.Start(cmd)
	if err != nil {
		return 1
	}
	defer func() { _ = terminal.Close() }()
	go func() {
		var b [128]byte
		for {
			n, err := os.Stdin.Read(b[:])
			if err != nil {
				return
			}
			if bytes.ContainsAny(b[:n], unlockTestMaster) {
				unlockLog("captured secret")
			}
			if _, err := terminal.Write(b[:n]); err != nil {
				return
			}
		}
	}()
	var out bytes.Buffer
	_, _ = io.Copy(io.MultiWriter(os.Stdout, &out), terminal)
	if strings.Contains(out.String(), "*** example banner ***") {
		unlockLog("recorded ssh")
	}
	if cmd.Wait() != nil {
		return 1
	}
	return 0
}

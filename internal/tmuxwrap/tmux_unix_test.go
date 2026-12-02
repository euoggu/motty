//go:build !windows

package tmuxwrap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"motty/internal/termsize"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == BridgeCommand {
		os.Exit(RunBridge(os.Args[2:]))
	}
	os.Exit(m.Run())
}

func TestSanitizeSessionName(t *testing.T) {
	cases := []struct {
		prefix, name, want string
	}{
		{"", "prod-web-01", "motty-prod-web-01"},
		{"motty", "10.0.0.1:22", "motty-10-0-0-1-22"},
		{"my_app", "  web / api . prod  ", "my_app-web-api-prod"},
		{"", "生产服务器:22", "motty-生产服务器-22"},
		{"...", "///", "motty-session"},
		{"custom", "", "custom-session"},
	}
	for _, tc := range cases {
		if got := SanitizeSessionName(tc.prefix, tc.name); got != tc.want {
			t.Errorf("SanitizeSessionName(%q, %q) = %q, want %q", tc.prefix, tc.name, got, tc.want)
		}
	}
}

func TestAttachCommand(t *testing.T) {
	if got := AttachCommand("motty-web-1"); got != "tmux attach-session -t =motty-web-1" {
		t.Fatalf("AttachCommand ASCII = %q", got)
	}
	if got := AttachCommand("motty-生产机"); got != "tmux attach-session -t '=motty-生产机'" {
		t.Fatalf("AttachCommand UTF-8 = %q", got)
	}
}

func requireTmux(t *testing.T) (string, string) {
	t.Helper()
	tmuxBin, _, err := FindTmux("")
	if err != nil {
		t.Skipf("tmux unavailable: %v", err)
	}
	id, err := randomHex(6)
	if err != nil {
		t.Fatal(err)
	}
	sock := "motty-test-" + id
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, tmuxBin, "-L", sock, "kill-server")
		cmd.Env = cleanTmuxEnv(os.Environ())
		_ = cmd.Run()
	})
	return tmuxBin, sock
}

func tmuxOutput(t *testing.T, tmuxBin, sock string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	full := append([]string{"-L", sock}, args...)
	cmd := exec.CommandContext(ctx, tmuxBin, full...)
	cmd.Env = cleanTmuxEnv(os.Environ())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("tmux %v failed: %v (%s)", args, err, strings.TrimSpace(string(out)))
	}
	return string(out)
}

func tmuxHasSession(tmuxBin, sock, name string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, tmuxBin, "-L", sock, "has-session", "-t", "="+name)
	cmd.Env = cleanTmuxEnv(os.Environ())
	return cmd.Run() == nil
}

type fakeExitError struct{ code int }

func (e *fakeExitError) Error() string   { return fmt.Sprintf("exit %d", e.code) }
func (e *fakeExitError) ExitStatus() int { return e.code }

type fakeRemoteShell struct {
	mu      sync.Mutex
	out     []byte
	written []byte
	resizes []termsize.Size
	notify  func()
	done    chan struct{}
	closed  bool
	exitErr error
}

func newFakeRemoteShell(notify func()) *fakeRemoteShell {
	return &fakeRemoteShell{notify: notify, done: make(chan struct{})}
}

func (f *fakeRemoteShell) pushOutput(s string) {
	f.mu.Lock()
	f.out = append(f.out, s...)
	notify := f.notify
	f.mu.Unlock()
	if notify != nil {
		notify()
	}
}

func (f *fakeRemoteShell) finish(err error) {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return
	}
	f.closed = true
	f.exitErr = err
	notify := f.notify
	f.mu.Unlock()
	close(f.done)
	if notify != nil {
		notify()
	}
}

func (f *fakeRemoteShell) Drain(dst []byte) []byte {
	f.mu.Lock()
	dst = append(dst, f.out...)
	f.out = f.out[:0]
	f.mu.Unlock()
	return dst
}

func (f *fakeRemoteShell) Write(p []byte) bool {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return false
	}
	f.written = append(f.written, p...)
	f.mu.Unlock()
	return true
}

func (f *fakeRemoteShell) Resize(size termsize.Size) {
	f.mu.Lock()
	f.resizes = append(f.resizes, size)
	f.mu.Unlock()
}

func (f *fakeRemoteShell) Done() <-chan struct{} { return f.done }

func (f *fakeRemoteShell) Err() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.exitErr
}

func (f *fakeRemoteShell) Close() { f.finish(nil) }

func (f *fakeRemoteShell) writtenString() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return string(f.written)
}

func (f *fakeRemoteShell) lastResize() (termsize.Size, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.resizes) == 0 {
		return termsize.Size{}, false
	}
	return f.resizes[len(f.resizes)-1], true
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestWrapShellEndToEndWithExternalTmuxAI(t *testing.T) {
	tmuxBin, sock := requireTmux(t)

	innerWake := make(chan struct{}, 1)
	outerWake := make(chan struct{}, 1)
	inner := newFakeRemoteShell(func() {
		select {
		case innerWake <- struct{}{}:
		default:
		}
	})

	var bridgeOverride []string
	if bin := os.Getenv("MOTTY_TEST_BRIDGE_BIN"); bin != "" {
		bridgeOverride = []string{bin, BridgeCommand}
	}

	sess, err := WrapShell(inner, innerWake, Options{
		TmuxPath:      tmuxBin,
		SocketName:    sock,
		Prefix:        "motty",
		Name:          "prod.web:22",
		Cols:          80,
		Rows:          24,
		HideStatusBar: true,
		EnableMouse:   true,
		BridgeArgs:    bridgeOverride,
		Metadata: map[string]string{
			"@motty":          "1",
			"@motty_host":     "prod.web",
			"@motty_address":  "10.0.0.1:22",
			"@motty_protocol": "ssh",
		},
		Notify: func() {
			select {
			case outerWake <- struct{}{}:
			default:
			}
		},
	})
	if err != nil {
		t.Fatalf("WrapShell failed: %v", err)
	}
	defer sess.Close()

	if got := sess.TmuxSession(); got != "motty-prod-web-22" {
		t.Fatalf("TmuxSession() = %q, want %q", got, "motty-prod-web-22")
	}

	// Verify external tmux list-sessions sees the session and Motty metadata.
	listOut := tmuxOutput(t, tmuxBin, sock, "list-sessions", "-F", "#{session_name}|#{@motty}|#{@motty_host}|#{@motty_protocol}")
	if !strings.Contains(listOut, "motty-prod-web-22|1|prod.web|ssh") {
		t.Fatalf("unexpected tmux list-sessions output: %q", listOut)
	}

	// Verify output from remote SSH reaches BOTH external tmux capture-pane AND Motty's Drain().
	inner.pushOutput("HELLO_FROM_REMOTE_SSH\r\n")

	var drained bytes.Buffer
	waitUntil(t, 4*time.Second, "Motty Drain() to receive remote output", func() bool {
		drained.Write(sess.Drain(nil))
		return strings.Contains(drained.String(), "HELLO_FROM_REMOTE_SSH")
	})

	waitUntil(t, 4*time.Second, "tmux capture-pane to show remote output", func() bool {
		capOut := tmuxOutput(t, tmuxBin, sock, "capture-pane", "-p", "-t", "="+sess.TmuxSession()+":")
		return strings.Contains(capOut, "HELLO_FROM_REMOTE_SSH")
	})

	// Simulate an external AI driving the session via `tmux send-keys`!
	tmuxOutput(t, tmuxBin, sock, "send-keys", "-t", "="+sess.TmuxSession()+":", "-l", "echo AI_CMD")
	tmuxOutput(t, tmuxBin, sock, "send-keys", "-t", "="+sess.TmuxSession()+":", "Enter")

	waitUntil(t, 4*time.Second, "remote shell to receive external AI tmux send-keys", func() bool {
		got := inner.writtenString()
		return strings.Contains(got, "echo AI_CMD") && strings.Contains(got, "\r")
	})

	// Simulate user typing inside Motty's window (`sess.Write`).
	if !sess.Write([]byte("FROM_MOTTY_UI\r")) {
		t.Fatal("sess.Write returned false")
	}
	waitUntil(t, 4*time.Second, "remote shell to receive Motty UI input", func() bool {
		return strings.Contains(inner.writtenString(), "FROM_MOTTY_UI")
	})

	// Simulate resizing Motty's terminal -> propagates through tmux -> SIGWINCH -> remote shell.
	sess.Resize(termsize.Size{Cols: 110, Rows: 35})
	waitUntil(t, 4*time.Second, "remote shell to receive resize 110x35", func() bool {
		sz, ok := inner.lastResize()
		return ok && sz.Cols == 110 && sz.Rows == 35
	})

	// Verify collision naming creates `-2` for a second session to the same host.
	innerWake2 := make(chan struct{}, 1)
	inner2 := newFakeRemoteShell(func() {
		select {
		case innerWake2 <- struct{}{}:
		default:
		}
	})
	sess2, err := WrapShell(inner2, innerWake2, Options{
		TmuxPath:      tmuxBin,
		SocketName:    sock,
		Prefix:        "motty",
		Name:          "prod.web:22",
		Cols:          80,
		Rows:          24,
		HideStatusBar: true,
	})
	if err != nil {
		t.Fatalf("second WrapShell failed: %v", err)
	}
	if got := sess2.TmuxSession(); got != "motty-prod-web-22-2" {
		sess2.Close()
		t.Fatalf("second TmuxSession() = %q, want %q", got, "motty-prod-web-22-2")
	}
	sess2.Close()
	waitUntil(t, 4*time.Second, "second session closed and removed from tmux", func() bool {
		return !tmuxHasSession(tmuxBin, sock, "motty-prod-web-22-2")
	})

	// Verify remote exit with status code cleanly closes tmux session and surfaces error.
	inner.finish(&fakeExitError{code: 42})
	select {
	case <-sess.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for sess.Done() after remote exit")
	}
	var coded interface{ ExitStatus() int }
	if !errors.As(sess.Err(), &coded) || coded.ExitStatus() != 42 {
		t.Fatalf("sess.Err() = %v, want exit status 42", sess.Err())
	}
	waitUntil(t, 3*time.Second, "tmux session to disappear after remote exit", func() bool {
		return !tmuxHasSession(tmuxBin, sock, sess.TmuxSession())
	})
}

func TestStartLocalAndKeepOnClose(t *testing.T) {
	tmuxBin, sock := requireTmux(t)

	// Case 1: KeepOnClose = false kills tmux session on Close().
	sess1, err := StartLocal("/bin/sh", []string{}, Options{
		TmuxPath:      tmuxBin,
		SocketName:    sock,
		Prefix:        "motty",
		Name:          "local",
		Cols:          80,
		Rows:          24,
		HideStatusBar: true,
		EnableMouse:   true,
		KeepOnClose:   false,
	})
	if err != nil {
		t.Fatalf("StartLocal failed: %v", err)
	}
	tmuxOutput(t, tmuxBin, sock, "send-keys", "-t", "="+sess1.TmuxSession()+":", "echo LOCAL_TMUX_OK", "Enter")
	waitUntil(t, 4*time.Second, "local shell output in tmux capture-pane", func() bool {
		return strings.Contains(tmuxOutput(t, tmuxBin, sock, "capture-pane", "-p", "-t", "="+sess1.TmuxSession()+":"), "LOCAL_TMUX_OK")
	})
	var drained bytes.Buffer
	waitUntil(t, 4*time.Second, "local shell output in Motty Drain()", func() bool {
		drained.Write(sess1.Drain(nil))
		return strings.Contains(drained.String(), "LOCAL_TMUX_OK")
	})
	sess1.Close()
	waitUntil(t, 4*time.Second, "local tmux session killed on Close()", func() bool {
		return !tmuxHasSession(tmuxBin, sock, sess1.TmuxSession())
	})

	// Case 2: KeepOnClose = true leaves tmux session running detached on Close().
	sess2, err := StartLocal("/bin/sh", []string{}, Options{
		TmuxPath:      tmuxBin,
		SocketName:    sock,
		Prefix:        "motty",
		Name:          "local-keep",
		Cols:          80,
		Rows:          24,
		HideStatusBar: true,
		KeepOnClose:   true,
	})
	if err != nil {
		t.Fatalf("StartLocal (keep) failed: %v", err)
	}
	name2 := sess2.TmuxSession()
	sess2.Close()
	select {
	case <-sess2.Done():
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for sess2.Done()")
	}
	if !tmuxHasSession(tmuxBin, sock, name2) {
		t.Fatalf("expected tmux session %q to remain alive with KeepOnClose=true", name2)
	}
}

func TestWrapShellExternalKillTearsDownInner(t *testing.T) {
	tmuxBin, sock := requireTmux(t)

	innerWake := make(chan struct{}, 1)
	inner := newFakeRemoteShell(func() {
		select {
		case innerWake <- struct{}{}:
		default:
		}
	})
	sess, err := WrapShell(inner, innerWake, Options{
		TmuxPath:      tmuxBin,
		SocketName:    sock,
		Prefix:        "motty",
		Name:          "kill-test",
		Cols:          80,
		Rows:          24,
		HideStatusBar: true,
	})
	if err != nil {
		t.Fatalf("WrapShell failed: %v", err)
	}
	defer sess.Close()

	// Kill the tmux session externally (as a user or AI script might).
	tmuxOutput(t, tmuxBin, sock, "kill-session", "-t", "="+sess.TmuxSession())

	select {
	case <-sess.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for sess.Done() after external kill-session")
	}
	select {
	case <-inner.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("expected inner shell to be closed when tmux session is killed")
	}
}

func TestWrapShellFailureLeavesInnerUntouched(t *testing.T) {
	innerWake := make(chan struct{}, 1)
	inner := newFakeRemoteShell(func() {
		select {
		case innerWake <- struct{}{}:
		default:
		}
	})
	inner.pushOutput("STILL_HERE")

	_, err := WrapShell(inner, innerWake, Options{
		TmuxPath: "/nonexistent/path/to/tmux",
		Name:     "fail-test",
		Cols:     80,
		Rows:     24,
	})
	if err == nil {
		t.Fatal("expected WrapShell to fail with invalid TmuxPath")
	}
	select {
	case <-inner.Done():
		t.Fatal("inner shell should not have been closed on WrapShell failure")
	default:
	}
	if got := string(inner.Drain(nil)); got != "STILL_HERE" {
		t.Fatalf("inner output after failed wrap = %q, want %q", got, "STILL_HERE")
	}
}

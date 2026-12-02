//go:build !windows

package tmuxwrap

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vivaui/viva/leaks"
	"golang.org/x/sys/unix"

	"motty/internal/localshell"
	"motty/internal/shellkind"
	"motty/internal/termsize"
)

const (
	tmuxCommandTimeout = 5 * time.Second
	bridgeAcceptWait   = 5 * time.Second
	maxNameCollisions  = 256
)

var liveTmuxSessions = leaks.New("tmux sessions")

// Supported reports whether local tmux wrapping is supported on this platform.
func Supported() bool { return true }

// standardTmuxPaths covers Homebrew (Apple Silicon & Intel), MacPorts, Nix, and
// system paths because macOS apps launched from Finder/Dock inherit a minimal PATH.
var standardTmuxPaths = []string{
	"/opt/homebrew/bin/tmux",
	"/usr/local/bin/tmux",
	"/opt/local/bin/tmux",
	"/usr/bin/tmux",
	"/run/current-system/sw/bin/tmux",
}

// FindTmux locates the tmux binary and verifies it by querying `tmux -V`.
func FindTmux(customPath string) (string, string, error) {
	path, err := resolveTmuxBinary(customPath)
	if err != nil {
		return "", "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-V")
	cmd.Env = cleanTmuxEnv(os.Environ())
	out, err := cmd.CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if detail != "" {
			return "", "", fmt.Errorf("tmux -V failed: %s (%w)", detail, err)
		}
		return "", "", fmt.Errorf("tmux -V failed: %w", err)
	}
	return path, strings.TrimSpace(string(out)), nil
}

func resolveTmuxBinary(customPath string) (string, error) {
	trimmed := strings.TrimSpace(customPath)
	if trimmed != "" {
		expanded := expandHome(trimmed)
		if isExecutableFile(expanded) {
			return expanded, nil
		}
		if found, err := exec.LookPath(expanded); err == nil {
			return found, nil
		}
		return "", fmt.Errorf("tmux not found at %q", trimmed)
	}
	if found, err := exec.LookPath("tmux"); err == nil {
		return found, nil
	}
	for _, candidate := range standardTmuxPaths {
		if isExecutableFile(candidate) {
			return candidate, nil
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		nixCandidate := filepath.Join(home, ".nix-profile", "bin", "tmux")
		if isExecutableFile(nixCandidate) {
			return nixCandidate, nil
		}
	}
	return "", errors.New("tmux binary not found in PATH or standard macOS locations")
}

func expandHome(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if path == "~" {
				return home
			}
			return filepath.Join(home, path[2:])
		}
	}
	return path
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	return info.Mode().Perm()&0o111 != 0
}

// Session is a Motty Shell whose interactive terminal is hosted inside a local
// tmux session. Motty attaches to the tmux session as a client, while external
// tools and AI agents can inspect or drive the same session via tmux commands.
type Session struct {
	tmuxBin     string
	socketName  string
	sessionName string
	sessionID   string
	keepOnClose bool
	isBridged   bool

	attach *localshell.Shell
	inner  Shell
	notify func()

	cancel     context.CancelFunc
	bridgeConn *net.UnixConn

	done chan struct{}

	mu      sync.Mutex
	closed  bool
	exitErr error
}

// TmuxSession returns the human-readable local tmux session name.
func (s *Session) TmuxSession() string { return s.sessionName }

// TmuxSessionID returns tmux's immutable session identifier (for example "$3").
func (s *Session) TmuxSessionID() string { return s.sessionID }

// IsSlowClose tells workbench to close the session off the window thread
// because tearing down tmux and an inner SSH channel may touch subprocesses or network.
func (s *Session) IsSlowClose() bool { return true }

// Drain appends buffered output from the attached tmux client to dst.
func (s *Session) Drain(dst []byte) []byte { return s.attach.Drain(dst) }

// WatchOutput hands output wakes from the attached tmux client to fn until
// called with nil.
func (s *Session) WatchOutput(fn func()) { s.attach.WatchOutput(fn) }

// Write sends input to the attached tmux client.
func (s *Session) Write(p []byte) bool { return s.attach.Write(p) }

// Resize updates the attached tmux client PTY size, which propagates through
// tmux to the pane process (and over the bridge to any inner remote Shell).
func (s *Session) Resize(size termsize.Size) { s.attach.Resize(size) }

// Done closes once the attached tmux session ends and teardown completes.
func (s *Session) Done() <-chan struct{} { return s.done }

// Err returns the session's exit error after Done closes.
func (s *Session) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exitErr
}

// X11Err forwards X11 setup notes from an underlying SSH shell when present.
func (s *Session) X11Err() error {
	if s.inner == nil {
		return nil
	}
	if reporter, ok := s.inner.(interface{ X11Err() error }); ok {
		return reporter.X11Err()
	}
	return nil
}

// AgentForwardNote forwards SSH agent notes from an underlying SSH shell when present.
func (s *Session) AgentForwardNote() string {
	if s.inner == nil {
		return ""
	}
	if noter, ok := s.inner.(interface{ AgentForwardNote() string }); ok {
		return noter.AgentForwardNote()
	}
	return ""
}

// Kind forwards shell family classification from an underlying shell when present.
func (s *Session) Kind() shellkind.Kind {
	if s.inner != nil {
		if kinder, ok := s.inner.(interface{ Kind() shellkind.Kind }); ok {
			return kinder.Kind()
		}
	}
	return shellkind.Unknown
}

// SetKind forwards shell family classification to an underlying shell when present.
func (s *Session) SetKind(kind shellkind.Kind) {
	if s.inner == nil {
		return
	}
	if setter, ok := s.inner.(interface{ SetKind(shellkind.Kind) }); ok {
		setter.SetKind(kind)
	}
}

// Close detaches Motty, tears down any bridge/inner shell, and kills the local
// tmux session unless KeepOnClose is set on a local shell session.
func (s *Session) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()

	liveTmuxSessions.Release()
	if s.cancel != nil {
		s.cancel()
	}
	if s.attach != nil {
		s.attach.Close()
	}
	if s.bridgeConn != nil {
		_ = s.bridgeConn.Close()
	}
	if s.inner != nil {
		s.inner.Close()
	}
	if s.isBridged || !s.keepOnClose {
		killTmuxSession(s.tmuxBin, s.socketName, s.sessionID)
	}
}

func (s *Session) wake() {
	if s.notify != nil {
		s.notify()
	}
}

// WrapShell hosts an already-opened in-process Shell (SSH, Telnet, Serial,
// Mosh) inside a new local tmux session and attaches Motty to that tmux
// session. If WrapShell returns an error, inner is left untouched and unclosed
// so the caller can fall back to using inner directly.
func WrapShell(inner Shell, innerWake <-chan struct{}, opts Options) (*Session, error) {
	if inner == nil {
		return nil, errors.New("tmuxwrap: nil inner shell")
	}
	tmuxBin, err := resolveTmuxBinary(opts.TmuxPath)
	if err != nil {
		return nil, err
	}
	bridgeCmd, err := resolveBridgeArgs(opts.BridgeArgs)
	if err != nil {
		return nil, err
	}

	listener, sockPath, err := listenPrivateSocket()
	if err != nil {
		return nil, err
	}
	cleanupSocket := func() {
		_ = listener.Close()
		_ = os.Remove(sockPath)
	}

	token, err := randomHex(16)
	if err != nil {
		cleanupSocket()
		return nil, err
	}

	paneArgs := append(append([]string(nil), bridgeCmd...), sockPath)
	env := []string{
		envBridgeToken + "=" + token,
		"TERM=xterm-256color",
		"COLORTERM=truecolor",
	}
	sessionName, sessionID, err := createTmuxSession(tmuxBin, opts, env, paneArgs)
	if err != nil {
		cleanupSocket()
		return nil, err
	}
	cleanupSession := func() {
		cleanupSocket()
		killTmuxSession(tmuxBin, opts.SocketName, sessionID)
	}

	configureTmuxSession(tmuxBin, opts.SocketName, sessionID, opts)

	bridgeConn, err := acceptBridge(listener, token, bridgeAcceptWait)
	cleanupSocket() // unlink immediately after accept so no second client can connect
	if err != nil {
		killTmuxSession(tmuxBin, opts.SocketName, sessionID)
		return nil, err
	}

	attach, err := startAttachClient(tmuxBin, opts.SocketName, sessionID, opts)
	if err != nil {
		_ = bridgeConn.Close()
		cleanupSession()
		return nil, err
	}

	ctx, cancel := context.WithCancel(context.Background())
	session := &Session{
		tmuxBin:     tmuxBin,
		socketName:  opts.SocketName,
		sessionName: sessionName,
		sessionID:   sessionID,
		keepOnClose: false,
		isBridged:   true,
		attach:      attach,
		inner:       inner,
		notify:      opts.Notify,
		cancel:      cancel,
		bridgeConn:  bridgeConn,
		done:        make(chan struct{}),
	}
	liveTmuxSessions.Acquire()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		session.pumpInnerToBridge(ctx, innerWake)
	}()
	go func() {
		defer wg.Done()
		session.pumpBridgeToInner(ctx)
	}()
	go session.watchBridged(&wg)

	return session, nil
}

// StartLocal starts a local shell directly as the pane process of a new local
// tmux session (no bridge subprocess needed) and attaches Motty to it.
func StartLocal(program string, args []string, opts Options) (*Session, error) {
	tmuxBin, err := resolveTmuxBinary(opts.TmuxPath)
	if err != nil {
		return nil, err
	}
	if program == "" {
		program = os.Getenv("SHELL")
		if program == "" {
			program = "/bin/sh"
		}
	}
	if args == nil {
		args = []string{"-l"}
	}
	paneArgs := append([]string{program}, args...)
	env := make([]string, 0, len(opts.Env)+3)
	env = append(env, "COLORTERM=truecolor")
	for _, kv := range opts.Env {
		if strings.HasPrefix(kv, "TMUX=") || strings.HasPrefix(kv, "TMUX_PANE=") {
			continue
		}
		if strings.Contains(kv, "=") {
			env = append(env, kv)
		}
	}
	if !hasUTF8Locale(os.Environ()) && !hasUTF8Locale(env) {
		env = append(env, "LC_CTYPE=UTF-8")
	}

	sessionName, sessionID, err := createTmuxSession(tmuxBin, opts, env, paneArgs)
	if err != nil {
		return nil, err
	}
	configureTmuxSession(tmuxBin, opts.SocketName, sessionID, opts)

	attach, err := startAttachClient(tmuxBin, opts.SocketName, sessionID, opts)
	if err != nil {
		killTmuxSession(tmuxBin, opts.SocketName, sessionID)
		return nil, err
	}

	session := &Session{
		tmuxBin:     tmuxBin,
		socketName:  opts.SocketName,
		sessionName: sessionName,
		sessionID:   sessionID,
		keepOnClose: opts.KeepOnClose,
		isBridged:   false,
		attach:      attach,
		notify:      opts.Notify,
		done:        make(chan struct{}),
	}
	liveTmuxSessions.Acquire()
	go session.watchLocal()
	return session, nil
}

func (s *Session) pumpInnerToBridge(ctx context.Context, innerWake <-chan struct{}) {
	defer func() {
		_ = s.bridgeConn.CloseWrite()
	}()
	var buf []byte
	for {
		buf = s.inner.Drain(buf[:0])
		if len(buf) > 0 {
			if err := writeDataChunks(s.bridgeConn, buf); err != nil {
				return
			}
			continue
		}
		select {
		case <-innerWake:
		case <-s.inner.Done():
			buf = s.inner.Drain(buf[:0])
			if len(buf) > 0 {
				_ = writeDataChunks(s.bridgeConn, buf)
			}
			var code [4]byte
			binary.BigEndian.PutUint32(code[:], uint32(int32(exitCodeOf(s.inner.Err()))))
			_ = writeFrame(s.bridgeConn, frameExit, code[:])
			return
		case <-ctx.Done():
			return
		}
	}
}

func writeDataChunks(w io.Writer, data []byte) error {
	for len(data) > 0 {
		chunk := data
		if len(chunk) > maxFramePayload {
			chunk = data[:maxFramePayload]
		}
		if err := writeFrame(w, frameData, chunk); err != nil {
			return err
		}
		data = data[len(chunk):]
	}
	return nil
}

func (s *Session) pumpBridgeToInner(ctx context.Context) {
	for {
		kind, payload, err := readFrame(s.bridgeConn)
		if err != nil {
			if ctx.Err() == nil {
				// The tmux pane ended or was killed externally: tear down the
				// inner shell so it does not linger in the background.
				s.cancel()
				s.inner.Close()
			}
			return
		}
		switch kind {
		case frameData:
			if len(payload) > 0 {
				s.inner.Write(payload)
			}
		case frameResize:
			if size, ok := decodeResize(payload); ok && size.Cols > 0 && size.Rows > 0 {
				s.inner.Resize(size)
			}
		}
	}
}

func (s *Session) watchBridged(wg *sync.WaitGroup) {
	<-s.attach.Done()
	// Motty's attached client ended (either because the remote shell exited
	// and closed the tmux pane, tmux was killed externally, or the user
	// detached/closed). Clean up the bridge and inner shell so no orphan stays.
	s.cancel()
	_ = s.bridgeConn.Close()
	s.inner.Close()
	killTmuxSession(s.tmuxBin, s.socketName, s.sessionID)
	wg.Wait()

	var err error
	select {
	case <-s.inner.Done():
		err = s.inner.Err()
	default:
	}
	if err == nil {
		err = s.attach.Err()
	}
	s.mu.Lock()
	s.exitErr = err
	s.mu.Unlock()
	close(s.done)
	s.wake()
}

func (s *Session) watchLocal() {
	<-s.attach.Done()
	err := s.attach.Err()
	s.mu.Lock()
	s.exitErr = err
	s.mu.Unlock()
	close(s.done)
	s.wake()
}

func resolveBridgeArgs(override []string) ([]string, error) {
	if len(override) > 0 {
		return override, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("tmuxwrap: locate motty executable: %w", err)
	}
	return []string{exe, BridgeCommand}, nil
}

func createTmuxSession(tmuxBin string, opts Options, env []string, paneArgs []string) (string, string, error) {
	base := SanitizeSessionName(opts.Prefix, opts.Name)
	cols := max(opts.Cols, 1)
	rows := max(opts.Rows, 1)
	dir := opts.Dir
	if dir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			dir = home
		}
	}

	var lastErr error
	for attempt := 1; attempt <= maxNameCollisions; attempt++ {
		candidate := base
		if attempt > 1 {
			candidate = fmt.Sprintf("%s-%d", base, attempt)
		}
		args := tmuxBaseArgs(opts.SocketName)
		args = append(args,
			"new-session", "-d",
			"-P", "-F", "#{session_id}",
			"-s", candidate,
			"-x", strconv.Itoa(cols),
			"-y", strconv.Itoa(rows),
		)
		if dir != "" {
			args = append(args, "-c", dir)
		}
		for _, kv := range env {
			args = append(args, "-e", kv)
		}
		args = append(args, "--")
		args = append(args, paneArgs...)

		ctx, cancel := context.WithTimeout(context.Background(), tmuxCommandTimeout)
		cmd := exec.CommandContext(ctx, tmuxBin, args...)
		cmd.Env = cleanTmuxEnv(os.Environ())
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		cancel()
		if err == nil {
			sid := strings.TrimSpace(stdout.String())
			if sid == "" {
				sid = "=" + candidate
			}
			return candidate, sid, nil
		}
		errText := strings.TrimSpace(stderr.String())
		if strings.Contains(errText, "duplicate session") {
			lastErr = fmt.Errorf("tmux duplicate session %q", candidate)
			continue
		}
		if errText != "" {
			return "", "", fmt.Errorf("tmux new-session: %s (%w)", errText, err)
		}
		return "", "", fmt.Errorf("tmux new-session: %w", err)
	}
	return "", "", fmt.Errorf("tmux new-session: could not allocate unique session name: %w", lastErr)
}

func configureTmuxSession(tmuxBin, socketName, sessionID string, opts Options) {
	args := tmuxBaseArgs(socketName)
	appendCmd := func(first bool, cmdArgs ...string) {
		if !first {
			args = append(args, ";")
		}
		args = append(args, cmdArgs...)
	}
	appendCmd(true, "set-option", "-w", "-t", sessionID, "remain-on-exit", "off")
	if opts.HideStatusBar {
		appendCmd(false, "set-option", "-t", sessionID, "status", "off")
	} else {
		appendCmd(false, "set-option", "-t", sessionID, "status", "on")
	}
	if opts.EnableMouse {
		appendCmd(false, "set-option", "-t", sessionID, "mouse", "on")
	} else {
		appendCmd(false, "set-option", "-t", sessionID, "mouse", "off")
	}
	if len(opts.Metadata) > 0 {
		keys := make([]string, 0, len(opts.Metadata))
		for k := range opts.Metadata {
			if strings.HasPrefix(k, "@") {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			appendCmd(false, "set-option", "-t", sessionID, k, opts.Metadata[k])
		}
	}
	runTmuxQuiet(tmuxBin, args)

	// allow-passthrough requires tmux 3.3+, so set it separately as best-effort.
	passArgs := append(tmuxBaseArgs(socketName), "set-option", "-p", "-t", sessionID, "allow-passthrough", "on")
	runTmuxQuiet(tmuxBin, passArgs)
}

func startAttachClient(tmuxBin, socketName, sessionID string, opts Options) (*localshell.Shell, error) {
	// Use /usr/bin/env -u TMUX -u TMUX_PANE so attaching succeeds even when
	// Motty itself was launched from inside an existing tmux session.
	args := []string{"-u", "TMUX", "-u", "TMUX_PANE", tmuxBin}
	args = append(args, tmuxBaseArgs(socketName)...)
	args = append(args, "attach-session", "-t", sessionID)
	return localshell.Start(localshell.Config{
		Shell:       "/usr/bin/env",
		Args:        args,
		Cols:        opts.Cols,
		Rows:        opts.Rows,
		PixelWidth:  opts.PixelWidth,
		PixelHeight: opts.PixelHeight,
		Dir:         opts.Dir,
		Notify:      opts.Notify,
	})
}

func killTmuxSession(tmuxBin, socketName, sessionID string) {
	if tmuxBin == "" || sessionID == "" {
		return
	}
	args := append(tmuxBaseArgs(socketName), "kill-session", "-t", sessionID)
	runTmuxQuiet(tmuxBin, args)
}

func runTmuxQuiet(tmuxBin string, args []string) {
	ctx, cancel := context.WithTimeout(context.Background(), tmuxCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, tmuxBin, args...)
	cmd.Env = cleanTmuxEnv(os.Environ())
	_ = cmd.Run()
}

func tmuxBaseArgs(socketName string) []string {
	if socketName == "" {
		return nil
	}
	return []string{"-L", socketName}
}

func cleanTmuxEnv(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		if strings.HasPrefix(kv, "TMUX=") || strings.HasPrefix(kv, "TMUX_PANE=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func hasUTF8Locale(environ []string) bool {
	for _, kv := range environ {
		if strings.HasPrefix(kv, "LC_ALL=") || strings.HasPrefix(kv, "LC_CTYPE=") || strings.HasPrefix(kv, "LANG=") {
			lower := strings.ToLower(kv)
			if strings.Contains(lower, "utf-8") || strings.Contains(lower, "utf8") {
				return true
			}
		}
	}
	return false
}

func listenPrivateSocket() (*net.UnixListener, string, error) {
	dir, err := ensureSocketDir()
	if err != nil {
		return nil, "", err
	}
	id, err := randomHex(8)
	if err != nil {
		return nil, "", err
	}
	sockPath := filepath.Join(dir, "b-"+id+".sock")
	_ = os.Remove(sockPath)
	addr := &net.UnixAddr{Name: sockPath, Net: "unix"}
	listener, err := net.ListenUnix("unix", addr)
	if err != nil {
		return nil, "", fmt.Errorf("tmuxwrap: listen bridge socket: %w", err)
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		_ = listener.Close()
		_ = os.Remove(sockPath)
		return nil, "", fmt.Errorf("tmuxwrap: chmod bridge socket: %w", err)
	}
	return listener, sockPath, nil
}

func ensureSocketDir() (string, error) {
	uid := os.Getuid()
	// Prefer /tmp/motty-tmux-<uid> so the Unix domain socket path stays well
	// under macOS's 104-byte sockaddr_un.sun_path limit.
	dir := filepath.Join("/tmp", fmt.Sprintf("motty-tmux-%d", uid))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("tmuxwrap: create socket dir: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", fmt.Errorf("tmuxwrap: stat socket dir: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("tmuxwrap: socket dir %q is not a regular directory", dir)
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && int(stat.Uid) != uid {
		return "", fmt.Errorf("tmuxwrap: socket dir %q is owned by uid %d", dir, stat.Uid)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", fmt.Errorf("tmuxwrap: chmod socket dir: %w", err)
	}
	return dir, nil
}

func acceptBridge(listener *net.UnixListener, expectedToken string, timeout time.Duration) (*net.UnixConn, error) {
	deadline := time.Now().Add(timeout)
	if err := listener.SetDeadline(deadline); err != nil {
		return nil, err
	}
	conn, err := listener.AcceptUnix()
	if err != nil {
		return nil, fmt.Errorf("tmuxwrap: bridge did not connect: %w", err)
	}
	if err := conn.SetReadDeadline(deadline); err != nil {
		_ = conn.Close()
		return nil, err
	}
	kind, payload, err := readFrame(conn)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("tmuxwrap: bridge handshake failed: %w", err)
	}
	if kind != frameHello || subtle.ConstantTimeCompare(payload, []byte(expectedToken)) != 1 {
		_ = conn.Close()
		return nil, errors.New("tmuxwrap: bridge handshake rejected")
	}
	_ = conn.SetReadDeadline(time.Time{})
	return conn, nil
}

func randomHex(nBytes int) (string, error) {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// RunBridge executes the internal `motty tmux-bridge <socket>` process inside
// a local tmux pane, relaying raw TTY bytes and SIGWINCH size changes between
// tmux's pane PTY and Motty's in-process Shell over the private Unix socket.
func RunBridge(args []string) int {
	if len(args) != 1 || args[0] == "" {
		fmt.Fprintln(os.Stderr, "usage: motty tmux-bridge <socket-path>")
		return 2
	}
	sockPath := args[0]
	token := os.Getenv(envBridgeToken)
	if token == "" {
		fmt.Fprintln(os.Stderr, "motty tmux-bridge: missing session token")
		return 2
	}

	fd := int(os.Stdin.Fd())
	restore, _ := makeRawTerminal(fd)
	if restore != nil {
		defer restore()
	}

	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		fmt.Fprintf(os.Stderr, "motty tmux-bridge: dial %s: %v\n", sockPath, err)
		return 1
	}
	defer conn.Close()

	var writeMu sync.Mutex
	sendFrame := func(kind byte, payload []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return writeFrame(conn, kind, payload)
	}

	if err := sendFrame(frameHello, []byte(token)); err != nil {
		return 1
	}

	sendCurrentSize := func() {
		if size, ok := getTTYSize(fd); ok {
			encoded := encodeResize(size)
			_ = sendFrame(frameResize, encoded[:])
		}
	}
	sendCurrentSize()

	stopCh := make(chan struct{})
	var stopOnce sync.Once
	stop := func() { stopOnce.Do(func() { close(stopCh) }) }

	winchCh := make(chan os.Signal, 4)
	signal.Notify(winchCh, syscall.SIGWINCH)
	defer signal.Stop(winchCh)

	termCh := make(chan os.Signal, 2)
	signal.Notify(termCh, syscall.SIGHUP, syscall.SIGTERM)
	defer signal.Stop(termCh)

	go func() {
		for {
			select {
			case <-winchCh:
				sendCurrentSize()
			case <-termCh:
				stop()
				_ = conn.Close()
				return
			case <-stopCh:
				return
			}
		}
	}()

	// Stdin (tmux pane input from Motty or external `tmux send-keys`) -> socket.
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, readErr := os.Stdin.Read(buf)
			if n > 0 {
				if err := sendFrame(frameData, buf[:n]); err != nil {
					stop()
					return
				}
			}
			if readErr != nil {
				stop()
				_ = conn.CloseWrite()
				return
			}
		}
	}()

	// Socket (remote Shell output) -> stdout (tmux pane screen).
	exitCode := 0
	for {
		kind, payload, readErr := readFrame(conn)
		if readErr != nil {
			break
		}
		switch kind {
		case frameData:
			if len(payload) > 0 {
				if err := writeFull(os.Stdout, payload); err != nil {
					stop()
					return 1
				}
			}
		case frameExit:
			if len(payload) == 4 {
				exitCode = int(int32(binary.BigEndian.Uint32(payload)))
			}
			stop()
			return exitCode
		}
	}
	stop()
	return exitCode
}

func makeRawTerminal(fd int) (func(), error) {
	oldState, err := unix.IoctlGetTermios(fd, ioctlReadTermios)
	if err != nil {
		return nil, err
	}
	raw := *oldState
	// POSIX cfmakeraw: pass all bytes transparently (Ctrl-C, Ctrl-D, Ctrl-Z,
	// escape sequences, binary transfers) directly to the remote PTY.
	raw.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON
	raw.Oflag &^= unix.OPOST
	raw.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
	raw.Cflag &^= unix.CSIZE | unix.PARENB
	raw.Cflag |= unix.CS8
	raw.Cc[unix.VMIN] = 1
	raw.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(fd, ioctlWriteTermios, &raw); err != nil {
		return nil, err
	}
	return func() {
		_ = unix.IoctlSetTermios(fd, ioctlWriteTermios, oldState)
	}, nil
}

func getTTYSize(fd int) (termsize.Size, bool) {
	ws, err := unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ)
	if err != nil || ws.Col == 0 || ws.Row == 0 {
		return termsize.Size{}, false
	}
	return termsize.Size{
		Cols:        int(ws.Col),
		Rows:        int(ws.Row),
		PixelWidth:  int(ws.Xpixel),
		PixelHeight: int(ws.Ypixel),
	}, true
}

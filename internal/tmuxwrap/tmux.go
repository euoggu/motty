// Package tmuxwrap wraps Motty terminal sessions inside local tmux sessions so
// external tools and AI agents on the same machine can observe and interact
// with them through standard tmux commands while Motty keeps ownership of SSH
// authentication, SFTP, port forwarding, monitoring, and rendering.
package tmuxwrap

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"unicode"

	"motty/internal/termsize"
)

const (
	// BridgeCommand is the internal motty subcommand run inside a local tmux
	// pane to relay raw terminal bytes and window size changes between tmux
	// and an in-process Motty Shell (such as SSH, Telnet, Serial, or Mosh).
	BridgeCommand = "tmux-bridge"

	// DefaultPrefix is prepended to tmux session names created by Motty when
	// the user has not configured a custom prefix.
	DefaultPrefix = "motty"

	// envBridgeToken carries the per-session handshake secret into the tmux
	// pane environment so it is never exposed in argv/ps output.
	envBridgeToken = "MOTTY_TMUX_TOKEN"
)

// ErrUnsupported is returned on platforms where local tmux wrapping is not supported.
var ErrUnsupported = errors.New("tmuxwrap: local tmux is not supported on this platform")

// Shell is the subset of Motty's terminal shell contract needed to bridge a
// session into a local tmux pane.
type Shell interface {
	Drain(dst []byte) []byte
	Write(p []byte) bool
	Resize(size termsize.Size)
	Done() <-chan struct{}
	Err() error
	Close()
}

// Options controls how a local tmux session is created and attached.
type Options struct {
	// TmuxPath optionally overrides automatic tmux binary discovery.
	TmuxPath string
	// SocketName optionally selects a dedicated tmux server (-L). Empty uses
	// the user's default tmux server so plain `tmux ls` sees Motty sessions.
	SocketName string
	// Prefix is prepended to the tmux session name. Empty uses DefaultPrefix.
	Prefix string
	// Name is the human label (host label, address, or "local") sanitized into
	// the tmux session name.
	Name string
	// Metadata sets tmux user options (keys starting with "@") on the session.
	Metadata map[string]string
	// Dir is the initial working directory for the tmux session / local shell.
	Dir string
	// Env holds extra KEY=VALUE variables for a local shell inside tmux.
	Env []string
	// Cols, Rows, PixelWidth, PixelHeight describe the initial terminal size.
	Cols, Rows              int
	PixelWidth, PixelHeight int
	// HideStatusBar sets `status off` on the created session so Motty's own
	// tabs stay clean without a second status bar.
	HideStatusBar bool
	// EnableMouse sets `mouse on` on the created session so mouse wheel scroll
	// works smoothly inside Motty.
	EnableMouse bool
	// KeepOnClose leaves a local tmux session running detached when Close is
	// called instead of killing it. Ignored for bridged remote sessions, whose
	// transport lives inside Motty.
	KeepOnClose bool
	// Notify wakes the owner when output arrives or the session ends.
	Notify func()
	// BridgeArgs optionally overrides the command run inside tmux to bridge a
	// remote Shell. Nil uses [os.Executable(), BridgeCommand].
	BridgeArgs []string
}

// NotifySwitch is a concurrency-safe indirection for a Shell's Notify callback.
// Callers pass Notify to an inner Shell before attempting WrapShell; if tmux
// wrapping fails, Set switches notifications directly to the fallback owner.
type NotifySwitch struct {
	mu sync.RWMutex
	fn func()
}

// NewNotifySwitch creates a NotifySwitch initially forwarding to fn.
func NewNotifySwitch(fn func()) *NotifySwitch {
	return &NotifySwitch{fn: fn}
}

// Notify invokes the current target callback if non-nil.
func (s *NotifySwitch) Notify() {
	s.mu.RLock()
	fn := s.fn
	s.mu.RUnlock()
	if fn != nil {
		fn()
	}
}

// Set replaces the target callback.
func (s *NotifySwitch) Set(fn func()) {
	s.mu.Lock()
	s.fn = fn
	s.mu.Unlock()
}

// SanitizeSessionName builds a valid tmux session name free of tmux target
// delimiters ('.' and ':'), whitespace, and control characters.
func SanitizeSessionName(prefix, name string) string {
	cleanPrefix := sanitizeToken(prefix, 24)
	if cleanPrefix == "" {
		cleanPrefix = DefaultPrefix
	}
	cleanName := sanitizeToken(name, 48)
	if cleanName == "" {
		cleanName = "session"
	}
	return cleanPrefix + "-" + cleanName
}

func sanitizeToken(raw string, maxRunes int) string {
	var b strings.Builder
	b.Grow(len(raw))
	lastDash := false
	written := 0
	for _, r := range strings.TrimSpace(raw) {
		if written >= maxRunes {
			break
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			b.WriteRune(r)
			lastDash = false
			written++
			continue
		}
		if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
			written++
		}
	}
	return strings.Trim(b.String(), "-")
}

// AttachCommand returns a copy-pasteable shell command to attach to sessionName.
func AttachCommand(sessionName string) string {
	target := "=" + sessionName
	if isShellSafe(target) {
		return "tmux attach-session -t " + target
	}
	return "tmux attach-session -t " + shellSingleQuote(target)
}

func isShellSafe(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-', r == '_', r == '=', r == '@':
		default:
			return false
		}
	}
	return true
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Wire protocol between Motty and `motty tmux-bridge` over the private Unix
// domain socket: 1-byte frame type + 4-byte big-endian payload length + payload.
const (
	frameHello  byte = 1
	frameData   byte = 2
	frameResize byte = 3
	frameExit   byte = 4

	maxFramePayload = 1 << 20 // 1 MiB safety cap
)

func writeFrame(w io.Writer, kind byte, payload []byte) error {
	var header [5]byte
	header[0] = kind
	binary.BigEndian.PutUint32(header[1:], uint32(len(payload)))
	if err := writeFull(w, header[:]); err != nil {
		return err
	}
	if len(payload) == 0 {
		return nil
	}
	return writeFull(w, payload)
}

func readFrame(r io.Reader) (byte, []byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return 0, nil, err
	}
	length := binary.BigEndian.Uint32(header[1:])
	if length > maxFramePayload {
		return 0, nil, fmt.Errorf("tmuxwrap: frame too large (%d bytes)", length)
	}
	if length == 0 {
		return header[0], nil, nil
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	return header[0], payload, nil
}

func writeFull(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		p = p[n:]
	}
	return nil
}

func encodeResize(size termsize.Size) [8]byte {
	var payload [8]byte
	binary.BigEndian.PutUint16(payload[0:2], clampU16(size.Cols))
	binary.BigEndian.PutUint16(payload[2:4], clampU16(size.Rows))
	binary.BigEndian.PutUint16(payload[4:6], clampU16(size.PixelWidth))
	binary.BigEndian.PutUint16(payload[6:8], clampU16(size.PixelHeight))
	return payload
}

func decodeResize(payload []byte) (termsize.Size, bool) {
	if len(payload) != 8 {
		return termsize.Size{}, false
	}
	return termsize.Size{
		Cols:        int(binary.BigEndian.Uint16(payload[0:2])),
		Rows:        int(binary.BigEndian.Uint16(payload[2:4])),
		PixelWidth:  int(binary.BigEndian.Uint16(payload[4:6])),
		PixelHeight: int(binary.BigEndian.Uint16(payload[6:8])),
	}, true
}

func clampU16(v int) uint16 {
	if v < 0 {
		return 0
	}
	if v > 65535 {
		return 65535
	}
	return uint16(v)
}

func exitCodeOf(err error) int {
	if err == nil {
		return 0
	}
	var coded interface{ ExitStatus() int }
	if errors.As(err, &coded) {
		return coded.ExitStatus()
	}
	return 1
}

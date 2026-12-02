//go:build windows

package tmuxwrap

import (
	"motty/internal/shellkind"
	"motty/internal/termsize"
)

// Supported reports whether local tmux wrapping is supported on this platform.
func Supported() bool { return false }

// FindTmux is unsupported on Windows.
func FindTmux(string) (string, string, error) { return "", "", ErrUnsupported }

// Session is a stub on Windows.
type Session struct{}

func (*Session) Drain(dst []byte) []byte  { return dst }
func (*Session) WatchOutput(func())       {}
func (*Session) Write([]byte) bool        { return false }
func (*Session) Resize(termsize.Size)     {}
func (*Session) Done() <-chan struct{}    { ch := make(chan struct{}); close(ch); return ch }
func (*Session) Err() error               { return ErrUnsupported }
func (*Session) Close()                   {}
func (*Session) TmuxSession() string      { return "" }
func (*Session) IsSlowClose() bool        { return false }
func (*Session) X11Err() error            { return nil }
func (*Session) AgentForwardNote() string { return "" }
func (*Session) Kind() shellkind.Kind     { return shellkind.Unknown }
func (*Session) SetKind(shellkind.Kind)   {}

// WrapShell is unsupported on Windows.
func WrapShell(Shell, <-chan struct{}, Options) (*Session, error) { return nil, ErrUnsupported }

// StartLocal is unsupported on Windows.
func StartLocal(string, []string, Options) (*Session, error) { return nil, ErrUnsupported }

// RunBridge is unsupported on Windows.
func RunBridge([]string) int { return 2 }

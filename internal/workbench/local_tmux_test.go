package workbench

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/vivaui/viva/app"
	"github.com/vivaui/viva/gfx"

	"motty/internal/sshconn"
	"motty/internal/tmuxwrap"
)

func TestLocalTmuxSettingsPersistAcrossRestart(t *testing.T) {
	prev := localTmuxSupported
	localTmuxSupported = true
	t.Cleanup(func() { localTmuxSupported = prev })

	options := freshOptions(t)
	state := newTestState(t, options)
	state.localTmux.probeFn = func(string) (string, string, error) {
		return "/opt/homebrew/bin/tmux", "tmux 3.6a", nil
	}

	state.Click(hitSettings)
	state.selectSettingsCategory(settingsTerminal)

	// Toggle switches via settings click handler.
	if !state.clickLocalTmuxSettings(hitSettingsLocalTmuxEnable) {
		t.Fatal("enable toggle click was not handled")
	}
	if !state.clickLocalTmuxSettings(hitSettingsLocalTmuxHideStatus) {
		t.Fatal("hide status toggle click was not handled")
	}
	if !state.clickLocalTmuxSettings(hitSettingsLocalTmuxMouse) {
		t.Fatal("mouse toggle click was not handled")
	}
	if !state.clickLocalTmuxSettings(hitSettingsLocalTmuxKeepLocal) {
		t.Fatal("keep local toggle click was not handled")
	}
	state.localTmux.scope = localTmuxScopeSSH
	state.save()

	// Edit prefix & custom binary path via text input handlers.
	prefixInput := state.LocalTmuxInput(app.TextInputContext{ID: hitSettingsLocalTmuxPrefix})
	if prefixInput == nil || state.EditorFor(hitSettingsLocalTmuxPrefix) == nil {
		t.Fatal("tmux prefix field is not editable")
	}
	if _, err := prefixInput.OnEvent(app.TextEvent{Kind: app.TextInsert, Text: "ai"}); err != nil {
		t.Fatal(err)
	}
	pathInput := state.LocalTmuxInput(app.TextInputContext{ID: hitSettingsLocalTmuxPath})
	if pathInput == nil || state.EditorFor(hitSettingsLocalTmuxPath) == nil {
		t.Fatal("tmux path field is not editable")
	}
	if _, err := pathInput.OnEvent(app.TextEvent{Kind: app.TextInsert, Text: "/opt/homebrew/bin/tmux"}); err != nil {
		t.Fatal(err)
	}

	reopened := newTestState(t, options)
	if !reopened.localTmux.enabled {
		t.Fatal("expected localTmux.enabled to persist")
	}
	if reopened.localTmux.scope != localTmuxScopeSSH {
		t.Fatalf("restored scope = %v, want ssh", reopened.localTmux.scope)
	}
	if !reopened.localTmux.showStatus || !reopened.localTmux.mouseOff || !reopened.localTmux.keepLocal {
		t.Fatalf("restored flags = showStatus:%v mouseOff:%v keepLocal:%v", reopened.localTmux.showStatus, reopened.localTmux.mouseOff, reopened.localTmux.keepLocal)
	}
	if reopened.localTmux.prefix != "ai" || reopened.localTmux.prefixEditor.String() != "ai" {
		t.Fatalf("restored prefix = %q / editor %q", reopened.localTmux.prefix, reopened.localTmux.prefixEditor.String())
	}
	if reopened.localTmux.path != "/opt/homebrew/bin/tmux" || reopened.localTmux.pathEditor.String() != "/opt/homebrew/bin/tmux" {
		t.Fatalf("restored path = %q / editor %q", reopened.localTmux.path, reopened.localTmux.pathEditor.String())
	}

	// Verify Settings Search indexes the local tmux settings.
	foundTmux := false
	reopened.eachSettingsEntry(func(entry settingsEntry) {
		if entry.category == settingsTerminal && strings.Contains(strings.ToLower(entry.label+" "+entry.search), "tmux") {
			foundTmux = true
		}
	})
	if !foundTmux {
		t.Fatal("expected settings search index to include local tmux entries")
	}
}

func TestLocalTmuxPolicyAndHostOverridePersistence(t *testing.T) {
	prev := localTmuxSupported
	localTmuxSupported = true
	t.Cleanup(func() { localTmuxSupported = prev })

	options := freshOptions(t)
	state := newTestState(t, options)

	sshSess := &Session{HostID: 1, host: Host{ID: 1, Protocol: protocolSSH, Label: "prod"}}
	telnetSess := &Session{HostID: 2, host: Host{ID: 2, Protocol: protocolTelnet, Label: "router"}}
	localSess := &Session{HostID: localHostID, host: Host{ID: localHostID}}
	vncSess := &Session{HostID: 3, host: Host{ID: 3, Protocol: protocolVNC, Label: "desk"}}

	// Default off: nothing wraps.
	if state.shouldWrapLocalTmux(sshSess) || state.shouldWrapLocalTmux(localSess) {
		t.Fatal("expected wrapping off by default")
	}

	// Host override "Always" wraps even when global switch is off.
	sshSess.host.LocalTmux = localTmuxHostAlways
	if !state.shouldWrapLocalTmux(sshSess) {
		t.Fatal("expected host override Always to wrap when global is off")
	}

	// Global on with scope = all: wraps SSH, Telnet, Local, never Desktop.
	state.localTmux.enabled = true
	state.localTmux.scope = localTmuxScopeAll
	sshSess.host.LocalTmux = localTmuxHostFollow
	if !state.shouldWrapLocalTmux(sshSess) || !state.shouldWrapLocalTmux(telnetSess) || !state.shouldWrapLocalTmux(localSess) {
		t.Fatal("expected all terminal sessions to wrap under scope=all")
	}
	if state.shouldWrapLocalTmux(vncSess) {
		t.Fatal("desktop session must never wrap in tmux")
	}

	// Host override "Never" excludes host even when global is on.
	sshSess.host.LocalTmux = localTmuxHostNever
	if state.shouldWrapLocalTmux(sshSess) {
		t.Fatal("expected host override Never to exclude host")
	}
	sshSess.host.LocalTmux = localTmuxHostFollow

	// Scope = remote excludes local.
	state.localTmux.scope = localTmuxScopeRemote
	if state.shouldWrapLocalTmux(localSess) || !state.shouldWrapLocalTmux(telnetSess) || !state.shouldWrapLocalTmux(sshSess) {
		t.Fatal("unexpected scope=remote behavior")
	}

	// Scope = ssh excludes local and telnet.
	state.localTmux.scope = localTmuxScopeSSH
	if state.shouldWrapLocalTmux(localSess) || state.shouldWrapLocalTmux(telnetSess) || !state.shouldWrapLocalTmux(sshSess) {
		t.Fatal("unexpected scope=ssh behavior")
	}

	// Verify per-host LocalTmux survives host editor round-trip + persistence.
	var editor hostEditor
	editor.reset()
	editor.load(Host{ID: 9, Label: "web", Address: "10.0.0.9", Port: 22, User: "root", Protocol: protocolSSH, LocalTmux: localTmuxHostAlways})
	if !editor.advancedOpen {
		t.Fatal("expected Advanced section to auto-open when LocalTmux override is set")
	}
	built := editor.host(9)
	if built.LocalTmux != localTmuxHostAlways {
		t.Fatalf("editor.host().LocalTmux = %v, want Always", built.LocalTmux)
	}
	state.hosts = append(state.hosts, built)
	state.save()

	reopened := newTestState(t, options)
	var restored *Host
	for i := range reopened.hosts {
		if reopened.hosts[i].Label == "web" {
			restored = &reopened.hosts[i]
			break
		}
	}
	if restored == nil || restored.LocalTmux != localTmuxHostAlways {
		t.Fatalf("restored host LocalTmux = %+v, want Always", restored)
	}
}

func TestLocalTmuxFallbackKeepsSessionWorkingWhenTmuxMissing(t *testing.T) {
	prev := localTmuxSupported
	localTmuxSupported = true
	t.Cleanup(func() { localTmuxSupported = prev })

	world, options := newWorld(t)
	state := newTestState(t, options)
	state.localTmux.enabled = true
	state.localTmux.path = "/nonexistent/motty/tmux"

	conn := connect(t, state, world)
	conn.set(func(s *sshconn.Status) { s.Phase = sshconn.PhaseConnected })
	state.Wake()

	// Wait for the background openShell goroutine to finish fallback.
	session := &state.sessions[0]
	deadline := time.Now().Add(4 * time.Second)
	for session.term.shell == nil && time.Now().Before(deadline) {
		state.Wake()
		time.Sleep(15 * time.Millisecond)
	}
	if session.term.shell == nil {
		t.Fatal("expected fallback unwrapped shell to open when tmux is missing")
	}
	if session.tmuxSessionName() != "" {
		t.Fatalf("unexpected tmux session name on fallback: %q", session.tmuxSessionName())
	}

	// Verify warning was shown and remote output still flows through unwrapped shell.
	shell := conn.shell(t)
	shell.say("REMOTE_STILL_WORKS\r\n")
	state.Wake()
	screenText := session.term.screen.Text()
	if !strings.Contains(screenText, "tmux") || !strings.Contains(screenText, "REMOTE_STILL_WORKS") {
		t.Fatalf("expected tmux fallback warning and live remote output, got:\n%s", screenText)
	}
}

func TestLocalTmuxStartLocalAndMenuCopyWithRealTmux(t *testing.T) {
	if !tmuxwrap.Supported() {
		t.Skip("tmuxwrap unsupported on this platform")
	}
	tmuxBin, _, err := tmuxwrap.FindTmux("")
	if err != nil {
		t.Skipf("tmux unavailable: %v", err)
	}

	prev := localTmuxSupported
	localTmuxSupported = true
	t.Cleanup(func() { localTmuxSupported = prev })

	sock := "motty-wb-test-" + time.Now().Format("150405.000000000")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = exec.CommandContext(ctx, tmuxBin, "-L", sock, "kill-server").Run()
	})

	var copied string
	options := freshOptions(t)
	options.SetClipboardText = func(text string) error {
		copied = text
		return nil
	}
	state := newTestState(t, options)
	state.localTmux.enabled = true
	state.localTmux.path = tmuxBin
	state.localTmux.socketName = sock
	state.localTmux.prefix = "wb"
	state.localShell = "/bin/sh"

	state.openLocalTerminal()
	if len(state.sessions) == 0 {
		t.Fatal("expected local session to be created")
	}
	session := &state.sessions[0]
	deadline := time.Now().Add(5 * time.Second)
	for session.term.shell == nil && time.Now().Before(deadline) {
		state.Wake()
		time.Sleep(20 * time.Millisecond)
	}
	if session.term.shell == nil {
		t.Fatal("local tmux-wrapped shell failed to open")
	}
	tmuxName := session.tmuxSessionName()
	if !strings.HasPrefix(tmuxName, "wb-local") {
		t.Fatalf("tmuxSessionName() = %q, want prefix wb-local", tmuxName)
	}

	// Copy actions from menu helpers.
	state.copyTmuxSessionName(session)
	if copied != tmuxName {
		t.Fatalf("copied session name = %q, want %q", copied, tmuxName)
	}
	state.copyTmuxAttachCommand(session)
	if copied != tmuxwrap.AttachCommand(tmuxName) {
		t.Fatalf("copied attach command = %q, want %q", copied, tmuxwrap.AttachCommand(tmuxName))
	}

	// External AI sends a command into tmux -> Motty screen receives it!
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, tmuxBin, "-L", sock, "send-keys", "-t", "="+tmuxName+":", "echo WB_TMUX_AI_OK", "Enter")
	cmd.Env = filteredEnvWithoutTmux(os.Environ())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("tmux send-keys failed: %v (%s)", err, string(out))
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		state.Wake()
		if strings.Contains(session.term.screen.Text(), "WB_TMUX_AI_OK") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !strings.Contains(session.term.screen.Text(), "WB_TMUX_AI_OK") {
		t.Fatalf("expected Motty terminal screen to show WB_TMUX_AI_OK, got:\n%s", session.term.screen.Text())
	}

	// Close the session cleanly -> tmux session disappears.
	state.closeSession(session.ID)
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		check := exec.Command(tmuxBin, "-L", sock, "has-session", "-t", "="+tmuxName)
		check.Env = filteredEnvWithoutTmux(os.Environ())
		if check.Run() != nil {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("expected tmux session %q to be cleaned up when tab closed", tmuxName)
}

func TestLocalTmuxPaintsSettingsAndHostDialog(t *testing.T) {
	prev := localTmuxSupported
	localTmuxSupported = true
	t.Cleanup(func() { localTmuxSupported = prev })

	options := freshOptions(t)
	state := newTestState(t, options)
	state.localTmux.probeFn = func(string) (string, string, error) {
		return "/opt/homebrew/bin/tmux", "tmux 3.6a", nil
	}

	// Paint Settings -> Terminal and wait for async tmux probe to populate.
	state.Click(hitSettings)
	state.selectSettingsCategory(settingsTerminal)
	var texts []string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, texts = paintedTexts(state)
		joined := strings.Join(texts, "\n")
		if strings.Contains(joined, "Local tmux") && strings.Contains(joined, "/opt/homebrew/bin/tmux") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	joined := strings.Join(texts, "\n")
	if !strings.Contains(joined, "Local tmux") || !strings.Contains(joined, "Wrap sessions in local tmux") || !strings.Contains(joined, "/opt/homebrew/bin/tmux") {
		t.Fatalf("Settings -> Terminal did not paint local tmux controls:\n%s", joined)
	}

	// Paint Host Edit Dialog with Advanced section open.
	state.hosts = append(state.hosts, Host{ID: 1, Label: "srv", Address: "10.0.0.1", Port: 22, User: "root", Protocol: protocolSSH})
	state.openEditHostID(1)
	state.editor.advancedOpen = true
	var canvas gfx.Canvas
	state.Paint(&canvas, gfx.Size{Width: 1400, Height: 900})
	_, dialogTexts := paintedTexts(state)
	dialogJoined := strings.Join(dialogTexts, "\n")
	if !strings.Contains(dialogJoined, "Local tmux") {
		t.Fatalf("Host Edit Dialog Advanced section did not paint Local tmux field:\n%s", dialogJoined)
	}
}

func filteredEnvWithoutTmux(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		if strings.HasPrefix(kv, "TMUX=") || strings.HasPrefix(kv, "TMUX_PANE=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

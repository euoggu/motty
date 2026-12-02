package workbench

import (
	"fmt"
	"runtime"
	"strings"

	"github.com/vivaui/viva/app"
	"github.com/vivaui/viva/components"
	"github.com/vivaui/viva/gfx"
	"github.com/vivaui/viva/text"
	"github.com/vivaui/viva/ui"

	"motty/internal/sshconn"
	"motty/internal/termsize"
	"motty/internal/tmuxwrap"
)

// localTmuxSupported gates the macOS local tmux session wrapper UI and runtime.
// Tests can override this to exercise the UI on any host OS.
var localTmuxSupported = runtime.GOOS == "darwin"

// localTmuxScope selects which terminal sessions are wrapped when the global
// local tmux switch is enabled.
type localTmuxScope uint8

const (
	localTmuxScopeAll localTmuxScope = iota
	localTmuxScopeRemote
	localTmuxScopeSSH
)

func (scope localTmuxScope) String() string {
	switch scope {
	case localTmuxScopeRemote:
		return "remote"
	case localTmuxScopeSSH:
		return "ssh"
	default:
		return "all"
	}
}

func localTmuxScopeFromString(raw string) localTmuxScope {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "remote":
		return localTmuxScopeRemote
	case "ssh":
		return localTmuxScopeSSH
	default:
		return localTmuxScopeAll
	}
}

func savedLocalTmuxScope(scope localTmuxScope) string {
	if scope == localTmuxScopeAll {
		return ""
	}
	return scope.String()
}

// localTmuxHostMode overrides the global local tmux setting for one host.
type localTmuxHostMode uint8

const (
	localTmuxHostFollow localTmuxHostMode = iota
	localTmuxHostAlways
	localTmuxHostNever
)

func (mode localTmuxHostMode) saved() string {
	switch mode {
	case localTmuxHostAlways:
		return "on"
	case localTmuxHostNever:
		return "off"
	default:
		return ""
	}
}

func localTmuxHostModeFromString(raw string) localTmuxHostMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "on", "always", "true":
		return localTmuxHostAlways
	case "off", "never", "false":
		return localTmuxHostNever
	default:
		return localTmuxHostFollow
	}
}

type tmuxProbeResult struct {
	forPath string
	path    string
	version string
	err     error
}

// localTmuxState holds device-local macOS tmux settings and asynchronous
// binary-detection state (never runs subprocesses on the window thread).
type localTmuxState struct {
	enabled    bool
	scope      localTmuxScope
	showStatus bool
	mouseOff   bool
	keepLocal  bool
	prefix     string
	path       string

	prefixEditor text.Editor
	pathEditor   text.Editor

	// Optional test hooks.
	probeFn    func(customPath string) (string, string, error)
	socketName string
	bridgeArgs []string

	probed          bool
	probedPath      string
	probing         bool
	probeCh         chan tmuxProbeResult
	detectedPath    string
	detectedVersion string
	probeErr        error
}

var (
	hitSettingsLocalTmuxEnable     = tree.ID(settingsHits, "settings-local-tmux-enable")
	hitSettingsLocalTmuxHideStatus = tree.ID(settingsHits, "settings-local-tmux-hide-status")
	hitSettingsLocalTmuxMouse      = tree.ID(settingsHits, "settings-local-tmux-mouse")
	hitSettingsLocalTmuxKeepLocal  = tree.ID(settingsHits, "settings-local-tmux-keep-local")
	hitSettingsLocalTmuxPrefix     = tree.ID(settingsHits, "settings-local-tmux-prefix")
	hitSettingsLocalTmuxPath       = tree.ID(settingsHits, "settings-local-tmux-path")

	localTmuxScopeChoices = [...]localTmuxScope{localTmuxScopeAll, localTmuxScopeRemote, localTmuxScopeSSH}
	localTmuxHostChoices  = [...]localTmuxHostMode{localTmuxHostFollow, localTmuxHostAlways, localTmuxHostNever}
)

func localTmuxSettingVisible() bool { return localTmuxSupported }

func (state *State) localTmuxScopeLabel(scope localTmuxScope) string {
	m := state.messages.LocalTmux
	switch scope {
	case localTmuxScopeRemote:
		return m.ScopeRemote
	case localTmuxScopeSSH:
		return m.ScopeSSH
	default:
		return m.ScopeAll
	}
}

func (state *State) hostLocalTmuxLabel(mode localTmuxHostMode) string {
	m := state.messages.LocalTmux
	switch mode {
	case localTmuxHostAlways:
		return m.HostAlways
	case localTmuxHostNever:
		return m.HostNever
	default:
		return m.HostFollow
	}
}

func (state *State) adoptTmuxProbe() {
	tm := &state.localTmux
	if tm.probeCh != nil {
		select {
		case res := <-tm.probeCh:
			tm.probeCh = nil
			tm.probing = false
			if res.forPath == strings.TrimSpace(tm.path) {
				tm.probed = true
				tm.probedPath = res.forPath
				tm.detectedPath = res.path
				tm.detectedVersion = res.version
				tm.probeErr = res.err
			}
		default:
		}
	}
	wantPath := strings.TrimSpace(tm.path)
	if tm.probing || (tm.probed && tm.probedPath == wantPath) {
		return
	}
	probeFn := tm.probeFn
	if probeFn == nil {
		probeFn = tmuxwrap.FindTmux
	}
	ch := make(chan tmuxProbeResult, 1)
	tm.probeCh = ch
	tm.probing = true
	invalidate := state.options.Invalidate
	go func() {
		path, version, err := probeFn(wantPath)
		ch <- tmuxProbeResult{forPath: wantPath, path: path, version: version, err: err}
		if invalidate != nil {
			invalidate()
		}
	}()
}

func (state *State) localTmuxEnableDescription() string {
	m := state.messages.LocalTmux
	tm := &state.localTmux
	base := m.EnableDescription
	switch {
	case tm.probing && !tm.probed:
		return base + "\n" + m.StatusChecking
	case tm.probed && tm.probeErr == nil && tm.detectedPath != "":
		return base + "\n" + fmt.Sprintf(m.StatusFoundFmt, tm.detectedPath, tm.detectedVersion)
	case tm.probed && tm.probeErr != nil:
		if strings.TrimSpace(tm.path) == "" {
			return base + "\n" + m.StatusMissing
		}
		return base + "\n" + fmt.Sprintf(m.StatusErrorFmt, tm.probeErr.Error())
	default:
		return base
	}
}

func (state *State) paintLocalTmuxSettings(page *settingsPage) {
	if !localTmuxSettingVisible() {
		return
	}
	state.adoptTmuxProbe()
	m := state.messages.LocalTmux
	tm := &state.localTmux
	page.group(m.Group, func() {
		page.toggleRow(m.EnableRow, state.localTmuxEnableDescription(), tm.enabled, hitSettingsLocalTmuxEnable)
		scope := tm.scope
		settingsChoiceRow(page, m.ScopeRow, m.ScopeDescription, &scope, localTmuxScopeChoices[:], state.localTmuxScopeLabel,
			func() { tm.scope = scope; state.save() }, nil)
		page.toggleRow(m.HideStatusRow, m.HideStatusDescription, !tm.showStatus, hitSettingsLocalTmuxHideStatus)
		page.toggleRow(m.MouseRow, m.MouseDescription, !tm.mouseOff, hitSettingsLocalTmuxMouse)
		page.toggleRow(m.KeepLocalRow, m.KeepLocalDescription, tm.keepLocal, hitSettingsLocalTmuxKeepLocal)
		page.localTmuxPrefixRow()
		page.localTmuxPathRow()
	})
}

func (page *settingsPage) localTmuxPrefixRow() {
	m := page.state.messages.LocalTmux
	slot := page.lineFor(hitSettingsLocalTmuxPrefix, m.PrefixRow, m.PrefixDescription, 140, nil)
	page.add(settingsControl{kind: controlLocalTmuxPrefix, slot: slot})
}

func (page *settingsPage) localTmuxPathRow() {
	m := page.state.messages.LocalTmux
	slot := page.lineFor(hitSettingsLocalTmuxPath, m.PathRow, m.PathDescription, 220, nil)
	page.add(settingsControl{kind: controlLocalTmuxPath, slot: slot})
}

func (state *State) paintLocalTmuxPrefixInput(canvas *gfx.Canvas, bounds gfx.Rect) {
	m := state.messages.LocalTmux
	value := state.localTmux.prefixEditor.String()
	focused := canvas.Focused() == hitSettingsLocalTmuxPrefix
	components.PaintInput(canvas, state.Theme(), bounds, components.InputSnapshot{
		ID: hitSettingsLocalTmuxPrefix, Label: m.PrefixRow, Value: value,
		Placeholder: m.PrefixPlaceholder,
		Focused:     focused, PlatformEditing: focused && value != "",
	})
}

func (state *State) paintLocalTmuxPathInput(canvas *gfx.Canvas, bounds gfx.Rect) {
	m := state.messages.LocalTmux
	value := state.localTmux.pathEditor.String()
	focused := canvas.Focused() == hitSettingsLocalTmuxPath
	components.PaintInput(canvas, state.Theme(), bounds, components.InputSnapshot{
		ID: hitSettingsLocalTmuxPath, Label: m.PathRow, Value: value,
		Placeholder: m.PathPlaceholder,
		Focused:     focused, PlatformEditing: focused && value != "",
	})
}

// LocalTmuxInput handles text input for the local tmux prefix and binary path
// fields on Settings -> Terminal.
func (state *State) LocalTmuxInput(context app.TextInputContext) *app.TextInput {
	if state.modal != modalNone || state.activeSection != sectionSettings || state.settingsCategory != settingsTerminal || !localTmuxSettingVisible() {
		return nil
	}
	switch context.ID {
	case hitSettingsLocalTmuxPrefix:
		return &app.TextInput{
			State: app.TextStateOf(&state.localTmux.prefixEditor),
			OnEvent: func(event app.TextEvent) (app.TextState, error) {
				event.Apply(&state.localTmux.prefixEditor)
				if _, composing := state.localTmux.prefixEditor.Composition(); !composing {
					value := strings.TrimSpace(state.localTmux.prefixEditor.String())
					if value != state.localTmux.prefix {
						state.localTmux.prefix = value
						state.save()
					}
				}
				return app.TextStateOf(&state.localTmux.prefixEditor), nil
			},
		}
	case hitSettingsLocalTmuxPath:
		return &app.TextInput{
			State: app.TextStateOf(&state.localTmux.pathEditor),
			OnEvent: func(event app.TextEvent) (app.TextState, error) {
				event.Apply(&state.localTmux.pathEditor)
				if _, composing := state.localTmux.pathEditor.Composition(); !composing {
					value := strings.TrimSpace(state.localTmux.pathEditor.String())
					if value != state.localTmux.path {
						state.localTmux.path = value
						state.localTmux.probed = false
						state.save()
					}
				}
				return app.TextStateOf(&state.localTmux.pathEditor), nil
			},
		}
	default:
		return nil
	}
}

func (state *State) clickLocalTmuxSettings(id gfx.ID) bool {
	if !localTmuxSettingVisible() {
		return false
	}
	tm := &state.localTmux
	switch id {
	case hitSettingsLocalTmuxEnable:
		tm.enabled = !tm.enabled
		state.save()
		return true
	case hitSettingsLocalTmuxHideStatus:
		tm.showStatus = !tm.showStatus
		state.save()
		return true
	case hitSettingsLocalTmuxMouse:
		tm.mouseOff = !tm.mouseOff
		state.save()
		return true
	case hitSettingsLocalTmuxKeepLocal:
		tm.keepLocal = !tm.keepLocal
		state.save()
		return true
	default:
		return false
	}
}

func (state *State) localTmuxHostRowHeight() float32 {
	if !localTmuxSettingVisible() || !idleKeepAliveProtocol(state.editor.protocol) {
		return 0
	}
	return hostFormRowHeight
}

func (state *State) declareHostLocalTmuxRow(c ui.C) {
	if !localTmuxSettingVisible() || !idleKeepAliveProtocol(state.editor.protocol) {
		return
	}
	editor := &state.editor
	box := hostFormChoice(c, state.messages.LocalTmux.HostField, hostFormRowHeight, &editor.localTmux, localTmuxHostChoices[:], state.hostLocalTmuxLabel)
	if box.Changed() {
		state.dialogError = ""
	}
}

// shouldWrapLocalTmux reports whether a session should be hosted inside a local
// macOS tmux session according to per-host override and global settings.
func (state *State) shouldWrapLocalTmux(session *Session) bool {
	if !localTmuxSettingVisible() || session == nil || session.host.isDesktop() {
		return false
	}
	if !session.isLocal() {
		switch session.host.LocalTmux {
		case localTmuxHostAlways:
			return true
		case localTmuxHostNever:
			return false
		}
	}
	if !state.localTmux.enabled {
		return false
	}
	switch state.localTmux.scope {
	case localTmuxScopeRemote:
		return !session.isLocal()
	case localTmuxScopeSSH:
		return !session.isLocal() && session.host.isSSH()
	default:
		return true
	}
}

func (state *State) tmuxOptionsFor(session *Session, size termsize.Size, notify func()) tmuxwrap.Options {
	tm := &state.localTmux
	name := "local"
	protocol := "local"
	hostLabel := "local"
	address := ""
	if !session.isLocal() {
		hostLabel = strings.TrimSpace(session.host.Label)
		if hostLabel == "" {
			hostLabel = strings.TrimSpace(session.Title)
		}
		address = strings.TrimSpace(session.Address)
		if address == "" {
			address = strings.TrimSpace(session.host.Address)
		}
		name = hostLabel
		if name == "" {
			name = address
		}
		protocol = sessionProtocolName(session.host)
	}
	meta := map[string]string{
		"@motty":          "1",
		"@motty_host":     hostLabel,
		"@motty_protocol": protocol,
	}
	if address != "" {
		meta["@motty_address"] = address
	}
	return tmuxwrap.Options{
		TmuxPath:      tm.path,
		SocketName:    tm.socketName,
		Prefix:        tm.prefix,
		Name:          name,
		Metadata:      meta,
		Cols:          size.Cols,
		Rows:          size.Rows,
		PixelWidth:    size.PixelWidth,
		PixelHeight:   size.PixelHeight,
		HideStatusBar: !tm.showStatus,
		EnableMouse:   !tm.mouseOff,
		KeepOnClose:   tm.keepLocal,
		Notify:        notify,
		BridgeArgs:    tm.bridgeArgs,
	}
}

func sessionProtocolName(host Host) string {
	switch host.Protocol {
	case protocolTelnet:
		return "telnet"
	case protocolSerial:
		return "serial"
	case protocolWSL:
		return "wsl"
	default:
		if host.mosh() {
			return "mosh"
		}
		return "ssh"
	}
}

type localTmuxLaunch struct {
	enabled         bool
	isLocal         bool
	opts            tmuxwrap.Options
	localProgram    string
	localArgs       []string
	unwrappedConfig sshconn.ShellConfig
}

func (state *State) prepareLocalTmuxLaunch(session *Session, config sshconn.ShellConfig, size termsize.Size) (sshconn.ShellConfig, localTmuxLaunch) {
	if !state.shouldWrapLocalTmux(session) {
		return config, localTmuxLaunch{}
	}
	unwrapped := config
	launch := localTmuxLaunch{
		enabled:         true,
		isLocal:         session.isLocal(),
		opts:            state.tmuxOptionsFor(session, size, config.Notify),
		unwrappedConfig: unwrapped,
	}
	// Inside tmux, raw OSC 133 shell integration cannot pass directly back to
	// Motty without DCS passthrough and tmux already enters AltScreen, so turn
	// off Motty's prompt-injection hook for wrapped sessions.
	config.IntegrateShell = false
	if local, ok := session.conn.(*localConn); ok {
		if local.startErr != nil || config.Command != "" {
			return unwrapped, localTmuxLaunch{}
		}
		shellCfg := local.shellConfig(config, runtime.GOOS)
		launch.localProgram = shellCfg.Shell
		launch.localArgs = shellCfg.Args
		launch.opts.Dir = shellCfg.Dir
		launch.opts.Env = shellCfg.Env
	}
	return config, launch
}

func openShellWithTmux(conn Connection, config sshconn.ShellConfig, launch localTmuxLaunch) (Shell, error, error) {
	if !launch.enabled {
		shell, err := conn.OpenShell(config)
		return shell, err, nil
	}
	if launch.isLocal {
		wrapped, err := tmuxwrap.StartLocal(launch.localProgram, launch.localArgs, launch.opts)
		if err == nil {
			return wrapped, nil, nil
		}
		// Graceful fallback: still open a normal unwrapped local shell and
		// report why local tmux could not be started.
		fallback, fallbackErr := conn.OpenShell(launch.unwrappedConfig)
		return fallback, fallbackErr, err
	}

	innerWake := make(chan struct{}, 1)
	notifySwitch := tmuxwrap.NewNotifySwitch(func() {
		select {
		case innerWake <- struct{}{}:
		default:
		}
	})
	innerConfig := config
	innerConfig.Notify = notifySwitch.Notify
	inner, err := conn.OpenShell(innerConfig)
	if err != nil {
		return nil, err, nil
	}
	wrapped, wrapErr := tmuxwrap.WrapShell(inner, innerWake, launch.opts)
	if wrapErr != nil {
		// Hand notifications straight back to Motty so the already-opened
		// remote shell keeps working unwrapped without losing a byte.
		notifySwitch.Set(config.Notify)
		if config.Notify != nil {
			config.Notify()
		}
		return inner, nil, wrapErr
	}
	return wrapped, nil, nil
}

// tmuxSessionName returns the local tmux session name backing session, or "".
func (session *Session) tmuxSessionName() string {
	if session == nil || session.term == nil || session.term.shell == nil {
		return ""
	}
	if wrapped, ok := session.term.shell.(interface{ TmuxSession() string }); ok {
		return wrapped.TmuxSession()
	}
	return ""
}

// declareTmuxTag paints a compact "tmux" pill in split pane bars when the
// session is hosted inside a local tmux session.
func (state *State) declareTmuxTag(c ui.C, session *Session) {
	name := session.tmuxSessionName()
	if name == "" {
		return
	}
	label := state.messages.LocalTmux.BadgeLabel
	color := state.pal.accent
	canvas := c.Canvas()
	textWidth := canvas.TextWidthWeight(label, metrics.FontSizeS, gfx.WeightMedium) + 2
	ui.Row(c).PadSides(2, 6, 2, 6).MarginSides(0, 8, 0, 0).Items(ui.Center).
		Background(withAlpha(color, 0.14)).Radius(cornerPx(4)).Children(func() {
		ui.Text(c, label).FontSize(metrics.FontSizeS).Weight(gfx.WeightMedium).
			Color(color).LineHeight(16).Width(textWidth)
	})
}

func (state *State) tmuxTooltip(name string) string {
	return fmt.Sprintf(state.messages.LocalTmux.TooltipFmt, name)
}

func (state *State) copyTmuxSessionName(session *Session) {
	name := session.tmuxSessionName()
	if name == "" {
		return
	}
	if state.options.SetClipboardText == nil {
		return
	}
	if err := state.options.SetClipboardText(name); err != nil {
		state.showActionError(state.messages.LocalTmux.Group, err.Error())
		return
	}
	state.showActionInfo(state.messages.LocalTmux.Group, fmt.Sprintf(state.messages.LocalTmux.CopiedSessionFmt, name))
}

func (state *State) copyTmuxAttachCommand(session *Session) {
	name := session.tmuxSessionName()
	if name == "" {
		return
	}
	if state.options.SetClipboardText == nil {
		return
	}
	cmd := tmuxwrap.AttachCommand(name)
	if err := state.options.SetClipboardText(cmd); err != nil {
		state.showActionError(state.messages.LocalTmux.Group, err.Error())
		return
	}
	state.showActionInfo(state.messages.LocalTmux.Group, fmt.Sprintf(state.messages.LocalTmux.CopiedAttachFmt, cmd))
}

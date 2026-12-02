package i18n

// LocalTmuxMessages describes the macOS local tmux session wrapper settings,
// host overrides, and session copy actions.
type LocalTmuxMessages struct {
	Group                 string
	EnableRow             string
	EnableDescription     string
	StatusChecking        string
	StatusFoundFmt        string
	StatusMissing         string
	StatusErrorFmt        string
	ScopeRow              string
	ScopeDescription      string
	ScopeAll              string
	ScopeRemote           string
	ScopeSSH              string
	HideStatusRow         string
	HideStatusDescription string
	MouseRow              string
	MouseDescription      string
	KeepLocalRow          string
	KeepLocalDescription  string
	PrefixRow             string
	PrefixDescription     string
	PrefixPlaceholder     string
	PathRow               string
	PathDescription       string
	PathPlaceholder       string
	HostField             string
	HostFollow            string
	HostAlways            string
	HostNever             string
	MenuCopySession       string
	MenuCopyAttach        string
	CopiedSessionFmt      string
	CopiedAttachFmt       string
	TooltipFmt            string
	BadgeLabel            string
	FallbackFmt           string
}

var englishLocalTmux = LocalTmuxMessages{
	Group:                 "Local tmux",
	EnableRow:             "Wrap sessions in local tmux",
	EnableDescription:     "Host each opened terminal session inside a local tmux session so external tools and AI agents can read and control it.",
	StatusChecking:        "Checking local tmux…",
	StatusFoundFmt:        "Detected %s (%s). External tools can use `tmux list-sessions`, `capture-pane`, and `send-keys`.",
	StatusMissing:         "tmux not found. Install it (for example: brew install tmux) or set its path below.",
	StatusErrorFmt:        "tmux check failed: %s",
	ScopeRow:              "Sessions to wrap",
	ScopeDescription:      "Choose which newly opened terminal sessions start inside local tmux by default.",
	ScopeAll:              "All terminals",
	ScopeRemote:           "Remote only",
	ScopeSSH:              "SSH only",
	HideStatusRow:         "Hide tmux status bar",
	HideStatusDescription: "Turn off the bottom tmux status bar for Motty-created sessions to keep the window clean.",
	MouseRow:              "Enable tmux mouse mode",
	MouseDescription:      "Turn on mouse mode for Motty-created sessions so trackpad and wheel scrolling work inside Motty.",
	KeepLocalRow:          "Keep local tmux sessions on close",
	KeepLocalDescription:  "Detach local terminal tabs instead of killing their tmux sessions when closing a tab. Remote sessions still end on disconnect.",
	PrefixRow:             "Session name prefix",
	PrefixDescription:     "Prefix added to local tmux session names (for example: motty-prod-web).",
	PrefixPlaceholder:     "motty",
	PathRow:               "tmux binary path",
	PathDescription:       "Leave empty to auto-detect tmux from PATH and Homebrew.",
	PathPlaceholder:       "Auto-detect",
	HostField:             "Local tmux",
	HostFollow:            "Follow global setting",
	HostAlways:            "Always wrap in tmux",
	HostNever:             "Never wrap in tmux",
	MenuCopySession:       "Copy tmux session name",
	MenuCopyAttach:        "Copy tmux attach command",
	CopiedSessionFmt:      "Copied tmux session: %s",
	CopiedAttachFmt:       "Copied command: %s",
	TooltipFmt:            "tmux session: %s",
	BadgeLabel:            "tmux",
	FallbackFmt:           "Local tmux unavailable (%s); started without tmux.",
}

var chineseLocalTmux = LocalTmuxMessages{
	Group:                 "本地 tmux",
	EnableRow:             "使用本地 tmux 包装会话",
	EnableDescription:     "在本地 Mac 上用 tmux 包装每个打开的终端会话，方便外部工具或 AI 通过 tmux 直接读取和操作。",
	StatusChecking:        "正在检测本地 tmux…",
	StatusFoundFmt:        "已检测到 %s（%s）。外部工具或 AI 可直接使用 `tmux list-sessions`、`capture-pane`、`send-keys`。",
	StatusMissing:         "未检测到 tmux，请先安装（例如 brew install tmux）或在下方指定路径。",
	StatusErrorFmt:        "tmux 检测失败：%s",
	ScopeRow:              "适用会话范围",
	ScopeDescription:      "选择哪些新打开的终端会话默认套一层本地 tmux。",
	ScopeAll:              "所有终端",
	ScopeRemote:           "仅远程会话",
	ScopeSSH:              "仅 SSH",
	HideStatusRow:         "隐藏 tmux 状态栏",
	HideStatusDescription: "关闭 Motty 创建的 tmux 会话底部状态栏，保持终端界面简洁。",
	MouseRow:              "启用 tmux 鼠标滚动",
	MouseDescription:      "为 Motty 创建的 tmux 会话开启鼠标模式，方便滚轮和触控板滚动历史输出。",
	KeepLocalRow:          "关闭本地标签页时保留 tmux 会话",
	KeepLocalDescription:  "关闭本地终端标签页时仅分离而不结束对应的 tmux 会话（远程会话仍随连接断开而结束）。",
	PrefixRow:             "会话名前缀",
	PrefixDescription:     "本地 tmux 会话名的前缀（例如 motty-prod-web）。",
	PrefixPlaceholder:     "motty",
	PathRow:               "tmux 可执行文件路径",
	PathDescription:       "留空自动从 PATH 和 Homebrew 路径检测。",
	PathPlaceholder:       "自动检测",
	HostField:             "本地 tmux",
	HostFollow:            "跟随全局设置",
	HostAlways:            "始终启用 tmux 包装",
	HostNever:             "禁用 tmux 包装",
	MenuCopySession:       "复制 tmux 会话名",
	MenuCopyAttach:        "复制 tmux 连接命令",
	CopiedSessionFmt:      "已复制 tmux 会话名：%s",
	CopiedAttachFmt:       "已复制命令：%s",
	TooltipFmt:            "tmux 会话：%s",
	BadgeLabel:            "tmux",
	FallbackFmt:           "本地 tmux 不可用（%s），已直接启动会话。",
}

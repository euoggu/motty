# Motty 本地定制版维护与上游同步指南

本文档记录了本 Fork（`euoggu/motty`）相对上游仓库（`t8y2/motty`）的所有定制改动、启动方式、上游合并步骤、高频冲突处理方法，以及**新开 AI 会话时可直接复用的上下文提示词**，确保长期维护不丢失上下文。

---

## 1. 仓库与环境约定

| 项 | 说明 |
| --- | --- |
| 本 Fork（`origin`） | `https://github.com/euoggu/motty.git` |
| 上游源仓库（`upstream`） | `https://github.com/t8y2/motty` |
| 定制功能分支 | `feat/local-tmux-wrap`（单 commit 干净维护，便于持续 rebase 上游） |
| 同级框架依赖 | `../viva`（`go.mod` 中 `replace github.com/vivaui/viva => ../viva`） |
| Viva 版本锁定 | 读取 `.github/workflows/tests.yml` 中的 `VIVA_REF` |
| 目标平台 | macOS 专用增强（Windows / Linux 保持 stub 编译通过） |

### 快速启动

```bash
# 常规启动（编译 release 二进制、本地签名保持钥匙串稳定、后台拉起窗口）
./start.sh

# 已有缓存二进制，秒开不重新编译
./start.sh --no-build

# 开发版（Motty Dev，独立数据目录 motty-dev，不影响正式数据）
./start.sh --dev

# 前台运行（直接看日志）
./start.sh --fg

# 同步同级 ../viva 到当前分支锁定的 VIVA_REF 后再启动
./start.sh --sync-viva

# 打包 macOS Motty.app
./start.sh --package
```

---

## 2. 定制功能设计概览（macOS 本地 tmux 会话包装）

### 目标
在 macOS 上，每当 Motty 打开一个终端会话（SSH / Mosh / Telnet / Serial / 本地 Shell），可选地在本机默认 `tmux` 服务中为其创建一个独立会话（例如 `motty-prod-web`），Motty 作为前端附着到该 tmux 会话，外部 AI / 脚本可直接在本机执行：

```bash
tmux list-sessions -F '#{session_name} #{@motty_host} #{@motty_address}'
tmux capture-pane -p -t motty-prod-web
tmux send-keys -t motty-prod-web 'ls -la' Enter
```

### 实现方式（保留 Motty 全部能力）
1. **远程会话（SSH / Mosh / Telnet / Serial）**：
   - 仍由 Motty 进程内部完成建连与认证，保留密码保险库、密钥、OTP、跳板机、代理、SFTP、资源监控、端口转发、X11/Agent 转发等所有能力。
   - `tmuxwrap.WrapShell` 创建私有 `0600` Unix Domain Socket（位于 `/tmp/motty-tmux-<uid>/`，规避 macOS `sun_path` 104 字节限制，accept 后立刻 unlink），并用随机会话令牌通过 `MOTTY_TMUX_TOKEN` 环境变量握手校验。
   - 在本地 `tmux new-session -d -P -F '#{session_id}'` 中运行轻量内部子命令 `motty tmux-bridge <sock>`（在 `cmd/motty/main.go` 入口最前面分发，不初始化 AppKit/GUI），桥接 raw TTY（POSIX `cfmakeraw`）与 `SIGWINCH` 尺寸同步。
   - Motty 窗口侧通过 `/usr/bin/env -u TMUX -u TMUX_PANE <tmux> attach-session -t <sessionID>` 附着（自动剥离 `TMUX`/`TMUX_PANE` 避免嵌套报错）。
2. **本地 Shell 会话**：
   - `tmuxwrap.StartLocal` 直接把用户的登录 Shell 启动为 tmux pane 进程，无额外桥接进程；Motty 窗口直接附着。
3. **优雅降级**：
   - 本机未装 `tmux` 或启动失败时，远程会话通过 `tmuxwrap.NotifySwitch` 无缝切回原始 `inner` Shell，本地会话回退普通 `localshell`，并在终端首行打印警告。
4. **可配置粒度**：
   - 全局开关与选项（仅存本机 `local["state"]`，不跨设备云同步）：启用开关、适用范围（所有终端 / 仅远程 / 仅 SSH）、隐藏 tmux 状态栏、开启鼠标滚动、关闭本地标签页时是否保留 tmux 会话、会话名前缀、自定义 tmux 路径。
   - 单主机覆盖（编辑主机 → 高级选项 → 本地 tmux）：跟随全局 / 始终启用 / 禁用。

---

## 3. 定制文件清单（供新会话快速定位）

### 新增文件（9 个）
- `internal/tmuxwrap/tmux.go`：公共类型（`Options`、`Shell`、`NotifySwitch`）、会话名清洗（`SanitizeSessionName`）、连接命令生成（`AttachCommand`）、Socket 帧协议。
- `internal/tmuxwrap/tmux_unix.go`：Unix/macOS 实现（`FindTmux`、`WrapShell`、`StartLocal`、`Session`、`RunBridge`、`makeRawTerminal`）。
- `internal/tmuxwrap/termios_bsd.go`：darwin/BSD `TIOCGETA` / `TIOCSETA` 常量。
- `internal/tmuxwrap/termios_linux.go`：Linux `TCGETS` / `TCSETS` 常量。
- `internal/tmuxwrap/tmux_windows.go`：Windows 空实现 stub（保证跨平台编译）。
- `internal/tmuxwrap/tmux_unix_test.go`：隔离 `-L motty-test-*` 的真实 `tmux` 端到端 + `-race` 测试（支持 `MOTTY_TEST_BRIDGE_BIN` 测真实编译产物）。
- `internal/i18n/local_tmux.go`：英文 + 简体中文文案目录 `LocalTmuxMessages`。
- `internal/workbench/local_tmux.go`：设置状态、异步探测 `tmux -V`、设置页 UI 与输入、主机弹窗覆盖项、会话包装启动/降级逻辑、分屏 `tmux` 徽标、剪贴板复制操作。
- `internal/workbench/local_tmux_test.go`：设置持久化、全局/主机策略矩阵、降级回退、真实 `tmux` 集成与 UI 绘制测试。
- `start.sh` & `docs/UPSTREAM_SYNC.md`：本启动脚本与同步文档。

### 修改的上游文件（22 个）
| 分组 | 文件 | 改动内容 |
| --- | --- | --- |
| 入口与构建 | `cmd/motty/main.go` | 早期分发 `tmuxwrap.BridgeCommand`；注册 `state.LocalTmuxInput(context)` |
| | `Makefile` | 将 `./internal/tmuxwrap` 加入 `RACE_PACKAGES` |
| 国际化 | `internal/i18n/i18n.go` | `Messages` 增加 `LocalTmux LocalTmuxMessages` |
| | `internal/i18n/english.go` / `chinese.go` / `traditional.go` | 挂载 `LocalTmux`（`traditional.go` 含繁体翻译） |
| | `tools/zhtw/gen.py` | `SIDE_CATALOGS` 增加 `"local_tmux.go"` |
| 数据与持久化 | `internal/workbench/workbench.go` | `State` 增加 `localTmux localTmuxState`；`EditorFor` 注册前缀/路径输入框 |
| | `internal/workbench/model.go` | `Host` 增加 `LocalTmux localTmuxHostMode`；`reuseHostPolicy` 增加 `localTmux` |
| | `internal/workbench/protocol.go` | `savedTransport` 增加 `LocalTmux string` 并在 `transport()` / `applyTransport()` 读写 |
| | `internal/workbench/persist.go` | `savedState` 增加 7 个本机 tmux 字段（不放进 `syncedSettings`），在 `snapshot()` / `restoreLocal()` 读写 |
| | `internal/workbench/persist_incremental.go` | `sameSavedHost` 增加 `left.LocalTmux == right.LocalTmux` |
| 主机弹窗 | `internal/workbench/editor.go` | `hostEditor` 增加 `localTmux`，并在 `load` / `host` / `reset` 和 `advancedOpen` 中处理 |
| | `internal/workbench/host_protocol_ui.go` | `advancedSectionHeight` 加 `localTmuxHostRowHeight()`；`declareHostAlgoRows` 调用 `declareHostLocalTmuxRow` |
| | `internal/workbench/paint.go` | 非 SSH 终端主机高级区调用 `declareHostLocalTmuxRow`；标签页悬停提示追加 `tmuxTooltip` |
| 设置页与搜索 | `internal/workbench/settings_paint.go` | 新增 `controlLocalTmuxPrefix` / `controlLocalTmuxPath`；在 `paintTerminalSettings` 调用 `paintLocalTmuxSettings` |
| | `internal/workbench/settings.go` | `clickSettings` 分发 `clickLocalTmuxSettings` |
| | `internal/workbench/settings_search.go` | 注册本地 tmux 搜索条目 |
| 会话与菜单 | `internal/workbench/terminal.go` | `shellResult` 增加 `tmuxWarning`；`openShell` 调用 `prepareLocalTmuxLaunch` / `openShellWithTmux`；`releaseShell` 支持 `IsSlowClose()` 异步关闭 |
| | `internal/workbench/terminal_paint.go` | `declarePaneBar` 增加 `state.declareTmuxTag(c, session)` |
| | `internal/workbench/tab_menu.go` | 标签页右键增加「复制 tmux 会话名」「复制 tmux 连接命令」 |
| | `internal/workbench/terminal_menu.go` | 终端右键增加「复制 tmux 会话名」「复制 tmux 连接命令」 |

---

## 4. 定期合并上游源仓库的标准流程

推荐使用 **Rebase**（而不是 merge commit），保持我们的定制永远是上游最新 `main` 之上的 1~2 个干净提交，既方便排查也避免历史分叉；同时能确保不会意外改到 `.github/workflows/*.yml`。

### 第 1 步：拉取上游最新代码

```bash
# 确认远端配置（origin=euoggu/motty，upstream=t8y2/motty）
git remote -v

# 拉取上游和自己 fork 的最新引用
git fetch upstream
git fetch origin

# （可选）顺手把本地和 fork 的 main 也快进到上游最新
git checkout main
git merge --ff-only upstream/main
```

### 第 2 步：将定制分支变基到最新 `upstream/main`

```bash
git checkout feat/local-tmux-wrap
git rebase upstream/main
```

如果有冲突，按第 5 节的冲突手册逐个解决，然后：

```bash
git add <已解决的文件>
git rebase --continue
```

### 第 3 步：同步同级 `../viva` 到上游锁定的版本

上游 Motty 每次更新都可能升级 `VIVA_REF`，**必须同步 `../viva`**，否则会报 Viva API 不匹配：

```bash
VIVA_REF=$(sed -n 's/^[[:space:]]*VIVA_REF:[[:space:]]*//p' .github/workflows/tests.yml | head -n 1 | tr -d '[:space:]')
echo "VIVA_REF=$VIVA_REF"
git -C ../viva fetch origin
git -C ../viva checkout "$VIVA_REF"
```

（或者直接跑 `./start.sh --sync-viva --dev`。）

### 第 4 步：跑完所有校验与测试

```bash
# 1. 格式与静态检查
test -z "$(gofmt -l .)"
go vet ./...
make audit
GOOS=windows go vet ./internal/tmuxwrap

# 2. 核心包 + 国际化 + workbench 集成测试（带竞态检测）
go test -race -count=1 ./internal/tmuxwrap ./internal/i18n
go test -race -count=1 -run TestLocalTmux ./internal/workbench

# 3. 关键回归测试（确认没破坏上游设置/持久化/主机/菜单）
go test -count=1 -timeout 2m -run 'Test(Settings|Persist|Host|TabMenu|TerminalMenu|LocalTmux)' ./internal/workbench

# 4. 真实编译产物端到端桥接测试
go build -o /tmp/motty-verify ./cmd/motty
MOTTY_TEST_BRIDGE_BIN=/tmp/motty-verify go test -v -race -count=1 ./internal/tmuxwrap
rm -f /tmp/motty-verify
```

### 第 5 步：推送到你的 Fork

注意：由于 rebase 改写了 `feat/local-tmux-wrap` 的基线，推送时使用 `--force-with-lease`：

```bash
# 若 git 未配置 gh 凭据助手，可临时附加 -c credential.helper='!gh auth git-credential'
GIT_TERMINAL_PROMPT=0 git -c credential.helper='!gh auth git-credential' \
  push --force-with-lease origin feat/local-tmux-wrap
```

> **提示**：如推送时遇到 `refusing to allow an OAuth App to create or update workflow .github/workflows/... without workflow scope`，说明当前分支相对 `origin/main` 带进了旧的 `.github/workflows/*` 差异。先把 `origin/main` 同步到 `upstream/main`（在 GitHub 网页点 **Sync fork** 最快，不需要本地 `workflow` scope），再 rebase 到 `origin/main` 即可！

---

## 5. 高频冲突与接口演进排查手册

上游迭代很活跃，以下是实测最容易遇到的几类变化及处理方法：

1. **`workbench.Shell` 接口新增方法（真实踩过：`WatchOutput`）**
   - 表现：`*tmuxwrap.Session does not implement Shell (missing method XXX)`。
   - 处理：查看 `internal/workbench/terminal.go` 中 `type Shell interface` 与 `internal/localshell/shell.go` 的实现，在 `internal/tmuxwrap/tmux_unix.go` 中透传给 `s.attach`（或转发给 `s.inner`），并在 `internal/tmuxwrap/tmux_windows.go` 补上对应的空 stub。
2. **`internal/workbench/persist.go` / `persist_incremental.go` / `model.go` / `editor.go`**
   - 上游常在 `savedState`、`Host`、`reuseHostPolicy`、`sameSavedHost`、`hostEditor` 中加新字段。
   - 处理：**永远两边都保留**！并务必确认 `sameSavedHost` 仍包含 `left.LocalTmux == right.LocalTmux`，否则主机弹窗里只改 Local tmux 选项不会触发增量保存。
3. **`internal/workbench/paint.go`（标签页悬停提示）**
   - 保留上游的 `state.workspaceTabHint(workspace, label)`，只在它之后追加 `session.tmuxSessionName()` 的 `state.tmuxTooltip(tmuxName)`。
4. **`internal/workbench/tab_menu.go` / `terminal_menu.go`**
   - 冲突多发生在 `var ( hit... )` 列表、`rows.add(...)` 和 `switch id` 中，**两边菜单项全部保留**，别忘了 `gofmt -w`。
5. **`internal/i18n/traditional.go` 测试报错**
   - `internal/i18n/i18n_test.go` 会强校验：
     - 英文/简中/繁中无空字段；
     - `*Fmt` 字段中的 `%` 占位符数量一致且中文含汉字；
     - 繁中不含简体字（`这为发设务网络输连载码关开请`）。
6. **`make audit`（`appaudit`）报错**
   - 禁止在非测试代码中引入 `time.NewTicker` / `time.Tick`；
   - 禁止在 `paint*` / `declare*` 函数中直接执行磁盘或子进程 I/O（如探测 `tmux -V` 必须留在 goroutine + channel 的 `adoptTmuxProbe` 模式中）。
7. **不要轻易 `go vet -tags dev ./internal/workbench` 误判**
   - 上游偶有 `debug_test.go`（`//go:build dev`）与 `VIVA_REF` 不同步的情况；先确认错误文件是否在我们改动清单内，如果不是我们的文件，以 `go vet ./...`、`make audit` 和 `go build ./cmd/motty` 为准。

---

## 6. 新开 AI 会话时的复用提示词（防上下文丢失）

以后想把上游更新整合进来时，直接新开对话并发送下面这段话即可：

> 请先阅读 `docs/UPSTREAM_SYNC.md` 了解本仓库（`euoggu/motty`）在 `feat/local-tmux-wrap` 分支上的 macOS 本地 tmux 包装定制和同步规范。
> 现在请帮我把上游 `upstream/main` 的最新代码同步并整合到当前定制分支：
> 1. 拉取 `upstream/main` 与 `origin`，检查 `../viva` 的 `VIVA_REF` 并同步；
> 2. 将定制改动 rebase 到最新上游基线，按文档中的冲突与接口检查清单解决冲突（特别是 `Shell` 接口变化和 `sameSavedHost`）；
> 3. 跑完文档第 4 节的全部格式化、vet、appaudit、真实 tmux 竞态测试与编译验证；
> 4. 全部通过后向我汇报变动点，我确认后再推送到 `origin`。

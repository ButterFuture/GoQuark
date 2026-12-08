# GoQuark

[English](README.en.md) · 中文

<p align="center">
  <img src="docs/banner.png" alt="GoQuark" width="480">
</p>

<p align="center">
  <strong>非官方</strong> 夸克网盘 CLI / TUI / MCP 客户端
</p>

<p align="center">
  扫码登录 · 高速下载 · 交互式网盘 · Agent 友好
</p>

<p align="center">
  <img alt="version" src="https://img.shields.io/badge/version-1.4.0-blue">
  <img alt="go" src="https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go">
  <img alt="license" src="https://img.shields.io/badge/license-AGPL--3.0-blue">
  <img alt="platform" src="https://img.shields.io/badge/platform-Linux%20%7C%20macOS%20%7C%20Windows-lightgrey">
</p>

---

## 这是什么？

GoQuark 是用 **Go** 写的夸克网盘客户端，面向命令行与自动化场景：

| 场景 | 能力 |
|------|------|
| 登录 | 夸克 APP 或微信 **扫码登录** |
| 下载 | **贴近真实客户端** 的下载速度；队列、暂停/继续、进度与 ETA |
| 浏览 | 终端 **TUI**：点选、多选、右键菜单、下载中心 |
| 脚本 | CLI + 管道 / `--json` 输出 |
| Agent | **MCP**（stdio），可接入 Claude Desktop、Cursor 等 |

> **非官方项目。** 与夸克、UC、阿里巴巴集团及其关联公司无隶属、授权或合作关系。  
> 仅供学习与研究，风险自负。详见 [免责声明](#免责声明) 与 [DISCLAIMER.md](docs/DISCLAIMER.md)。

---

## 功能一览

- 夸克 APP 或微信扫码登录，设备信息本地固定、可自定义名称  
- 多文件与文件夹递归下载、下载中心、历史记录  
- 暂停 / 继续 / 取消；退出时安全收尾  
- 目录浏览、用户信息（`ls` / `whoami`）  
- 终端 UI（支持鼠标）  
- MCP 工具：状态、设备、用户、列目录、下载队列、更新  
- 版本号由构建注入（见 [版本](#版本)）

<p align="center">
  <img src="docs/screenshot-tui.png" alt="GoQuark TUI" width="820">
</p>

> ⭐ 如果这个项目对你有帮助，欢迎点个 **Star** 支持一下！  
> 🤝 也欢迎提 Issue 和 **Pull Request**，详见 [参与贡献](#参与贡献)。

---

## 组件架构

入口是 **CLI / TUI / MCP**，共用同一套核心库。

```mermaid
flowchart LR
  CLI --> Core[核心库]
  TUI --> Core
  MCP --> Core

  Core --> Auth[认证]
  Core --> Download[下载]
  Core --> Config[配置]
  Core --> Update[更新]
  Core --> Output[输出]
```

| 模块 | 说明 |
|------|------|
| **CLI** | 命令行入口：登录、列目录、下载、更新等 |
| **TUI** | 终端交互界面：浏览、多选、下载中心 |
| **MCP** | stdio 工具，供 Agent 调用同一能力 |
| **核心库** | 认证、下载、配置、更新、输出等共用逻辑 |

---

## 安装

**推荐：一键安装**（自动从 [GitHub Releases](https://github.com/ButterFuture/GoQuark/releases) 拉取对应系统的二进制，无需安装 Go）：

```bash
curl -fsSL https://raw.githubusercontent.com/ButterFuture/GoQuark/main/scripts/install.sh | bash
```

安装位置默认 `~/.local/bin/goquark`（若可写则用 `/usr/local/bin`）。可选参数：

```bash
# 指定版本 / 目录
curl -fsSL https://raw.githubusercontent.com/ButterFuture/GoQuark/main/scripts/install.sh | bash -s -- --version v1.4.0
curl -fsSL https://raw.githubusercontent.com/ButterFuture/GoQuark/main/scripts/install.sh | bash -s -- --dir ~/.local/bin
```

**或用 Homebrew**（macOS / Linux）：

```bash
brew install ButterFuture/tap/goquark
```

用 `brew upgrade goquark` 升级；`goquark update` 和 TUI 里的更新会自动改用它。

**或手动下载 Release：**

1. 打开 <https://github.com/ButterFuture/GoQuark/releases>
2. 选择系统对应文件，例如：
   - Linux x64 → `goquark_*_linux_amd64`
   - Linux ARM64 → `goquark_*_linux_arm64`
   - macOS Apple Silicon → `goquark_*_darwin_arm64`
   - Windows → `goquark_*_windows_amd64.exe`
3. （可选）用同目录 `SHA256SUMS` 校验
4. `chmod +x goquark_*` 后移到 `PATH` 中，并重命名为 `goquark`

```bash
chmod +x goquark_1.4.0_linux_amd64
sudo mv goquark_1.4.0_linux_amd64 /usr/local/bin/goquark
```

安装完成后，**推荐直接启动 TUI**：

```bash
goquark tui
```

升级：重新执行安装脚本，或使用 `goquark update --yes`（TUI 内也可检查更新）。通过 Homebrew 安装的，`goquark update` 和 TUI 内的更新会改为运行 `brew upgrade goquark`。

**macOS 启动器（可选）**：`GoQuark.app` 放在 `~/Applications`，从访达、启动台或程序坞双击即可在「终端」里打开 TUI。

- 一键安装时会询问是否添加（默认不添加）；加 `--app` 直接添加、`--no-app` 跳过询问。
- 没在安装时回答过的，TUI 第一次启动会问一次；之后随时可以在 TUI 的 `i` 信息页按 `a` 添加，已添加的按 `x` 移除。
- 命令行：`goquark app install` 添加，`goquark app status` 查看，`goquark app remove` 移除。

启动器只是调用已安装的 `goquark`，不包含程序本身，升级后无需重新生成；它在本机生成，不会被 macOS 拦截。

<details>
<summary>自行编译（可选，需 Go 工具链）</summary>

见 **[docs/BUILD.md](docs/BUILD.md)**。

</details>

---

## 快速开始

**首选：TUI**（浏览、下载、下载中心都在终端里完成）

```bash
goquark tui
```

首次使用会引导扫码登录。之后多数操作建议继续用 TUI。

<details>
<summary>命令行用法（脚本 / 自动化）</summary>

```bash
goquark login          # 扫码登录（终端出码 + qrcode.png）
goquark login --wechat # 改用微信扫码
goquark logout         # 退出登录（设备信息保留）
goquark device         # 设备信息
goquark whoami         # 当前用户
goquark ls /           # 列目录
goquark download /云盘路径/文件.mkv
goquark downloads      # 任务列表
goquark downloads --watch
goquark mcp            # MCP（stdio）
goquark version
```

</details>

| 配置项 | 说明 |
|--------|------|
| 配置文件 | `~/.config/goquark/config.json` |
| 覆盖方式 | 环境变量 `GOQUARK_CONFIG` 或参数 `-config` |
| 默认下载目录 | `~/Downloads/GoQuark`（可用 `download_dir` / `GOQUARK_DOWNLOAD_DIR`） |
| 同时下载文件数 | 默认 3，其余排队；配置文件里的 `max_downloads` 可改为 1–10，MCP 也可修改 |
| 单文件分片并发 | 配置文件里的 `concurrency` 可设 1–12，任何账号都按设定值；不设则普通账号 4、会员 12。所有下载合计最多 12 个 CDN 请求，MCP 也可修改 |
| 失败自动重试 | 下载失败的任务自动重试 3 次，间隔 10 秒、30 秒、90 秒，等待期间回到排队、不占下载名额；配置文件里的 `download_retries` 可设 1–10，负数为关闭，MCP 也可修改。登录失效、网盘拒绝下载、本地磁盘错误不重试 |

新下载的文件达到 8 MiB 才分片，以下使用单流并支持续传；旧版已分片的任务继续按原分片恢复。设备标识与客户端兼容性的边界见 [兼容性说明](docs/CLIENT_COMPATIBILITY.md)。

新设备名使用本机机型名（macOS）或厂商名（Windows）及真实用户名，已有有效名称保留。新本地 GUID 使用 UUID v4，旧标识与登录态继续沿用。外部安全组件提供的业务标识可放在 `device.wsguid`，加密登录标识放在 `device.login_ut`；两者用途不同，设备信息输出会隐藏这两个字段。

登录态与 Cookie **仅保存在本机**。请勿把含 Cookie 的配置提交到 Git 或发给他人。

---

## TUI 快捷键（摘要）

| 按键 | 作用 |
|------|------|
| 单击 / 空格 | 选择 |
| `d` | 下载所选文件或文件夹（递归） |
| `t` | 下载中心 |
| 右键 / `m` | 菜单 |
| `p` / `r` / `x` / `c` | 暂停 / 恢复 / 取消 / 清除已完成（中心内） |
| `q` | 退出（确认后安全暂停进行中的任务） |
| `Tab` | 登录页：在夸克扫码与微信扫码之间切换（默认夸克） |
| `o` | 退出登录（确认后暂停下载，让服务端会话失效并清除本地会话） |
| `?` | 列出当前页面的全部快捷键 |

文件与文件夹可以混选。所选文件夹的名称、各级子目录和空文件夹都会保留，选中 `资料` 后保存为 `下载目录/资料/子目录/文件`。
下载中心里，一次下载的文件夹只占一行，显示整个文件夹的进度，回车或双击可逐层展开。每一层都是文件夹在上、文件在下，各自按 下载中 → 失败 → 排队 → 已暂停 → 已完成 排列；状态变化后先原地显示，约 4 秒后再移到新位置，暂停的任务留在原处。1.0.6 下载、仍在历史记录里的文件夹，升级后同样按文件夹显示。同时下载的文件数见上表的 `max_downloads`，单个文件的分块并发（`concurrency`）是另一项设置。CLI 与 MCP 的下载入口目前只接受文件。

下载统一由后台的下载服务管理：TUI、MCP 与 `goquark download` 共用同一个下载队列和下载记录，同时开着也不会互相覆盖。服务在第一次下载时自动启动，没有下载、也没有 GoQuark 连着时自行退出。更新 GoQuark 后，正在进行的下载不会中断，服务等它们结束再换成新版本。下载记录存在配置目录的 SQLite 数据库 `downloads.db`（旧版的 `downloads.json` 首次启动时自动导入），日志在 `download-service.log`；设置 `GOQUARK_DOWNLOAD_SERVICE=off` 可让每个进程各自下载。

有下载在进行时第一次退出 TUI，会问你要暂停这些下载，还是让它们在后台继续下完；「下次不再询问」默认勾选。记住的选择存在 `config.json` 的 `tui_quit_downloads`（`pause` / `background`），删掉这一项或通过 MCP 工具 `goquark_download_settings` 设 `tui_quit: "ask"`，就会重新询问。

---

## MCP

通过 **stdio** 提供服务：宿主启动 `goquark mcp`（需**绝对路径**）。

1. 安装 `goquark` 到固定路径  
2. 在 Claude Desktop / Cursor 等宿主里配置下方 JSON  
3. Agent 可通过工具完成登录（扫码）、浏览、下载等；工具列表由 MCP 宿主自动发现

### Claude Desktop

- macOS: `~/Library/Application Support/Claude/claude_desktop_config.json`  
- Windows: `%APPDATA%\Claude\claude_desktop_config.json`

```json
{
  "mcpServers": {
    "goquark": {
      "command": "/path/to/goquark",
      "args": ["mcp"]
    }
  }
}
```

### Cursor / 其它 stdio 宿主

```json
{
  "mcpServers": {
    "goquark": {
      "command": "/path/to/goquark",
      "args": ["mcp"]
    }
  }
}
```

<details>
<summary>更多：MCP工具一览</summary>

| Tool | 说明 |
|------|------|
| `goquark_status` | 登录态 / 配置 / 版本 |
| `goquark_login` | 发起扫码登录（`method`：`quark` 夸克 APP，默认 / `wechat` 微信），返回 **明确标注** 的 `qr_url` / `qr_content` / `qr_ascii` |
| `goquark_login_poll` | 轮询扫码结果至 `logged_in` |
| `goquark_logout` | 退出登录：暂停下载，让服务端会话失效，再清本地会话，设备信息保留 |
| `goquark_device` | 本地设备信息 |
| `goquark_whoami` | 当前用户 |
| `goquark_ls` | 列目录 |
| `goquark_stat` | 路径 / fid 元数据 |
| `goquark_download` | 下载 |
| `goquark_downloads` | 下载任务列表 |
| `goquark_download_control` | 暂停 / 恢复 / 取消 |
| `goquark_download_settings` | 查看 / 修改同时下载文件数（`max_downloads`）、失败自动重试次数（`retries`），默认写入配置 |
| `goquark_check_update` | 检查更新 |
| `goquark_update` | 应用更新（`apply=true`） |

</details>

---

## 版本

| 项目 | 说明 |
|------|------|
| 唯一来源 | 仓库根目录 [`VERSION`](VERSION)（当前 **1.4.0**） |
| 构建注入 | `scripts/build.sh` / CI 通过 `-ldflags` 写入二进制 |
| 本地 `go run` | 未注入时显示 `dev` |

```bash
./scripts/version.sh   # 打印版本
./scripts/build.sh     # 带版本构建
goquark version        # 查看已注入版本
```

版本号遵循语义化版本：只含修复的发布加最后一位（1.1.0 → 1.1.1），加了或改了功能的发布加中间一位（1.1.x → 1.2.0），第一位留给不兼容的改动。1.0.6 之前每次发布都只加最后一位，从 1.1.0 起按这个规则走。

发版建议：改功能 → 确认 → 更新 `VERSION` → 打 tag `v1.4.0` → CI / Release。

---

## 技术栈

| 层级 | 选型 |
|------|------|
| 语言 | Go |
| TUI | Bubble Tea、Lip Gloss |
| 网络 | Go `net/http`、TLS |
| Agent | MCP（stdio） |
| 配置 | JSON（`~/.config/goquark/`） |

下载侧使用多连接 HTTP 与本地任务管理（队列、暂停/继续、进度 UI），目标是 **贴近真实客户端的下载速度**。

---

## 开源协议

本仓库原创代码采用 **[GNU Affero General Public License v3.0 (AGPL-3.0)](LICENSE)**。

- **要求保留版权与许可证声明**（署名）  
- **Copyleft**：修改后的版本若对外提供服务（含网络服务）或分发，须以 AGPL-3.0 提供对应源码  
- 第三方依赖各自许可证不变  
- 第三方致谢与许可证清单见 [`docs/ACKNOWLEDGMENTS.md`](docs/ACKNOWLEDGMENTS.md)  

```text
Copyright (c) 2026 ButterFuture
```

---

## 免责声明

**使用前请完整阅读。使用本软件即视为接受下列条款。**

1. **非官方** — 非夸克 / UC / 阿里产品，无任何官方担保。  
2. **学习研究** — 请勿用于违反法律或平台服务条款的行为。  
3. **风险自负** — 账号、数据、隐私、会员权益等后果由使用者承担。  
4. **版权** — 你下载与传播的内容合法性由你负责。  
5. **按现状提供** — 无适销性等担保；接口可能变更，无强制维护义务。  
6. **第三方库** — 遵守各自许可证。  

摘要见 [DISCLAIMER.md](docs/DISCLAIMER.md)。

### 权利通知

邮箱：`ButterFuture@proton.me`  
标题建议：`[GoQuark] 权利通知 / Takedown`  
请尽量提供：主体与联系方式、具体路径/提交、权利依据、希望的处理方式。

---

## 安全提示

- 勿在聊天、截图、CI 日志中泄露 `config.json` 中的 Cookie  
- 仅在可信环境运行 CLI / MCP  
- 安装二进制时请核对 Release 校验和  

---


## 参与贡献

欢迎 **Issue** 和 **Pull Request** —— Bug 修复、新功能、文档与翻译改进都欢迎。

- 提交前请跑一遍 `go build ./...`、`go vet ./...` 和 `go test -race ./...`
- 代码风格沿用 `gofmt`，新增逻辑尽量带上测试
- 涉及文件写入、路径拼接或外部输入解析的改动，请在 PR 里说明你考虑过的边界情况
  （路径穿越、符号链接、并发写同一文件等）。这类改动会被重点审查
- 请不要在提交里夹带 Cookie、token 或个人账号信息

网盘返回的文件名一律视为不可信输入：拼本地路径时逐个分量过
`download.SanitizeFilename`，不要先拼再清理。

---

## 文档目录

| 文档 | 说明 |
|------|------|
| [`docs/DISCLAIMER.md`](docs/DISCLAIMER.md) | 免责声明 |
| [`docs/CHANGELOG.md`](docs/CHANGELOG.md) | 更新日志 |
| [`docs/ACKNOWLEDGMENTS.md`](docs/ACKNOWLEDGMENTS.md) | 第三方依赖与许可证声明 |
| [`docs/README.md`](docs/README.md) | 文档索引 |
| [`LICENSE`](LICENSE) | AGPL-3.0 全文 |

## 状态

稳定可用，持续维护中。扫码登录、目录浏览、多连接下载、文件夹递归下载、下载中心、
断点续传、自动更新与 MCP 工具均已可用，各平台二进制见
[Releases](https://github.com/ButterFuture/GoQuark/releases)。

每个版本的具体改动见 [`docs/CHANGELOG.md`](docs/CHANGELOG.md)。

后续计划：CLI 与 MCP 的下载入口支持文件夹、更丰富的 MCP 能力。

---

<p align="center">
  Made with Go · AGPL-3.0 · Unofficial
</p>

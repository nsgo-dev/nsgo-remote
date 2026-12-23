<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="../../.github/banner/zh-dark.webp">
    <img src="../../.github/banner/zh-light.webp" alt="NSGo Remote：低延迟远程桌面，跑在你自己的 VPN 或隧道上" width="100%">
  </picture>
</p>

<p align="center">
  <a href="../../README.md">English</a> |
  <strong>简体中文</strong>
</p>

<p align="center">
  <a href="https://github.com/oneo-me"><img alt="GitHub" src="https://img.shields.io/badge/GitHub-oneo--me-181717?logo=github&logoColor=white"></a>
  <a href="https://oneo.me"><img alt="博客" src="https://img.shields.io/badge/%E5%8D%9A%E5%AE%A2-oneo.me-0969da"></a>
  <a href="https://x.com/oneo666"><img alt="X" src="https://img.shields.io/badge/X-%40oneo666-000000?logo=x&logoColor=white"></a>
  <a href="https://github.com/sponsors/oneo-me"><img alt="GitHub 赞助" src="https://img.shields.io/badge/GitHub%20%E8%B5%9E%E5%8A%A9-ea4aaa?logo=githubsponsors&logoColor=white"></a>
</p>

<p align="center">
  基于 <a href="https://github.com/nsgo-dev/nsgo">NSGo</a> 的低延迟远程桌面，跑在你已有的 VPN 或隧道上。服务端的显示跟随你查看它的窗口尺寸，在 macOS 和 Hyprland 上借助虚拟显示器精确匹配，离开后恢复原来的模式。
</p>

## 功能

- 一个应用：可从 Windows、macOS、Linux 和 iOS 连接；在设置里打开服务端，就能共享 Windows、macOS 或 Linux 桌面，Linux 上可以是 GNOME、KDE、X11 或 Hyprland 等 wlroots 合成器。
- 硬件视频编解码，光标由客户端绘制。
- 服务端分辨率跟随控制端窗口，会话结束后还原。
- 只读模式与多客户端共享：可仅查看屏幕而不发送输入或改变显示，可将服务端设为只读，也可同时向多个只读观看者共享画面。
- 没有账号和中继：通过你已有的 VPN 或隧道，按 IP 地址和端口连接。
- 剪贴板同步文字、图片和文件，每个连接可设为双向或单向；任意大小的文件可以双向发送：拖到会话上或在会话里选择的文件发到服务端的桌面，从服务端托盘发送的文件到客户端的“下载”文件夹。
- 关闭窗口后，应用和它的服务端在托盘中继续运行。
- 提供 Go 库，可把服务端或客户端会话放进你自己的 NSGo 应用。

## 安装

用 [Go](https://go.dev/dl/) 1.27.5 或更新版本构建安装包：`cd app && go tool nsgo build` 会在 `app/dist/releases` 里生成 macOS 的磁盘映像、Windows 的安装程序，以及 Linux 的 Debian 包、Arch 包和 AppImage。每个包都带有 NSGo Media 的 FFmpeg 库，它们的许可证在 `THIRD_PARTY_NOTICES.txt` 里。

## 使用

- **连接。** 添加连接，填写名称、IP 地址和端口（默认 47100），然后连接。每个会话都在独立窗口中打开，支持全屏。
- **只读查看。** 在连接设置里开启“只读模式”可仅查看而不发送输入；服务端允许控制时，也可在会话栏或“显示”菜单中随时切换只读。
- **查看链路。** 会话窗口“显示”菜单里的“统计信息”或 Ctrl+Alt+Shift+S（Mac 上为 Control+Option+Shift+S）会显示往返时间、延迟、帧率、码率、编码和丢帧。
- **共享这台电脑。** 在设置里打开“允许远程控制本机”并设置监听地址（如 `0.0.0.0` 或 VPN 地址，默认 `127.0.0.1`）。可开启“只读模式”仅共享画面，或开启“允许多个连接”让多个观看者同时加入。
- **放行端口。** 在防火墙里放行服务端的端口。在 macOS 上，按提示给应用授予屏幕录制权限，启用远程控制时再授予辅助功能权限。
- **发送文件。** 把文件和文件夹拖到会话上，或点会话栏里的“发送文件”，它们会出现在服务端的桌面上。服务端的托盘可以把文件发到已连接客户端的“下载”文件夹。传输在发起的一端显示进度，并且可以取消。
- **保持运行。** 关闭窗口后服务端在托盘中继续运行，托盘菜单会列出已连接的客户端，可以断开单个或全部客户端，或退出；打开“登录时启动”后，应用会在登录时直接启动到托盘。

[需求](../requirements.md)说明最终版本包含什么；计划中的工作记录在 [GitHub Issues](https://github.com/oneo-me/nsgo-remote/issues) 里。

## 库

`host.Host` 共享这台电脑，可用 `Start` 监听 TCP，或用 `Serve` 服务任意 `io.ReadWriteCloser`；`client.SessionView` 在 NSGo 视图里显示服务端，走它的 `Dial` 打开的字节流：

```go
h := &host.Host{}
err := h.Start(host.DefaultAddress) // 或 h.Serve(ctx, stream, "peer")

client.SessionView{Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp", "10.0.0.2:47100")
}}
```

`server` 和 `client.Connect` 是它们底下的会话，供别的宿主和视图使用。

## 开发

在存储库根目录运行：

```sh
go tool nsgo check              # 检查所有包
go tool nsgo test               # 运行所有包的测试
NSGO_REMOTE_MACOS=1 go test ./host ./internal/audio ./internal/clipboard -run MacOS  # 在 Mac 上往文本编辑里打字、切换显示模式、添加虚拟显示器、采集声音并读写剪贴板
set NSGO_REMOTE_WINDOWS=1 && go test ./host ./client ./internal/clipboard -run Windows  # 在 Windows 桌面会话里，NSGO_MEDIA_FFMPEG 指向 NSGo Media 的 FFmpeg：往一个窗口里打字、传输桌面、切换显示模式、读写剪贴板并把文件拖到桌面
go run ./drivers/winhid/cmd/winhid install  # 在 Windows 上以管理员身份：安装可选的 HID 驱动，服务端随后通过它注入输入（uninstall、status）
drivers\winhid\driver\build.cmd  # 在装有 WDK 的 Windows 上：把驱动包重新构建到 drivers/winhid/amd64
NSGO_REMOTE_LINUX=1 go test ./host ./client ./internal/clipboard -run Linux  # 在 Hyprland 上，NSGO_MEDIA_FFMPEG 指向 NSGo Media 的 FFmpeg：往 foot 里打字、点击，串流桌面、切换输出模式、添加无头输出并读写剪贴板
NSGO_REMOTE_X11=1 go test ./host ./internal/clipboard -run X11  # 在 DISPLAY 指向的 X11 显示上，NSGO_MEDIA_FFMPEG 指向 NSGo Media 的 FFmpeg：向窗口注入输入、串流显示、切换主输出的模式（Xvfb 不能切换）并读写剪贴板，装有 xclip 时也与它互通
NSGO_REMOTE_PORTAL=1 go test ./host -run Portal  # 在 GNOME 或 KDE 上，NSGO_MEDIA_FFMPEG 指向 NSGo Media 的 FFmpeg：先在门户对话框里共享一次桌面，再往 foot 里打字、点击，串流桌面并切换显示器模式
NSGO_REMOTE_LATENCY=10.0.0.2:47100 go test ./client -run TestLatency -v  # NSGO_MEDIA_FFMPEG 指向 NSGo Media 的 FFmpeg：在服务端屏幕变化时测量从采集到绘制的延迟
NSGO_REMOTE_DRAW_SERVE=127.0.0.1:47188 go test ./client -run TestDrawServe  # 配合 NSGO_MEDIA_FFMPEG：提供以 60 fps 变化的 4K 画面（其他尺寸用 NSGO_REMOTE_DRAW_SIZE），直到停止
go tool nsgo test -target macos -run TestDrawCost -env NSGO_REMOTE_DRAW=127.0.0.1:47188 -env NSGO_MEDIA_FFMPEG=… ./client  # 先在 GPU 上、再通过 core.Image 绘制它，报告客户端的 CPU 占用和延迟
cd app && go tool nsgo dev      # 运行 NSGo Remote，它是独立模块；也在那里检查和测试
cd app && go tool nsgo build -target ios  # iPhone 包，包含 FFmpeg 的 frameworks
cd app && NSGO_REMOTE_ADDRESS=127.0.0.1:47100 go tool nsgo test -run TestRemote  # 等到在应用设置里开启的服务端的画面；配合 -target ios_simulator、用 -env 传入它和指向解压后模拟器 frameworks 的 NSGO_MEDIA_FFMPEG 时，TestRemoteInput 向服务端打字并点按
```

设计见 [ARCHITECTURE.md](../../ARCHITECTURE.md)，协作方式见 [AGENTS.md](../../AGENTS.md)。

## 许可证

本项目以 [Apache License 2.0](../../LICENSE) 授权。所用的 FFmpeg 库来自 NSGo Media，以 LGPL 2.1 或更新版本授权。

除非你明确声明，否则你提交给本项目的任何贡献，按 Apache-2.0 许可证的定义，均以 Apache-2.0 授权，不附加任何额外条款或条件。

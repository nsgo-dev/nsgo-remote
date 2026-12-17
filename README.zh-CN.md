<p align="center">
  <img src="assets/icon.png" alt="NSGo Remote" width="128">
</p>

<h1 align="center">NSGo Remote</h1>

<p align="center">
  <strong>简体中文</strong> |
  <a href="README.md">English</a>
</p>

<p align="center">
  <a href="https://github.com/oneo-me"><img alt="GitHub" src="https://img.shields.io/badge/GitHub-oneo--me-181717?logo=github&logoColor=white"></a>
  <a href="https://oneo.me"><img alt="博客" src="https://img.shields.io/badge/%E5%8D%9A%E5%AE%A2-oneo.me-0969da"></a>
  <a href="https://x.com/oneo666"><img alt="X" src="https://img.shields.io/badge/X-%40oneo666-000000?logo=x&logoColor=white"></a>
  <a href="https://github.com/sponsors/oneo-me"><img alt="GitHub 赞助" src="https://img.shields.io/badge/GitHub%20%E8%B5%9E%E5%8A%A9-ea4aaa?logo=githubsponsors&logoColor=white"></a>
</p>

<p align="center">
  基于 <a href="https://github.com/nsgo-dev/nsgo">NSGo</a> 的低延迟远程桌面，跑在你已有的 VPN 或隧道上。服务端的显示跟随你查看它的窗口尺寸，离开后恢复原来的模式。
</p>

## 状态

开发中，目前已有协议、库的会话、可嵌入的无界面公开 `host` 包（支持 TCP 监听 `Start` 和直接服务任意字节流 `Serve`）、带 H.264 解码的 `client.View` 与 `client.SessionView`、macOS 和 Windows 完整服务端（屏幕采集、硬件 H.264 编码、光标、输入注入、显示模式，以及双向同步剪贴板的文字、图片和文件），把拖到客户端上的文件发给服务端，Linux wlroots 服务端（屏幕采集、经 VAAPI 或 OpenH264 的 H.264 编码、光标、输入注入和显示模式），以及 Windows、macOS、Linux 和 iOS 上的 NSGo Remote；它的桌面版自带服务端，在设置里开启，并在托盘里继续运行。[需求](docs/requirements.md)说明最终版本做什么，[路线图](docs/roadmap.md)说明按什么顺序做。

## 功能

- 一个应用：可从 Windows、macOS、Linux 和 iOS 连接；在设置里打开服务端，就能共享 Windows、macOS 或 Linux 桌面。
- 硬件视频编解码，光标由客户端绘制。
- 服务端分辨率跟随客户端窗口，会话结束后还原。
- 没有账号和中继：通过你已有的 VPN 或隧道，按 IP 地址和端口连接。
- 剪贴板双向同步文字、图片和文件，拖到会话上的文件会发到服务端的桌面。
- 关闭窗口后，应用和它的服务端在托盘中继续运行。
- 提供 Go 库，可把服务端或客户端会话放进你自己的 NSGo 应用。

## 开发

需要 [Go](https://go.dev/dl/) 1.27.5 或更新版本，在存储库根目录运行：

```sh
go tool nsgo check              # 检查所有包
go tool nsgo test               # 运行所有包的测试
NSGO_REMOTE_MACOS=1 go test ./host ./internal/clipboard -run MacOS  # 在 Mac 上往文本编辑里打字、切换显示模式并读写剪贴板
set NSGO_REMOTE_WINDOWS=1 && go test ./host ./client ./internal/clipboard -run Windows  # 在 Windows 桌面会话里，NSGO_MEDIA_FFMPEG 指向 NSGo Media 的 FFmpeg：往一个窗口里打字、传输桌面、切换显示模式、读写剪贴板并把文件拖到桌面
NSGO_REMOTE_LINUX=1 go test ./host -run Linux  # 在 Hyprland 上，NSGO_MEDIA_FFMPEG 指向 NSGo Media 的 FFmpeg：往 foot 里打字、点击，串流桌面并切换输出模式
cd app && go tool nsgo dev      # 运行 NSGo Remote，它是独立模块，在设置里开启服务端；也在那里检查和测试
cd app && go tool nsgo build    # 把应用打包到 app/dist
cd app && go tool nsgo build -target ios  # iPhone 包，包含 FFmpeg 的 frameworks
cd app && NSGO_REMOTE_ADDRESS=127.0.0.1:47100 go tool nsgo test -run TestRemote  # 等到在应用设置里开启的服务端的画面，比如用 ssh -L 47100:127.0.0.1:47100 pc 转发过来的；配合 -target ios_simulator、用 -env 传入它和指向解压后模拟器 frameworks 的 NSGO_MEDIA_FFMPEG 时，TestRemoteInput 向服务端打字并点按
```

设计见 [ARCHITECTURE.md](ARCHITECTURE.md)，协作方式见 [AGENTS.md](AGENTS.md)。

## 许可证

本项目以 [MIT 许可证](LICENSE) 授权。所用的 FFmpeg 库来自 NSGo Media，以 LGPL 2.1 或更新版本授权。

除非你明确声明，否则你提交的任何贡献均以 MIT 许可证授权，不附加任何额外条款或条件。

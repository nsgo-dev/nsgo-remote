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
  <a href="https://nsgo.dev/zh/remote/"><img alt="官网" src="https://img.shields.io/badge/%E5%AE%98%E7%BD%91-nsgo.dev%2Fremote-0969da"></a>
  <a href="https://nsgo.dev/zh/remote/docs/"><img alt="文档" src="https://img.shields.io/badge/%E6%96%87%E6%A1%A3-nsgo.dev%2Fremote-0969da"></a>
  <a href="https://nsgo.dev/sponsors/"><img alt="赞助" src="https://img.shields.io/badge/%E8%B5%9E%E5%8A%A9-nsgo.dev-ea4aaa?logo=githubsponsors&logoColor=white"></a>
</p>

<p align="center">
  低延迟远程桌面，适合已经能通过 VPN 或隧道访问自己机器的人。它既是应用，也是 Go 库，基于 <a href="https://github.com/nsgo-dev/nsgo">NSGo</a> 构建。
</p>

## 功能

- 同一个应用，既能从 Windows、macOS、Linux 和 iOS 连接，也能共享 Windows、macOS 或 Linux 桌面。
- 服务端的显示跟随你的窗口尺寸，离开后恢复原来的模式。
- 硬件 H.264、HEVC 和 AV1，码率和帧率跟随链路调整。
- 在客户端播放服务端的声音，剪贴板和文件双向互通。
- 一个客户端控制，其他客户端观看；服务端和单个连接都可以设为只读。
- 没有账号、设备发现和中继：按 IP 地址和端口连接。

## 安装

目前还没有发布安装包。请用 [Go](https://go.dev/dl/) 1.27.5 或更新版本，从存储库根目录构建：

```sh
cd app
go tool nsgo build              # macOS、Windows 和 Linux 安装包，在 app/dist/releases 里
go tool nsgo build -target ios  # iPhone 和 iPad 安装包
```

Linux 服务端需要 GNOME、KDE、X11，或 Hyprland 等 wlroots 合成器。

## 快速开始

1. 在要共享的电脑上打开“设置”，把 **IP 地址**设为它的 VPN 地址，或用 `0.0.0.0` 监听所有网络。默认的 `127.0.0.1` 只接受来自本机的连接，例如隧道转发来的连接。
2. 打开**允许远程控制本机**，并按系统提示授予权限。
3. 在这台电脑的防火墙里放行 47100 端口。
4. 在另一台设备上选择**添加连接**，填写服务端的 IP 地址和端口，然后连接。

服务端不要求密码，也不加密：能访问这个端口的人都能使用它。只在受 VPN 或隧道保护的地址上监听。

拖到会话上的文件会出现在服务端的桌面上。关闭应用窗口后，服务端仍在托盘中运行；托盘菜单可以回传文件、断开客户端和退出应用。

## 库

`host.Host` 共享这台电脑，`client.SessionView` 在 NSGo 视图里显示服务端：

```go
h := &host.Host{}
err := h.Start(host.DefaultAddress) // 或 h.Serve(ctx, stream, "peer")

view := client.SessionView{Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp", "10.0.0.2:47100")
}}
```

两者都能跑在任意可靠、有序的 `io.ReadWriteCloser` 上，不限于 TCP。要实现自己的宿主或视图，使用底层的会话：`server.Server` 和 `client.Connect`。

## 开发

在存储库根目录运行：

```sh
go tool nsgo check  # 检查所有包
go tool nsgo test   # 运行无界面测试
```

应用是独立模块，有自己的检查和测试。在 `app` 目录运行：

```sh
go tool nsgo check
go tool nsgo test
go tool nsgo dev    # 运行应用
```

改动平台后端时，还要跑[真实桌面上的测试](../../ARCHITECTURE.md#verification)。

设计见 [ARCHITECTURE.md](../../ARCHITECTURE.md)，范围见[需求](../requirements.md)，协作方式见 [AGENTS.md](../../AGENTS.md)。缺陷、提案和计划中的工作都在 [GitHub Issues](https://github.com/nsgo-dev/nsgo-remote/issues) 里。

## 许可证

本项目以 [Apache License 2.0](../../LICENSE) 授权。安装包里的 FFmpeg 库来自 [NSGo Media](https://github.com/nsgo-dev/nsgo-media)，以 LGPL 2.1 或更新版本授权；每个安装包都在 `THIRD_PARTY_NOTICES.txt` 里列出许可证。

除非你明确声明，否则你提交给本项目的任何贡献，按 Apache-2.0 许可证的定义，均以 Apache-2.0 授权，不附加任何额外条款或条件。

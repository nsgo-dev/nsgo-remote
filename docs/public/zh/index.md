---
title: 简介
description: 基于 NSGo 和 NSGo Media 构建的低延迟远程桌面应用与 Go 库，专为自有 VPN 或隧道设计。
group: 使用 NSGo Remote
order: 1
---

NSGo Remote 是一款基于 [NSGo](https://github.com/nsgo-dev/nsgo) 和 [NSGo Media](https://github.com/nsgo-dev/nsgo-media) 构建的低延迟远程桌面应用和 Go 库。它专为已经通过 VPN、SSH 端口转发或隧道访问自己机器的人而设计，只做远程桌面本身，把链路速度发挥到极致。

## 支持的平台

| 角色 | 平台 | 说明 |
| --- | --- | --- |
| 服务端 | Windows、macOS、Linux | 内置于桌面应用；Linux 需要 GNOME、KDE、X11 或 wlroots 合成器（如 Hyprland、Sway） |
| 客户端 | Windows、macOS、Linux、iOS、iPadOS | Android 尚未构建（[#75](https://github.com/nsgo-dev/nsgo-remote/issues/75)） |

## 核心特性

- **显示跟随窗口：** 服务端显示器会跟随客户端窗口的尺寸与缩放比例——在 macOS 和 Hyprland 上可通过虚拟显示器精确匹配——并在会话结束时恢复原有模式。
- **硬件视频编码：** 支持硬件 H.264、HEVC 和 AV1（无硬件支持时回退软件编解码），码率和帧率随链路状况动态调整。
- **声音、剪贴板与文件传输：** 在客户端播放服务端声音，双向同步文字、图片与剪贴板文件，并支持双向传输任意大小的文件和文件夹。
- **只读与多客户端共享：** 最多一个客户端控制桌面，其他客户端可作为只读观看者加入；服务端与单个连接均可开启只读模式。
- **自带传输通道：** 没有账号、设备发现、中继服务器或内置加密——直接通过你的 VPN 或隧道按 IP 地址和端口连接。
- **可嵌入的 Go 库：** 使用 `host.Host` 嵌入无界面服务端，或使用 `client.SessionView` 在 NSGo 应用中嵌入客户端视图，支持任意可靠、有序的 `io.ReadWriteCloser`。

## 从哪里开始

1. [安装](install.md) — 从源码构建桌面端或 iOS 安装包。
2. [快速开始](getting-started.md) — 开启服务端、授予系统权限、配置防火墙并建立连接。
3. [使用应用](app.md) — 显示器、编码、声音、剪贴板、文件传输、只读共享与 iOS 操作。
4. [网络与安全](security.md) — 如何通过 SSH、WireGuard、Tailscale 或 frp 安全使用。
5. [Go 库](library.md) — 在自己的 Go 程序中嵌入 NSGo Remote 服务端或客户端视图。

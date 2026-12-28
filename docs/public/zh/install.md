---
title: 安装
description: 使用 Go 和 NSGo CLI 从源码构建 NSGo Remote 的桌面端与 iOS 安装包。
group: 使用 NSGo Remote
order: 2
---

目前尚未发布预构建安装包。请使用 [Go](https://go.dev/dl/) 1.27.5 或更新版本从源码构建 NSGo Remote。

## 构建桌面端与 iOS 安装包

在存储库根目录运行：

```sh
cd app
go tool nsgo build              # 在 app/dist/releases 中生成 macOS、Windows 和 Linux 安装包
go tool nsgo build -target ios  # 生成 iPhone 和 iPad 安装包
```

默认的 `go tool nsgo build` 会在 `app/dist/releases` 中打包 `macos_arm64`、`macos_x64`、`windows_x64` 和 `linux_x64` 目标。macOS 应用默认不签名；在 Mac 上可加 `-sign -` 做临时（ad hoc）签名，或用 `-sign <identity>` 以自己的身份签名。

如果只是在开发时直接运行桌面应用而无需打包：

```sh
cd app
go tool nsgo dev
```

## Linux 服务端环境要求

要共享 Linux 桌面，宿主机需运行以下桌面环境之一：

- **GNOME** 或 **KDE**（通过 xdg-desktop-portal 完成采集、光标与输入注入）
- **wlroots 合成器**，例如 Hyprland 或 Sway
- **X11**

## FFmpeg 与许可证

NSGo Remote 采用 [Apache License 2.0](../../../LICENSE) 授权。

安装包中附带的 FFmpeg 动态库来自 [NSGo Media](https://github.com/nsgo-dev/nsgo-media)，仅包含以 LGPL 2.1 或更新版本授权的 LGPL 组件。每个安装包都在 `THIRD_PARTY_NOTICES.txt` 中列出了完整的第三方许可证声明。

接下来请阅读[快速开始](getting-started.md)以配置第一个连接。

---
title: 开发与测试
description: 运行 NSGo Remote 的静态检查、无界面测试、真实桌面验证测试以及延迟与绘制基准。
group: Go 库
order: 3
---

NSGo Remote 使用 [Go](https://go.dev/dl/) 1.27.5 或更新版本，以及通过 `go tool nsgo` 调用的 NSGo CLI。`app/` 下的应用是一个独立的 Go 模块。

## 静态检查与无界面测试

在存储库根目录运行：

```sh
go tool nsgo check  # 检查所有包
go tool nsgo test   # 运行无界面单元测试与集成测试
```

在 `app/` 目录运行：

```sh
go tool nsgo check
go tool nsgo test
go tool nsgo dev    # 以开发模式运行应用
```

无界面测试覆盖线协议、会话逻辑、基于内存流与模拟显示器的 `host.Host`、对接模拟服务端的 X11 / portal / D-Bus 客户端，以及运行在 NSGo 软件渲染设备（或 `-target macos` 下的 Metal）上的画面着色器。

## 测试用的 FFmpeg（`NSGO_MEDIA_FFMPEG`）

如果系统未自带可加载的 FFmpeg 库，请在运行测试前将环境变量 `NSGO_MEDIA_FFMPEG` 指向 [NSGo Media 的 FFmpeg](https://nsgo.dev/media/docs/core/ffmpeg/) 动态库所在目录。

## 真实桌面测试

修改平台后端后必须在真实桌面上验证。这些测试会向窗口输入内容、切换显示模式、采集屏幕并读写剪贴板，运行期间请勿操作机器：

| 桌面环境 | 命令 |
| --- | --- |
| macOS | `NSGO_REMOTE_MACOS=1 go test -p 1 ./host ./internal/... -run Mac` |
| Windows 11（桌面会话中） | `set NSGO_REMOTE_WINDOWS=1&& go test -p 1 ./host ./client ./internal/... -run Windows` |
| Hyprland（需安装 `foot`） | `NSGO_REMOTE_LINUX=1 go test -p 1 ./host ./client ./internal/... -run Linux` |
| X11（指定 `DISPLAY`） | `NSGO_REMOTE_X11=1 go test -p 1 ./host ./internal/... -run X11` |
| GNOME 或 KDE（需安装 `foot`） | `NSGO_REMOTE_PORTAL=1 go test -p 1 ./host -run Portal` |

- **GNOME / KDE：** 首次运行时需确认一次桌面门户权限弹窗。
- **X11：** 需在真实 Xorg 或 Xorg dummy 驱动下测试（Xvfb 无法切换显示模式）。
- **Windows：** 以管理员权限运行可同时测试可选的 [Windows HID 驱动](windows-hid.md)。

要针对正在运行的服务端测试应用端到端行为，在 `app/` 目录设置 `NSGO_REMOTE_ADDRESS` 为服务端地址（`host:port`）并运行：

```sh
NSGO_REMOTE_ADDRESS=10.0.0.2:47100 go tool nsgo test -run TestRemote
```

配合 `-target ios_simulator` 时，通过 `-env` 传入 `NSGO_REMOTE_ADDRESS` 以及指向解压后模拟器 framework 的 `NSGO_MEDIA_FFMPEG`。

## 延迟与绘制基准

### 端到端延迟（`TestLatency`）

测量从服务端采集画面到客户端解码就绪的耗时（请保持服务端屏幕上有持续变化的内容，因为仅在画面变化时才会发帧）：

```sh
NSGO_REMOTE_LATENCY=10.0.0.2:47100 go test ./client -run TestLatency -v
```

### 客户端绘制开销（`TestDrawCost`）

使用 `TestDrawServe` 发送预编码循环流，单独测量客户端通过 `gpu.View` 与 `core.Image` 绘制的开销：

```sh
NSGO_REMOTE_DRAW_SERVE=127.0.0.1:47188 go test ./client -run TestDrawServe -timeout 0
go tool nsgo test -target macos -run TestDrawCost -env NSGO_REMOTE_DRAW=127.0.0.1:47188 -env NSGO_REMOTE_DRAW_TIME=30s ./client
```

若系统没有可加载的 FFmpeg，同样通过 `-env` 传入 `NSGO_MEDIA_FFMPEG`。

## 延伸阅读

- [架构总览](../../../ARCHITECTURE.md)
- [需求与范围](../../../docs/requirements.md)
- [性能测量](../../../docs/architecture/performance.md)
- [协作规范](../../../AGENTS.md)

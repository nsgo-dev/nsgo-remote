---
title: Go 库
description: 使用 host.Host 嵌入服务端、使用 client.SessionView 嵌入客户端视图，或在任意 io.ReadWriteCloser 上构建自定义会话。
group: Go 库
order: 1
---

NSGo Remote 可以直接作为 Go 库嵌入你的程序。`host` 和 `server` 包不依赖 NSGo UI，因此无界面程序可以独立嵌入服务端，而 NSGo 应用可以直接嵌入 `client.SessionView`。

## 快速上手

使用 `host.Host` 启动服务端，并在 NSGo 视图中通过 `client.SessionView` 显示画面：

```go
package main

import (
	"context"
	"io"
	"net"

	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo-remote/host"
)

func startServer() (*host.Host, error) {
	h := &host.Host{}
	if err := h.Start(host.DefaultAddress); err != nil {
		return nil, err
	}
	return h, nil
}

func remoteView() client.SessionView {
	return client.SessionView{
		Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", "10.0.0.2:47100")
		},
	}
}
```

## 使用 `host.Host` 提供服务

零值的 `host.Host` 即可直接使用。调用 `Start(address)` 监听 TCP（默认地址为 `host.DefaultAddress`，即 `"127.0.0.1:47100"`），或调用 `Serve(ctx, stream, remoteAddr)` 直接在已有流上提供服务。调用 `Stop()` 会停止监听、结束全部会话并恢复被修改的显示模式。它会等到会话借用的东西（例如 GNOME 上用户的输入法）归还后才返回，因此进程可以随即退出。

| 字段 | 用途 |
| --- | --- |
| `MaxSessions` | 并发会话上限：`0` 默认为 `1`；正数限制最大并发数；负数允许不限数量的观看者与最多一个控制者同时在线。 |
| `ReadOnly` | 对所有会话强制启用只读模式。 |
| `NoVirtualDisplay` | 保持物理显示器原有模式并选择最接近分辨率，不添加虚拟显示器（macOS / Hyprland）。 |
| `KeepDisplay` | 保持显示器当前模式，不跟随客户端窗口大小。 |
| `NoAudio`、`NoClipboard`、`NoFiles` | 禁用声音采集、剪贴板同步或客户端文件拖放。 |
| `DropDir`、`TempDir`、`AdjustFile` | 自定义接收文件目录、剪贴板临时目录，以及文件写入后的权限/属主调整回调。 |
| `SendSAS` | 自定义处理客户端的 Ctrl+Alt+Del（`SendSAS`）请求，替代平台默认注入器。 |
| `PrivacyText` | 隐私屏在服务端显示器上显示的文字。不使用 NSGo 的程序要在 `host.RunMain` 里运行服务端，macOS 才能显示隐私屏。 |
| `OnPrivacyStuck` | 隐私屏该消失却在数秒后仍在（应用的主线程卡住）时调用：此时只有结束进程才能让显示器恢复，`host.RunMain` 会自动这样做。 |
| `Platform` | 替换系统默认的采集、编码、输入注入、光标和显示模式后端。 |
| `OnChange`、`OnError`、`OnDisplayError`、`OnTransfer` | 宿主状态变更、会话错误、显示跟随失败与文件传输进度的回调。 |

常用运行时方法包括 `State()`、`Sessions()`、`EndSession()`、`EndSessionByID(id)`、`Displays()`、`SelectDisplay(id)`、`SendFiles(paths)` 和 `CancelTransfer(id)`。

## 嵌入 `client.SessionView`

`client.SessionView` 实现了 `core.Node`。它会在获取首个非零布局尺寸后自动拨号，展示连接中提示、渲染实时画面与自定义浮层、在 Mac 锁屏时弹出内联解锁框，并在断开或出错时显示重连与关闭按钮。如果应用自行重连，可用 `Session.Picture` 取得最后一帧画面，在重连完成前显示。

| 字段 | 用途 |
| --- | --- |
| `Dial` | 打开连向服务端的字节流。 |
| `Decoders`、`Codec` | 自定义解码器（`nil` 时使用 `MediaDecoders()`）及可选的强制编码名（如 `"hevc"`）。 |
| `ReadOnly` | 响应式只读开关（连接前为真则在握手中声明只读；连接后可在可控制会话上动态切换本地只读）。 |
| `Clipboard`、`NoClipboard` | 控制剪贴板同步方向（`ClipboardBoth`、`ClipboardClientToServer`、`ClipboardServerToClient`、`ClipboardOff`）。 |
| `OnClipboard` | 接收服务端复制的内容，并把本端剪贴板交由应用处理；应用用 `Session.SendClipboard` 发送本端内容。 |
| `NoAudio`、`Muted` | 禁用音频协商，或响应式控制静音。 |
| `ReceiveDir`、`NoReceiveFiles` | 指定服务端发来文件的保存目录（桌面端默认为下载目录）。 |
| `OneFingerScrolls` | 让触摸操作与手机一致：单指滚动，画面大于视图时先移动画面直到边缘，轻扫后带惯性；按住不动后移动为拖拽，直接抬起为右键单击。 |
| `Trackpad` | 把触摸屏当作触控板：单指移动服务端的指针，轻点在指针处单击，先按住不动再移动则拖拽，双指在指针处滚动或右键单击。会话中可随时切换。 |
| `KeepDisplay`、`DisplayFollows` | 让服务端显示器保持自己的模式，后者为响应式：会话中切换会恢复显示器原有模式，或让它跟随视图。 |
| `Covered` | 键盘及其工具栏遮住视图底部的高度。画面会移动，让最后点按的位置保持可见，服务端显示器的尺寸不变。 |
| `Fill` | 画面与视图形状不同时，打开时放大到填满视图，例如竖屏手机上显示器的画面。 |
| `DisplaySize` | 根据视图的点数尺寸，指定向服务端显示器请求的尺寸和缩放，取代 `PictureScale`。 |
| `PictureScale`、`InvertScroll` | 相对于视图大小缩放请求的分辨率，或反转滚轮方向。 |
| `PreferSharp` | 链路跟不上时减少画面数量，而不是让画面变糊。 |
| `SaveData` | 让服务端以更低的码率发送更少的画面，链路有余量时也一样，适合按流量计费的移动网络。 |
| `PrivacyScreen`、`OnPrivacy` | 为 true 时遮住服务端自己的显示器，并得知是否已遮住，或有人在那台电脑上长按 Esc 取消了遮挡。目前只有 macOS 服务端支持。 |
| `ShowStats`、`Overlay`、`Shortcuts` | 控制统计浮层显隐、在画面上方渲染自定义节点，以及保留给宿主应用的快捷键。 |
| `Labels`、`Describe` | 覆盖默认英文界面文案和错误说明。 |
| `OnLimits` | 得知哪些操作在服务端不起作用：Linux 桌面用户只共享画面时的输入，以及此时或没有其他模式可用时的尺寸。旧版服务端不会告知。 |
| `OnState`、`OnAuth`、`OnClose`、`OnDisplays`、`OnTransfer`、`OnClipboardSkip` | 在 UI 协程触发的生命周期、锁屏认证、显示器列表与文件/剪贴板事件回调。 |

### 在手机上

让视图延伸到键盘下方并告知被遮住的高度，而不是缩小视图，这样只有旋转手机才会改变服务端显示器：

```go
view.OneFingerScrolls = func() bool { return true }
view.Trackpad = trackpad.Get        // *core.Signal[bool]
view.DisplayFollows = fitsPhone.Get // false：保持电脑原有模式
view.Fill = func() bool { return true }
view.DisplaySize = func(view core.Size) client.DisplaySize {
	w, h := float64(view.Width)*1.3, float64(view.Height)*1.3
	return client.DisplaySize{Width: int(w) * 2, Height: int(h) * 2, Scale: 2}
}
view.OnLimits = func(l client.Limits) {
	watching.Set(l.NoInput)    // 只共享了画面
	canResize.Set(!l.NoResize) // 为 false 时不提供“适配手机”
}
view.Covered = func() core.Points { return max(0, keyboardHeight()-safeBottom()) }
```

缩放固定为 2，与手机自身无关，因为有些系统只接受整数缩放。能添加虚拟显示器的服务端会给出竖屏尺寸，其他服务端选用最接近的模式。

## 自定义传输流（`io.ReadWriteCloser`）

NSGo Remote 不绑定 TCP。任何可靠、有序的 `io.ReadWriteCloser` 都可以直接驱动会话——例如 TLS 连接、SSH 通道、QUIC 流、Unix 域套接字或内存中的 `net.Pipe`：

```go
// 服务端
err := h.Serve(ctx, stream, "peer-name")

// 客户端
view := client.SessionView{
	Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
		return openCustomStream(ctx)
	},
}
```

## 底层会话接口

如果你需要在 `host.Host` 与 `client.SessionView` 之外定制采集、输入管线或客户端生命周期，可直接使用底层会话包：

- **`server.New(server.Config{...})`** — 使用自定义的 `Capturer`、`Encoders`、`Injector`、`Display`、`Cursor`、`Audio`、`Clipboard` 和 `Files` 构建 `*server.Server`，再调用 `Serve(ctx, stream)` 或 `ServeWith(ctx, stream, server.SessionOptions{...})`。
- **`client.Connect(stream, client.Config{...})`** — 直接运行握手并获取 `*client.Session`，可通过 `client.View` 或自定义 `client.Presenter` 渲染，并直接调用 `SelectDisplay`、`SendFiles`、`CancelTransfer`、`SetMuted`、`SetReadOnly`、`SetKeepDisplay`、`ResizeDisplay`、`Authenticate` 或 `SendSAS`。

关于包边界与协议规则，请参阅 [ARCHITECTURE.md](../../../ARCHITECTURE.md) 与[协议设计](../../../docs/architecture/protocol.md)。

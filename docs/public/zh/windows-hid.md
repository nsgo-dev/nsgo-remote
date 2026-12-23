---
title: Windows HID 驱动
description: 安装并管理可选的用户态 Windows HID 驱动，让远程输入能够到达拒绝 SendInput 的应用。
group: Go 库
order: 2
---

部分 Windows 应用和游戏会检测 `SendInput` 与 `SetCursorPos`，并拒绝接受模拟输入。NSGo Remote 提供可选的用户态 HID 驱动（`drivers/winhid`），为服务端创建虚拟键盘与鼠标设备，让输入走 Windows 硬件 HID 路径。

## 环境要求

- 64 位 x86 Windows（`amd64`）。
- 安装和卸载驱动需要管理员权限（提权终端）。
- 只要驱动已安装且服务端进程以管理员或 SYSTEM 权限运行，服务端就会自动使用该驱动；否则自动回退到 `SendInput`。

## 安装、查看状态与卸载

在存储库根目录的**管理员权限**终端中运行：

```sh
go run ./drivers/winhid/cmd/winhid install
go run ./drivers/winhid/cmd/winhid status
go run ./drivers/winhid/cmd/winhid uninstall
```

`status` 会输出设备是否已安装、是否已启动、设备管理器错误码（正常时为 `0`），以及驱动存储区中的 INF 名称。

## 签名与用户态运行机制

- **用户态 UMDF 2 驱动：** 基于 Windows 自带的 Virtual HID Framework（VHF）构建，项目代码不进入内核。
- **无需测试签名或关闭安全启动：** 因为驱动完全运行在用户态，无需开启 Windows 测试签名模式，也无需关闭 Secure Boot。
- **本机自签名：** 安装过程会先校验预构建目录（catalog）的文件哈希，然后仅针对本机生成证书（`CN=NSGo Remote HID Local Signer`）、信任其公钥、签署目录并立即销毁私钥。
- **彻底卸载：** `uninstall` 会移除根枚举设备、驱动存储区中的驱动包，以及安装过程中创建的所有证书。

## 使用驱动时的输入行为

驱动向系统暴露三个 HID 设备——键盘、用于定位指针的绝对鼠标，以及负责移动、滚轮和按键的相对鼠标——并仅接受来自 `SYSTEM` 和 `Administrators` 的输入报告。

驱动启用期间，NSGo Remote 不会调用 `SendInput` 或 `SetCursorPos`。输入文本时会先写入剪贴板再按下 `Ctrl+V`（同时标记跳过剪贴板历史，粘贴完成后恢复原剪贴板内容）；在 Windows 安全桌面上则不触碰剪贴板，改为直接按键盘布局逐字键入。

关于驱动源码与 WDK 编译步骤，请参阅 [Windows HID 驱动架构](../../../docs/architecture/winhid.md)。

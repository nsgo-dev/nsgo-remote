# Performance

What the stream costs, as measured on real machines. Read this before changing capture, encoding, the send queue or how the client draws the picture, and measure again after.

## Latency

`client`'s `TestLatency` measures end-to-end latency, from each picture's capture to its decoded copy ready to draw, on the server's clock as the heartbeats estimate it; drawing then waits at most one refresh. For the first version, installed packages served from the tray over the local network, for 30 seconds of a terminal printing every 10 ms:

| Server | Client | Encoder | Picture | Rate | Median | 95th percentile |
| --- | --- | --- | --- | --- | --- | --- |
| macOS on an M1 Max | Windows 11 | `h264_videotoolbox` | 1920×1080 | 57 fps | 11.8 ms | 18.5 ms |
| Windows 11 in a QEMU VM without a GPU | the Mac | `h264_mf` | 1280×800 | 20 fps | 31.7 ms | 50.3 ms |
| Omarchy's Hyprland in a QEMU VM without VAAPI | the Mac | `libopenh264` | 1920×1080 | 56 fps | 27.3 ms | 39.5 ms |

## Codecs

On the M1 Max, VideoToolbox's HEVC matched H.264's picture at about half the bit rate: for 1920×1080 of scrolling text beside a moving gradient, 38.6 dB of luma PSNR at 2.7 Mbps against H.264's 39.0 dB at 6.0 Mbps.

## Drawing

`client`'s `TestDrawCost` weighs drawing alone: a `TestDrawServe` process sends a looped H.264 stream at 60 fps, each picture stamped as sent, and the client draws it in a 2560×1440-pixel macOS window, on the GPU and through `core.Image`, reporting its CPU and each picture's time until the platform has it. On the M1 Max, for 30 seconds each:

| Picture | Drawn through | Drawn | Client CPU | Median | 95th percentile |
| --- | --- | --- | --- | --- | --- |
| 3840×2160 | `gpu.View` | 59.8 fps | 31% of a core | 11.4 ms | 12.4 ms |
| 3840×2160 | `core.Image` | 25.8 fps | 163% | 15.5 ms | 130.9 ms |
| 1920×1080 | `gpu.View` | 57.3 fps | 21% | 6.6 ms | 7.6 ms |
| 1920×1080 | `core.Image` | 60.0 fps | 72% | 16.2 ms | 16.8 ms |

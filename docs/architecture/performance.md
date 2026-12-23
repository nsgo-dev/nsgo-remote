# Performance

What the stream costs, measured on real machines. Measure again after changing capture, encoding, the send queue or how the client draws, and update the numbers here.

## Latency

`TestLatency` measures from a picture's capture to its decoded copy, ready to draw, on the server's clock as the heartbeats estimate it. Drawing then waits at most one refresh. Keep something moving on the server's screen, since only changes send pictures:

```sh
NSGO_REMOTE_LATENCY=10.0.0.2:47100 go test ./client -run TestLatency -v
```

The first version, over the local network, with a terminal printing every 10 ms for 30 seconds:

| Server | Client | Encoder | Picture | Rate | Median | 95th percentile |
| --- | --- | --- | --- | --- | --- | --- |
| macOS on an M1 Max | Windows 11 | `h264_videotoolbox` | 1920×1080 | 57 fps | 11.8 ms | 18.5 ms |
| Windows 11 in a QEMU VM without a GPU | the Mac | `h264_mf` | 1280×800 | 20 fps | 31.7 ms | 50.3 ms |
| Hyprland in a QEMU VM without VAAPI | the Mac | `libopenh264` | 1920×1080 | 56 fps | 27.3 ms | 39.5 ms |

## Codecs

On the M1 Max, VideoToolbox's HEVC matches H.264's picture at about half the bit rate. The picture was 1920×1080 of scrolling text beside a moving gradient:

| Codec | Bit rate | Luma PSNR |
| --- | --- | --- |
| HEVC | 2.7 Mbps | 38.6 dB |
| H.264 | 6.0 Mbps | 39.0 dB |

## Drawing

`TestDrawCost` weighs drawing alone, on the GPU and through `core.Image`. It reports the client's CPU and the time until the platform has each picture. `TestDrawServe` feeds it from another process, with a loop encoded beforehand, so the encoder's speed plays no part:

```sh
NSGO_REMOTE_DRAW_SERVE=127.0.0.1:47188 go test ./client -run TestDrawServe -timeout 0
go tool nsgo test -target macos -run TestDrawCost -env NSGO_REMOTE_DRAW=127.0.0.1:47188 -env NSGO_REMOTE_DRAW_TIME=30s ./client
```

Pass `NSGO_MEDIA_FFMPEG` through `-env` too where the system has no FFmpeg to load. At 60 fps in a window of 2560×1440 pixels on the M1 Max, for 30 seconds each:

| Picture | Drawn through | Drawn | Client CPU | Median | 95th percentile |
| --- | --- | --- | --- | --- | --- |
| 3840×2160 | `gpu.View` | 59.8 fps | 31% of a core | 11.4 ms | 12.4 ms |
| 3840×2160 | `core.Image` | 25.8 fps | 163% | 15.5 ms | 130.9 ms |
| 1920×1080 | `gpu.View` | 57.3 fps | 21% | 6.6 ms | 7.6 ms |
| 1920×1080 | `core.Image` | 60.0 fps | 72% | 16.2 ms | 16.8 ms |

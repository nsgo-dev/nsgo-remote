# Protocol

The protocol runs over one reliable, ordered byte stream the user provides: a pipe to `ssh`, a TCP connection through a VPN, anything an `io.ReadWriteCloser` wraps. It assumes nothing else of the stream, so it carries its own versioning, framing and liveness. Read this before changing messages, the handshake or how sends are ordered.

## Shape

Each message is a frame with its type and length, so a reader can skip types it does not know. The first frames are the handshake: each end sends its protocol version and capabilities, and the session uses what both support. A version neither end can speak to ends the session with a message saying why.

| Direction | Messages |
| --- | --- |
| Client to server | View size and scale, input events, keyframe requests, heartbeats |
| Server to client | Picture size, encoded access units with their capture time, cursor shape and position, heartbeat replies, the reason a session ends |

## Why one stream

A user's channel usually gives one stream, so the protocol never needs a second connection. The cost is head-of-line blocking: bytes of a large frame already written delay what follows. The send queue limits that cost instead of hiding it.

## Send queue

- Input, cursor and control messages go first, ahead of any picture data not yet written.
- At most one picture frame waits; a newer one replaces it, and the encoder learns that it was dropped.
- A dropped frame breaks the decoder's references, so the next frame sent after a drop is a keyframe or the encoder's refresh of the lost references.
- Large frames are written in chunks, so a click waits at most for one chunk.

## Liveness and latency

Heartbeats carry the sender's clock and echo the other end's, which gives the round trip without synchronized clocks. A missed run of heartbeats ends the session, so the server restores its display even when the stream never reports an error. The round trip and each frame's capture time feed the statistics overlay and, from [M2](../roadmap.md#m2-comfort), adapting the bit rate.

## Input

Keys travel as USB HID usage codes, physical keys that are the same on every system and layout. Typed text travels apart, as Unicode, for input methods and the iOS keyboard. Pointer positions are in the picture's pixels, so they stay right however the client scales the view.

# Protocol

The protocol runs over one reliable, ordered byte stream the user provides: a pipe to `ssh`, a TCP connection through a VPN, anything an `io.ReadWriteCloser` wraps. It assumes nothing else of the stream, so it carries its own versioning, framing and liveness. Read this before changing messages, the handshake or how sends are ordered.

## Shape

Each message is a frame with its type and length, so a reader can skip types it does not know. The first frames are the handshake: each end sends its protocol version, codecs and capabilities, and the session uses what both support: the first of the server's codecs the client offers, so both ends choose it without another message. A version neither end can speak to ends the session with a message saying why.

Optional features are capabilities rather than versions: an end sends a feature's messages only to a peer whose hello lists it, so a peer from before the feature keeps working without it. Capabilities come last in the hello, so an end that predates them reads none.

| Direction | Messages |
| --- | --- |
| Client to server | View size and scale, input events, Secure Attention Sequence (`TypeSAS`), unlock credentials (`TypeAuthResponse`), keyframe requests, heartbeats |
| Server to client | Encoded access units with their picture size and capture time, cursor shape and position, unlock credential requests (`TypeAuthRequest`), heartbeats, the reason a session ends |
| Server to client, by capability | The server's sound as Opus packets with their capture time |
| Both ways, by capability | Clipboard content, file transfers and their results; the server's displays and the client's choice of one |

Each access unit carries its picture's size rather than a message of its own announcing it, because control goes ahead of picture data: a size sent apart could overtake the last units of the old size.

## Why one stream

A user's channel usually gives one stream, so the protocol never needs a second connection. The cost is head-of-line blocking: bytes of a large frame already written delay what follows. The send queue limits that cost instead of hiding it.

## Send queue

- Input, cursor and control messages go first, ahead of any picture data not yet written.
- A newer view, display list, cursor shape or position, or heartbeat replaces the one still waiting, so state never piles up; input that piles up past a bound means the stream has stopped, and the session ends.
- A pointer position replaces the one just before it with the same buttons, and a delta adds to it; neither merges across a button change, so clicks keep their place among the moves.
- At most one picture frame waits; a newer one replaces it, and the encoder learns that it was dropped.
- A dropped frame breaks the decoder's references, so the units after a drop are dropped too until a keyframe, which the encoder is asked for. Refreshing only the lost references instead is a goal.
- Sound goes after control and before picture data, in a short lane that drops its oldest packet when full, so a stalled stream costs a gap rather than a growing delay.
- Large frames are written in chunks, so a click waits at most for one chunk, and sound waits at most for one chunk too.
- Clipboard and file messages go last, in a lane of a few messages whose senders wait for room, so a transfer never piles up in memory. After each picture one of their chunks gets a turn, so a busy picture never starves a transfer either.
- A receiver writes files behind its receive loop, through a queue of a few dozen chunks, so a disk that pauses delays neither the picture nor input; only one that stays stalled stops reading the stream.

## Liveness and latency

Both ends send heartbeats that carry the sender's clock and echo the other end's with how long it was held, which gives each end the round trip without synchronized clocks. A missed run of heartbeats ends the session, so the server restores its display even when the stream never reports an error.

The server adapts its bit rate and frame rate to the round trip, the frames its send queue dropped and how long pictures waited to be written, since a stream whose buffers fill shows it there first; the round trip and each frame's capture time also feed the client's statistics overlay.

## Input

Keys travel as USB HID usage codes, physical keys that are the same on every system and layout. Typed text travels apart, as Unicode, for input methods and the iOS keyboard. Pointer positions are in the picture's pixels, so they stay right however the client scales the view.

A game turning its camera hides the cursor, warps it back after every move and reads raw motion, so to it a placed pointer is a jump. While the cursor a press hid stays hidden, a client locks its pointer and sends deltas instead, to a server that announced it injects them as a mouse does. Deltas are the client's mouse motion in its physical pixels, one for one, so a game's sensitivity never changes with the window or the picture's scale.

## Read-only

Either end can announce a read-only capability in its hello: from the server it tells the client the session is server-enforced read-only, and from the client it asks for a read-only session. A session is read-only when either end announces it; a read-only server omits pointer deltas and client-to-server file uploads from its capabilities, ignores input, display-size changes and client clipboard writes, and refuses client file drops.

Read-only mode is backward-compatible with older peers, which ignore unknown capability bits: a read-only server still refuses input, display changes, clipboard writes and file uploads from an older client, and a read-only client sends a zero view and suppresses all writes against an older server.

## Displays

A server with more than one display lists them, with their place in the desktop and the one shown, to a client whose hello asks for it, and again when they change. A sole session, the controlling session, or the host itself can pick a display or all of them as a single picture mid-session and broadcast the updated list; when multiple read-only viewers are connected without a controller, none overrides the others' choice.

A server or client from before shows only the primary display. A session starts on the primary when no other session is already active, since a display shown in the last may be gone. Pointer positions stay in the picture's pixels whichever is shown, so the server alone maps them onto its desktop.

## Locked screens

On Windows, a `TypeSAS` request triggers Ctrl+Alt+Del so the client can reach the secure desktop. On macOS, when the screen is locked, the server requests credentials via `TypeAuthRequest`, receives `TypeAuthResponse`, and bridges local Screen Sharing (`127.0.0.1:5900`) over the same stream until unlock.

## Clipboard and files

Each end watches its clipboard and sends what it takes after a change: text and a PNG image as one message, or files and folders as a transfer whose files the receiver puts on its own clipboard once all have arrived. Files go eagerly rather than when pasted, since a paste on one end cannot wait on the stream; a copy over 256 MB sends its text and the size it left behind instead. Content an end applied from the other is never sent back, and a newer copy cancels the transfer of an older one.

A client that sends its clipboard but takes none says so in its hello, so the server never reads its own; a server from before that sends anyway, and the client drops it and refuses its files. Because the clipboard's messages and transfers share the ordered bulk lane, the other end applies them in the order they were copied.

Files a user sends, dropped on or picked in the client or sent by the server, go as a transfer to the receiver's drop folder. A client takes the server's only when its hello announces it, so a server never sends files to a client from before them.

A transfer is a start announcing its kind and size, then each entry by relative path with its data, then an end. The receiver answers with a result, which also stops a sender still sending when it refuses or fails. Received names never replace a file: a dropped entry that collides takes the next free name such as `name (2).ext`, and paths that climb out of the destination are refused. Canceling on either end, or the session ending, removes what was written.

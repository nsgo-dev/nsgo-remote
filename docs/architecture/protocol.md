# Protocol

The protocol runs over one reliable, ordered byte stream the user provides. It assumes nothing else of the stream, so it carries its own versioning, framing and liveness.

## Compatibility

The first frames are a handshake, in which each end says which versions, codecs and capabilities it has. Both ends derive the codec from the two lists, the server's preference first, so no further message settles it. Ends without a common version part with a message saying why.

These rules keep old and new ends talking:

- Add an optional feature as a capability, never as a version, and send its messages only to a peer that announced it.
- Never renumber a message type, and add fields only at a message's end. Readers skip types and trailing bytes they do not know.
- Keep a peer that lacks a feature working without it: one that predates displays sees the primary one, and one that predates sound hears none.

## Why one stream

A user's channel usually gives one stream, so the protocol never needs a second. The cost is head-of-line blocking: bytes of a large frame already written delay what follows. The send queue limits that cost.

## Send queue

Messages go in this order:

| Lane | When the stream falls behind |
| --- | --- |
| Input, cursor and control | State replaces its older self; input that still piles up means the stream has stopped, and the session ends |
| Sound | The oldest packets are dropped, which costs a gap rather than a growing delay |
| Picture | One waits, and a newer one replaces it |
| Clipboard and files | Senders wait for room, so a transfer never piles up in memory |

- Pointer moves merge only while the buttons stay the same, so a click keeps its place among them.
- A dropped picture breaks the references of those after it, so they are dropped too until the keyframe the encoder is asked for. Refreshing only the lost references is a goal.
- Pictures and files are written in chunks, so a click or a sound packet waits for one chunk at most.
- After each picture one chunk of a transfer gets a turn, so a busy picture never starves it.
- The receiver writes files behind its receive loop, so a disk that pauses delays neither the picture nor input.

A picture carries its own size instead of a message announcing it. Control goes ahead of pictures, so a size sent apart would overtake the last pictures of the old size.

## Liveness and latency

Both ends send heartbeats that echo the other's clock, which gives each the round trip without synchronized clocks. Missed heartbeats end the session, so the server restores its display even when the stream never reports an error.

The server judges the link by the round trip, the pictures dropped and how long they waited to be written. A stream whose buffers fill shows it in that wait first.

## Input

Keys travel as USB HID usages, the physical keys that are the same on every system and layout. Typed text travels apart, for input methods and touch keyboards. Pointer positions are in the picture's pixels, so they hold however the client scales the view and whichever display is shown.

A game turning its camera hides the cursor, warps it back after every move and reads raw motion, so a placed pointer is a jump to it. While a press keeps the cursor hidden, the client locks its pointer and sends motion instead. That motion is in the mouse's own pixels, one for one, so a game's sensitivity never changes with the window.

## Read-only

Either end can make a session read-only by announcing it. The server never relies on the client to hold back: it ignores input, view sizes and clipboard writes, and refuses uploads. A read-only client in turn sends none of these, so it is safe against a server that predates the feature.

A desktop portal lets its user share the screen without letting others control it, so input would be lost in silence. The server says so to clients that ask, and types nothing there. That is what the system does and not the server's choice, so the session is not read-only.

## Displays

A server sends its display list to clients that ask for it, and again when it changes. The controlling session, a sole viewer or the host may switch the one shown. Several viewers without a controller cannot, so none overrides another. Sessions start on the primary display, since the one shown last may be gone.

## Privacy screen

The controlling client asks the server to cover its own displays, so that nobody at them sees what it does. The server answers with the state, and says so when the cover goes by itself: somebody at the computer lifted it, or it could no longer be kept out of the picture. A server that takes the request but has no cover says that it is not available, so a client can offer it before it knows. The cover belongs to the session and ends with it; a client that reconnects asks again.

## Locked screens

On Windows, the client can ask for Ctrl+Alt+Del, which no injected key can press. On macOS, the server asks the controlling client for the Mac's credentials and shows its Screen Sharing over the same stream until the screen unlocks.

## Clipboard and files

Copied files travel at once rather than when pasted, since a paste cannot wait on the stream. A copy too large for that sends its text and says what it left behind. An end never sends back what it applied from the other, and a newer copy cancels the transfer of an older one.

Files a user sends go to the receiver's desktop or downloads folder instead of its clipboard, with no limit on size. The receiver answers each transfer with a result, which also stops a sender when it refuses or fails.

Received names are untrusted. A path that climbs out of its folder is refused, and a name already taken gets a free one beside it.

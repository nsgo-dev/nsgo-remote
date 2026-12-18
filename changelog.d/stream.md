### Added

- Use HEVC or AV1 where both ends encode and decode them in hardware, with a codec setting on each connection. (#73 by @oneo-me)
- Follow the link with the bit rate and frame rate to keep latency bounded. (#66 by @oneo-me)
- Draw the picture on the GPU, keeping 4K at 60 fps at a fifth of the CPU. (#40, #71 by @oneo-me)
- Show the round trip, latency, frame rate, bit rate and codec in a statistics overlay. (#64 by @oneo-me)
- Send raw mouse motion while a game hides the server's cursor, for smooth camera turns. (#57 by @oneo-me)
- Play the server's sound on the client in step with the picture. (#72 by @oneo-me)

# Changes in this fork

This directory is a fork of [`github.com/luukvisser/tuya-lan`](https://github.com/luukvisser/tuya-lan)
v0.1.0 (MIT, see `LICENSE`; authors and credits in `README.md` and `CHANGELOG.md`). It is vendored
into the Anjielo bridge through a `replace` directive in the bridge's `go.mod`. Everything below
was added for intercoms that accept a single local session; the original API is unchanged.

## Split mode: control and media over one session (`split.go`)

The original client opens the TCP 6668 session, starts the media and tears both down together.
Some cameras (the Anjielo intercom among them) accept only one local session, so the bridge has
to keep that session for data points and start and stop the video on top of it:

- `Client.StartControl` opens the session and keeps it alive without media; data points
  (`SetDPS`, `QueryDPS`, `OnDPS`) work from there on. A single reader (`watchControl`) owns the
  session and routes 302 signalling frames to whoever waits for them.
- `Client.OpenMedia` runs offer, answer, ICE, login and stream under a media context of its own;
  `Client.MediaOpen` reports whether one is running; `ErrNotSplit`, `ErrMediaOpen`.
- `Client.CloseMedia` ends the media and keeps the session. With `SendDisconnectOnClose` it first
  sends a 302 disconnect for the media session and waits (`CloseAckTimeout`) for the camera's
  own disconnect (`ErrCloseNotAcked` otherwise); without it the camera keeps the stream bound to
  the dead session for about 23 s and the next preview gets no media.
- `OnMediaEnd` is told when the camera (or the idle check) ends the media while the control
  session keeps running.

## Media control messages (`split.go`)

- `SendMediaControl`, `BuildMediaControl`, `ParseMediaControl`: messages on the media control
  conversation (KCP conv 0): magic `0x12345678`, request id, flag, command, length, payload,
  little-endian.
- `CtrlGetAudioParams`, `CtrlTalk` (alias `CtrlStartTalk`) and `TalkPayload` (always 8 bytes:
  channel, then 0 = start / 1 = stop). On the Anjielo, start-talk is also what makes the camera
  send its microphone audio. A malformed or never-stopped start-talk has been seen to freeze the
  camera's video, so only this exact payload is sent.
- `OnControlMessage` receives every decrypted message on that conversation.
- `CtrlAudioStart` / `CtrlAudioStop` (high 6, low 4 / 5) and `PreviewPayload`: open and close the live
  audio stream alone, leaving the video stream (high 6, low 0 / 3) running.
- Diagnostic hooks: `OnUnhandled` sees every 6668 frame no one acts on (commands other than data
  points, 302 and heartbeat, and status pushes without data points); `OnMediaOther` sees media
  messages that are neither video nor audio.

## Uplink audio, "talk" (`talk.go`)

- `Client.SendAudio` sends G.711 mu-law to the camera's speaker on the running media session, in
  messages of at most `MaxAudioChunk` (320 bytes, 40 ms). The format is the one the Anjielo
  accepts, not a copy of the camera's own audio messages: a
  32-byte header (`0x12345678`, the reqId of the start-talk, codec `0x85`, `0`, `1`, `0`, a
  millisecond clock, the payload length) then the payload, sealed and written on the conversation
  the camera's audio arrives on. The clock continues the camera's audio clock (offset 8 of its
  audio messages) and advances 40 ms per message.
- Before the camera sends audio on the session (on the Anjielo: before start-talk) it returns
  `ErrNoAudioTemplate` and sends nothing. The state is dropped on media teardown, and a late
  message from a closed media session is ignored (`readLoop` takes the media generation).
- `AudioTemplate` returns the header the next message would carry (diagnostic);
  `BuildUplinkAudio` renders one message.

## Other additions (`client.go`)

- `PeerFromSession`: send the media to the address the session reached the camera at (on the
  port it announced) rather than the address it announced, for a camera reached through NAT
  (a router forwarding TCP 6668 and UDP to it). `collectAnswer` takes the signalling source as a
  parameter so it can be tested without a camera (`peer_test.go`).
- NAT detection (`nat.go`): when the camera's candidate differs from the address the session
  reached, the ICE check tries both (same port) and keeps the one that answers; `OnPeerMapped`
  reports it, and later sessions of the same client map the candidate at once. An ICE check
  that cannot be sent to one of several candidates no longer ends the check.
- `SkipAnswersInOnDPS`: keep the answer to our own `QueryDPS` out of `OnDPS`.
- `OnSignal`: diagnostic hook that sees every 302 frame the session reads.
- Media generations (`attachMedia` / `readLoop` take the packet router, a generation and a
  failure callback) so a late packet from a closed media session cannot end the next one.

## Repository changes

- Removed the upstream CI configuration (`.github/`); its `.golangci.yml` moved to `bridge/`, where
  the bridge's CI runs golangci-lint, `go vet` and `go test -race` on this directory too.
- Fuzz tests of every reader of camera input (`fuzz_test.go`).
- Lint fixes in upstream code: errors wrapped with `%w` on both sides in `cloud.go` (so
  `errors.Is` also sees the cause), `time.Until` in `pacing_test.go`.
- Upstream tests kept; their calls to `collectAnswer` pass the session reader explicitly, and
  example addresses use the documentation range `192.0.2.0/24`.

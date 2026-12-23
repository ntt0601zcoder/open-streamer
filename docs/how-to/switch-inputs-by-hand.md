---
title: Switch inputs by hand
description: Make an input of a running stream the active one, and pin it there until it fails.
type: how-to
audience: [operators]
---

A stream with more than one input switches by itself when its active input fails, as [Fail over between inputs](fail-over-between-inputs.md) describes.
An editor can also choose the active input: to test a backup, or to take the main source out of service while the stream plays on.
This guide switches a stream to a backup, watches the switch, and gives the choice back to the server.

## Before you begin

- A stream with at least two inputs that runs. The examples use `cam1`, with its main source as input 0 and a backup as input 1.
- A user of the editor role to switch. The viewer role is enough to read the status and the events.
- `curl` and `jq`, and the address of the API listener. The examples use its default, `127.0.0.1:8081`.

Inputs are counted from 0, in the order of the stream's `inputs`.

## Steps

### Look at the inputs

Read what each input does now:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/cam1/status | jq '{active_input, pinned_input, input_stats}'
```

`input_stats` has one entry for each input, in the order of `inputs`. [Read stream statistics](read-stream-statistics.md#read-the-inputs) explains its fields.
An input in the state `backoff`, or with a recent entry in its `errors`, failed a moment ago, and a switch to it is likely to fail too.

### Switch to an input

Activate the backup, input 1:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/streams/cam1/inputs/1/activate
```

The answer is 202 while the switch is under way:

```json
{"stream":"cam1","input":1,"state":"switching","pinned_input":1}
```

The old input goes on playing until the new one delivers a video keyframe, and then the new one takes over.
The switch is the one that a fail-back makes. The transcoder keeps running, nothing is rebuilt, and the players keep their connections as long as the codecs stay the same.

An input that is already active answers 200 with `"state":"active"`, and the pin is set.

### Know what the pin does

The input that you activate is pinned, and `pinned_input` in the status names it:

- While it is pinned and active, the server does not go back to an input above it. It neither opens nor retries a pull input above it. An input that listens keeps listening, and its frames are dropped.
- When it fails, the pin clears. The usual failover and fail-back start again.
- Activating another input moves the pin.
- A rebuild or a restart of the stream and a restart of the server clear the pin. The config never holds it.

> **Warning:** A pinned input that delivers a bad picture stays active, because the server judges an input by the frames that arrive. Watch the stream after a switch.

### Know when a switch fails

A pinned input that cannot deliver never interrupts the stream: the active input goes on playing. The first of two limits ends the attempt:

- **The input's own limits.** An input that the server pulls fails when it does not open, or when it delivers no frame within its start limit. That limit is the input's `timeout_sec`, or 10 seconds.
- **The switch deadline.** It is the start limit plus 5 seconds, counted from your request, so 15 seconds by default. It catches an input that listens and has no publisher, and an input that sends frames but never a video keyframe.

The pin then clears, `pinned_input` is `-1` again, and the server publishes `input.failed`.
The input's entry in `input_stats` holds the reason in `errors`. At the switch deadline the reason is `pipeline: switch: no key frame within 15s`.
The entry's `state` is `idle` when the input is a pull input below the active one, which the server does not try again.

### Watch the switch

Follow the switches of every stream as they happen:

```sh
curl -sN -u <user>:<password> 'http://127.0.0.1:8081/api/v1/events?types=input.switched,input.failed'
```

A switch by hand publishes `input.switched` with the reason `manual`:

```json
{"from":0,"to":1,"url":"https://origin.example.net/live/cam1/index.m3u8","reason":"manual"}
```

The other reasons are `failover`, `failback` and `edit`.
A stream that had no active input may publish `input.active` instead, which has no reason.
[Events](../reference/events.md) lists the fields, and [Send webhooks](send-webhooks.md) delivers the same events to a receiver.

### Give the choice back to the server

Activate input 0:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/streams/cam1/inputs/0/activate
```

No input ranks above input 0, so there is nothing to hold it against. The pin clears once input 0 is active, or at once when it already is, and the stream is automatic again.

## Check it worked

Read the status a few seconds after the switch to input 1:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/cam1/status | jq -c '[.active_input, .pinned_input, .rebuilds]'
```

The first two numbers are `1`, and `rebuilds` is what it was before the switch.
After you activate input 0, the first two are `0` and `-1`.

## Troubleshooting

| Answer | Cause | Fix |
|---|---|---|
| 403 `forbidden` | The user has the viewer or the token role. | Use an editor. |
| 404 `no such stream` | No stream has that name. | Check the name in `GET /api/v1/status`. |
| 404 `no such input` | The stream has no input of that index. | Count the inputs from 0. |
| 409 `not_running` | The stream is disabled or stopped, or it waits for its next generation. | Read `state` and `last_error` in the status, and try again once the stream runs. |

**The answer is 202, and `active_input` does not change.**
The input has not delivered a keyframe. Wait for the switch deadline, then read the input's `errors`.

**The stream went back to input 0 by itself.**
The pinned input failed, or the stream was rebuilt. Look for `input.failed` in the events, and at `rebuilds` and `restarts` in the status.

## See also

- [The activate route](../reference/api.md#post-api-v1-streams-name-inputs-index-activate) lists its answers.
- [Streams and failover](../concepts/streams-and-failover.md#the-manual-switch) explains the pin.
- [Read stream statistics](read-stream-statistics.md) compares the inputs before a switch.

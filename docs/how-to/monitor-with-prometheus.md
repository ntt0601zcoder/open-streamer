---
title: Monitor with Prometheus
description: Scrape the server's metrics and alert on them.
type: how-to
audience: [operators]
---

The server exports its metrics at `/metrics` on the API listeners, in the Prometheus text format.
This guide gives Prometheus a user of its own, writes the scrape config, and adds alert rules for the server and its streams.
The [metrics reference](../reference/metrics.md) lists every metric.

## Before you begin

- A running server, and a way to edit its config file. The examples use `/etc/openstreamer/openstreamer.yaml`.
- A Prometheus server that can reach the API listener. The examples use the listener's default address, `127.0.0.1:8081`, so Prometheus runs on the same host.
- `curl`.

> **Caution:** `server.api.listen` is plain HTTP, so the password of a scrape crosses it unencrypted. To scrape from another machine, set `server.api.tls_listen` and scrape that listener over HTTPS.

## Steps

### Add a user for Prometheus

A scrape needs a user with the viewer role. A viewer reads the metrics and the status of the server, and changes nothing.

Choose a password for the user, and make its hash:

```sh
openstreamer hash-password
```

The command reads the password from the terminal, or from a pipe, and prints the hash.

Add the user to `users` in the config file, beside the users it already holds. In this guide `<user>` is the name `prometheus`, and `<password>` is the password you chose:

```yaml fragment
users:
  - name: ops
    role: editor
    password: <password-hash>
  - name: prometheus
    role: viewer
    password: <password-hash>
```

Then apply the file. The server replaces its users without a restart:

```sh
kill -HUP "$(pidof openstreamer)"
```

[Reload the config](reload-the-config.md) shows how to check what a reload did.

### Scrape the server

Add a scrape job to the Prometheus config, with the user's name and password as `basic_auth`:

```yaml other
scrape_configs:
  - job_name: openstreamer
    basic_auth:
      username: prometheus
      password: <password>
    static_configs:
      - targets: ["127.0.0.1:8081"]
```

Prometheus asks for `/metrics` over HTTP unless the job says otherwise, and that is where the server answers.
For a scrape of `server.api.tls_listen`, add `scheme: https` to the job and put that listener's address in `targets`.
Prometheus can read the password from a file in place of the config: name the file in `password_file` and leave `password` out.

Reload Prometheus to apply its config.

### Add alert rules

Put these rules in a rule file that the Prometheus config loads:

```yaml other
groups:
  - name: openstreamer
    rules:
      - alert: OpenStreamerDown
        expr: up{job="openstreamer"} == 0
        for: 1m
        annotations:
          summary: "Prometheus cannot scrape Open Streamer"
      - alert: StreamHasNoInput
        expr: openstreamer_stream_up == 0
        for: 2m
        annotations:
          summary: "Stream {{ $labels.stream }} has no active input"
      - alert: StreamKeepsFailing
        expr: increase(openstreamer_stream_restarts_total{reason="failure"}[10m]) > 3
        annotations:
          summary: "Stream {{ $labels.stream }} was rebuilt after a failure more than 3 times in 10 minutes"
      - alert: ConfigNeedsARestart
        expr: openstreamer_config_restart_required == 1
        for: 1h
        annotations:
          summary: "The config file holds a change that waits for a restart"
      - alert: CertificateExpiresSoon
        expr: openstreamer_tls_certificate_not_after_seconds - time() < 14 * 86400
        annotations:
          summary: "The TLS certificate expires in less than 14 days"
```

The rules read these metrics:

| Rule | What it reads |
|---|---|
| `OpenStreamerDown` | `up`, which Prometheus sets to 0 for a target that it cannot scrape. |
| `StreamHasNoInput` | `openstreamer_stream_up`, which is 1 only while an input of the stream is active. |
| `StreamKeepsFailing` | `openstreamer_stream_restarts_total`, which counts the rebuilds of a stream after a failure under `reason="failure"`. |
| `ConfigNeedsARestart` | `openstreamer_config_restart_required`, which is 1 while a key in the file takes effect only at the next start. |
| `CertificateExpiresSoon` | `openstreamer_tls_certificate_not_after_seconds`, the time at which the certificate in force expires. It exists only with a `server.tls` pair. |

A stream that is disabled has no `openstreamer_stream_up` series, so `StreamHasNoInput` stays silent for it.
Read every counter through `rate()` or `increase()`: some of a stream's counters start again when the stream is rebuilt.

### Watch the inputs of a stream

These queries follow the media of each input, track and rendition. They are the numbers that [the stream's status](read-stream-statistics.md) shows, kept over time:

| Query | What it shows |
|---|---|
| `rate(openstreamer_stream_input_bytes_total[1m]) * 8 / 1000` | The bitrate of each input, in kilobits a second. |
| `rate(openstreamer_track_bytes_total[1m]) * 8 / 1000` | The bitrate of each track. `hub` is `source`, or the label of a rendition. |
| `rate(openstreamer_track_frames_total{kind="video"}[1m])` | The frame rate of each video track. |
| `rate(openstreamer_stream_input_packets_lost_total[5m])` | The packets each SRT or RTSP input loses in a second. |

Add these rules to the group above to hear of an input that loses packets, and of viewers that a playback policy refuses:

```yaml other
      - alert: InputLosesPackets
        expr: rate(openstreamer_stream_input_packets_lost_total[5m]) > 1
        for: 5m
        annotations:
          summary: "Input {{ $labels.input }} of stream {{ $labels.stream }} loses packets"
      - alert: PolicyRefusesManyViewers
        expr: sum by (policy, reason) (rate(openstreamer_policy_refused_total[5m])) > 1
        for: 10m
        annotations:
          summary: "The playback policy {{ $labels.policy }} refuses viewers: {{ $labels.reason }}"
      - alert: PolicyHasNoCountryDatabase
        expr: sum(increase(openstreamer_policy_refused_total{reason="geoip_unavailable"}[5m])) > 0
        annotations:
          summary: "Country rules refuse every viewer: the server has no GeoIP database"
```

A player that retries after a refusal counts each time, so a single one can raise the second alert.

## Check it worked

Ask the server for its metrics as Prometheus does:

```sh
curl -u <user>:<password> http://127.0.0.1:8081/metrics
```

The answer is 200, and it starts with the families of the Go runtime. Each family has a `HELP` line, a `TYPE` line and its series:

```text
# HELP go_goroutines Number of goroutines.
# TYPE go_goroutines gauge
go_goroutines 61
```

Further down, each stream that runs has its series:

```text
# HELP openstreamer_stream_up Whether the stream has an active input.
# TYPE openstreamer_stream_up gauge
openstreamer_stream_up{stream="demo"} 1
```

Then ask Prometheus, in its expression browser, for `up{job="openstreamer"}`. The value is 1 once Prometheus has scraped the server.

## Troubleshooting

**The scrape gets 401.**
The request has no credentials, or wrong ones. For a failed login the server logs `api: failed login` with the client's address and the user name. It logs that line at most once every 10 s, so one line can stand for many failures.
Check `username` and `password` in the scrape job, and that the reload of the server's config worked.

**The scrape gets 403.**
The user has the token role, which may only mint play tokens. Give the user the viewer role.

**The scrape gets 429.**
Too many logins failed for that user name from that address, and the server makes them wait. Fix the password, then wait as the `Retry-After` header says.

**Prometheus cannot connect.**
By default the API listens on loopback only. Run Prometheus on the server's host, or set `server.api.tls_listen` and scrape it over HTTPS.

**A stream's series are gone.**
A stream that is disabled has no series of its own. A stream that is not disabled, and that the server left stopped, keeps its `openstreamer_stream_sessions` series and has none of the other series that [Streams](../reference/metrics.md#streams) lists for one stream. Both are counted in `openstreamer_streams` under `state="stopped"`.

## See also

- [Metrics](../reference/metrics.md) lists every metric, its labels and when its series exist.
- [Read stream statistics](read-stream-statistics.md) reads the same numbers from the API.
- [Read the logs](read-the-logs.md) covers the other half of watching a server.
- [Manage users](manage-users.md) covers the roles and the password hashes.
- [Enable TLS](enable-tls.md) sets up `server.api.tls_listen`.

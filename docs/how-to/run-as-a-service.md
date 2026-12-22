---
title: Run as a service
description: Run the server under systemd with the install layout.
type: how-to
audience: [operators]
---

The server is one process, `openstreamer`, that runs until it is told to stop.
This guide installs it under systemd: a service user, the directories it needs, the binaries, the config file and a unit that restarts the server whenever it exits.
The paths it creates are the install layout, which every example of this site uses.

Run the server under a manager that restarts it.
The server does not recover from a panic in one stream's code: the panic ends the whole process, and the restart brings every stream back from the config file.

## Before you begin

- A Linux host with systemd, and a root shell on it. Every command of this guide runs as root.
- The binaries, in one of two forms. [Install](../getting-started/install.md) gets either:
  - a release archive, downloaded, checked and unpacked: the directory `open-streamer-<version>-linux-<arch>`;
  - a build from source: `bin/openstreamer` and, for streams with a ladder or a thumbnail, the transcoder's bundle `dist/ostranscoder-<arch>`.
- A config file that the server accepts, saved as `openstreamer.yaml`. [Write a first config](../getting-started/first-config.md) makes one.
- `curl`, to check the result.

A stream that only passes its input through needs no transcoder.

Run the commands from the archive's directory, or from the one that holds `bin` and `dist`. `openstreamer.yaml` is in the same directory.

## Steps

### Know the layout

| Path | What it holds | Owner |
|---|---|---|
| `/usr/local/bin/openstreamer` | The server. | root |
| `/usr/local/lib/openstreamer/` | The transcoder's bundle: `ostranscoder`, its `lib` directory and the licences. | root |
| `/usr/local/bin/ostranscoder` | A link to the bundle's `ostranscoder`. | root |
| `/etc/openstreamer/` | The config file, `openstreamer.yaml`, and the TLS files, in `tls`. | the service user |
| `/var/lib/openstreamer/` | What the server writes: assets, recordings and webhook files. | the service user |
| `/srv/media/` | The VOD mounts. | the service user |
| `/etc/systemd/system/openstreamer.service` | The unit. | root |

### Create the service user

The server runs as a user of its own, `openstreamer`:

```sh
useradd --system --user-group --home-dir /var/lib/openstreamer --no-create-home openstreamer
```

### Create the directories

```sh
install -d -o openstreamer -g openstreamer -m 0750 /etc/openstreamer /etc/openstreamer/tls
install -d -o openstreamer -g openstreamer -m 0750 /var/lib/openstreamer /srv/media
```

The service user owns the directory of the config file, not only the file.
When you edit the config through the API, the server writes a new file in that directory and renames it over the old one.

The guides that need a directory below these create it.
A directory named by `server.assets_dir` must exist when the server starts. The server creates the directory named by `dvr.dir` itself.

### Install the server

From a release archive:

```sh
install -m 0755 openstreamer /usr/local/bin/openstreamer
```

From a build:

```sh
install -m 0755 bin/openstreamer /usr/local/bin/openstreamer
```

Then check that it runs:

```sh
openstreamer -version
```

It prints the version of the release or of the build.

### Install the transcoder

Skip this step when no stream has a ladder or a thumbnail.

In an archive's directory `ostranscoder` is beside the server. In a build, enter the bundle's directory first:

```sh
cd dist/ostranscoder-<arch>
```

Install the transcoder with its libraries and the licences:

```sh
install -d -m 0755 /usr/local/lib/openstreamer
install -m 0755 ostranscoder /usr/local/lib/openstreamer/ostranscoder
cp -R lib LICENSE* /usr/local/lib/openstreamer/
ln -sf /usr/local/lib/openstreamer/ostranscoder /usr/local/bin/ostranscoder
```

In a build, go back to the first directory:

```sh
cd ../..
```

`ostranscoder` loads its FFmpeg libraries from the `lib` directory beside it, so the two stay together.
The link puts `ostranscoder` next to the server. That is where the server looks for it, once, at start, when the config does not set [`server.transcoder.binary`](../reference/config.md#server.transcoder.binary).

Check that the transcoder runs from its link:

```sh
ostranscoder -version
```

It prints one line that starts with `ostranscoder wire`.

### Install the config file

```sh
install -o openstreamer -g openstreamer -m 0600 openstreamer.yaml /etc/openstreamer/openstreamer.yaml
```

The file holds secrets, so the server refuses to start unless its mode is 0600: no permission for its group or for others.

### Write the unit

Save this as `/etc/systemd/system/openstreamer.service`:

```ini
[Unit]
Description=Open Streamer
Wants=network-online.target
After=network-online.target

[Service]
User=openstreamer
Group=openstreamer
ExecStart=/usr/local/bin/openstreamer -config /etc/openstreamer/openstreamer.yaml
Restart=always
RestartSec=5
AmbientCapabilities=CAP_NET_BIND_SERVICE

[Install]
WantedBy=multi-user.target
```

| Line | Why |
|---|---|
| `Wants` and `After` | The server binds every listener when it starts, so a listen address must exist by then. |
| `User` and `Group` | The server runs as the service user, never as root. |
| `ExecStart` | `-config` names the config file. |
| `Restart=always` | systemd starts the server again whenever it exits. |
| `RestartSec=5` | It waits 5 seconds before each restart. |
| `AmbientCapabilities` | It lets the service user bind a port below 1024, such as 554 for RTSP or 443 for HTTPS. Leave the line out when every listener has a higher port. |

The server writes its log to standard error, and one line per listener to standard output. systemd keeps both in the journal.

The unit has no stop command and no reload command:

- systemd stops the server with `SIGTERM`. The server then stops in order: the API first, then the streams and their sessions, then the listeners. A second `SIGTERM` ends it at once.
- [Reload the config](reload-the-config.md) reloads the file with `SIGHUP`, or through the API.

### Start the service

```sh
systemctl daemon-reload
systemctl enable --now openstreamer
```

`enable` also starts the service at every boot.

> **Note:** Under another manager, such as a container runtime, keep the same two rules. Restart the server whenever it exits. Mount the directory of the config file, not the single file: the server cannot rename a new file over a file that is mounted alone.

## Check it worked

Ask systemd for the state of the service:

```sh
systemctl is-active openstreamer
```

It prints `active`.

Read the first lines that the server wrote:

```sh
journalctl -u openstreamer -o cat -n 20
```

At start the server prints one line for each listener that it bound: the listener's name, then its address.
With the default addresses, the two listeners that are always on print these lines:

```text
http [::]:8080
api 127.0.0.1:8081
```

The other names are `https`, `api-tls`, `rtmp`, `rtmps`, `rtsp`, `rtsps` and `srt`.

Then ask the server itself. `/healthz` takes no credentials:

```sh
curl http://127.0.0.1:8081/healthz
```

```json
{"status":"ok"}
```

## Troubleshooting

**The service starts again every 5 seconds.**
The server refuses to start. It writes one line that starts with `openstreamer:` and exits with code 2, and systemd tries again.
Read the line with the `journalctl` command above. These are the most frequent ones:

| The line holds | Cause | Fix |
|---|---|---|
| `the config file must be mode 0600` | The file's group or others have a permission on it. | Run `chmod 600` on the file. |
| `no such file or directory`, after `the config file` | The path after `-config` names no file. | Correct `ExecStart`, then run `systemctl daemon-reload`. |
| `bind: address already in use` | Another process holds a listen address. The line names the key, such as `api.listen`. | Stop the other process, or change the key. |
| `bind: permission denied` | The port is below 1024, and the unit lacks the `AmbientCapabilities` line. | Add the line, or choose a higher port. |
| `users[0].password` | The first user's `password` is not a hash. | [Manage users](manage-users.md) makes one. |

[Troubleshoot](troubleshoot.md) has more of them.

**A stream is stopped, and its error says that encoding needs the transcoder.**
The server found no `ostranscoder` next to its own binary when it started, and the config names none.
Install the transcoder as above, then restart the service with `systemctl restart openstreamer`.

**An edit through the API answers 500 `config_write_failed`.**
The service user cannot write in the directory of the config file. Nothing was applied.
Give the directory to the service user:

```sh
chown openstreamer:openstreamer /etc/openstreamer
```

**`systemctl reload openstreamer` fails.**
The unit has no reload command. Send the signal as [Reload the config](reload-the-config.md) shows.

## See also

- [Config file](../reference/config.md) lists every key of the file.
- [Read the logs](read-the-logs.md) reads the journal of the service.
- [Enable TLS](enable-tls.md) puts a certificate pair in `/etc/openstreamer/tls`.
- [Upgrade](upgrade.md) replaces the binaries of a running service.

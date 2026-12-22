---
title: Upgrade
description: Move a server to a new release.
type: how-to
audience: [operators]
---

An upgrade replaces the server's binary and the transcoder's bundle, and restarts the server.
The config file stays as it is, unless the new release asks for a change, and so does everything the server keeps on disk.
This guide reads the release's notes, notes the state before, replaces the binaries, and checks the state after.

## Before you begin

- A server installed as [Run as a service](run-as-a-service.md) installs it, and a root shell on its host.
- The binaries of the new release, in one of two forms. [Install](../getting-started/install.md) gets either:
  - a release archive, downloaded, checked and unpacked: the directory `open-streamer-<version>-linux-<arch>`;
  - a build from source: `bin/openstreamer` and, when streams have a ladder or a thumbnail, `dist/ostranscoder-<arch>`.
- The binaries of the release that runs now, its archive or its builds, kept somewhere else, as the way back.
- A user of the API, `curl` and `jq`. A viewer is enough for the checks.
- A moment when a restart is acceptable. The restart ends every viewer's and every publisher's session.

Run the commands from the new release's archive directory, or from the one that holds its `bin` and `dist`.

## Steps

### Read the release's upgrade guide

Each page of the [release notes](../releases/_index.md) has an upgrade guide.
It lists what changed in the config, in the API and in the server's behaviour since the release before it, and the steps that the change needs.
When you skip releases, read the guide of each release in between.

The server decodes its config file strictly, and nothing checks a file against a new release before the start.
So make the config changes that the guide asks for before you start the new server, in the step below.

### Note the state before

Note the version that runs, and the state of each stream:

```sh
openstreamer -version
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/status | jq -r '.streams[] | "\(.name) \(.state)"' > before.txt
```

### Keep a copy of the config file

```sh
cp -p /etc/openstreamer/openstreamer.yaml /etc/openstreamer/openstreamer.yaml.before
```

`-p` keeps the owner and the mode of the file. The copy holds the same secrets as the file.

### Stop the server

```sh
systemctl stop openstreamer
```

The server stops in order, and every session ends with the reason `shutdown`.

Stop the server before you replace the files, not after.
A running server starts a transcoder for a stream whenever it builds the stream. The server and the transcoder of one release speak one version of their protocol, and a server refuses a transcoder that speaks another.

### Replace the binaries

Install the server's binary over the old one. From a release archive:

```sh
install -m 0755 openstreamer /usr/local/bin/openstreamer
```

From a build:

```sh
install -m 0755 bin/openstreamer /usr/local/bin/openstreamer
```

Replace the transcoder's bundle too, both its binary and its libraries, whenever you replace the server.
In an archive's directory `ostranscoder` is beside the server. In a build, enter the bundle's directory first:

```sh
cd dist/ostranscoder-<arch>
```

Replace the bundle:

```sh
install -m 0755 ostranscoder /usr/local/lib/openstreamer/ostranscoder
rm -rf /usr/local/lib/openstreamer/lib /usr/local/lib/openstreamer/LICENSE*
cp -R lib LICENSE* /usr/local/lib/openstreamer/
```

In a build, go back to the first directory:

```sh
cd ../..
```

The `rm` removes the old libraries and licences, so that none is left beside the new ones.
The link at `/usr/local/bin/ostranscoder` stays as it is.

The console and this documentation are part of the server's binary, so they change with it.

### Change the config, if the guide says so

Edit `/etc/openstreamer/openstreamer.yaml` as the upgrade guide asks.
Keep the file's mode at 0600: an editor that saves a new file can change it.

### Start the server

```sh
systemctl start openstreamer
```

## Check it worked

Check that the service runs, and that it is the new version:

```sh
systemctl is-active openstreamer
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/version
```

The first command prints `active`. The second one answers with the version of the build:

```json
{"version":"<version>"}
```

Read the status of the config:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/config/status
```

```json
{
  "etag": "\"…\"",
  "loaded_at": "2026-12-08T10:00:22.418305127Z",
  "stale": false,
  "load_errors": [],
  "restart_required": []
}
```

| Field | What to look for |
|---|---|
| `load_errors` | Empty. An entry names a part of the config that the new version skipped, or a stream that cannot run, with the reason. |
| `restart_required` | Empty. Nothing waits for a restart after a start. |
| `stale` | `false`: the file on disk is the config in force. |

Then compare the streams with the list from before. Give the inputs a few seconds to connect first:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/status | jq -r '.streams[] | "\(.name) \(.state)"' > after.txt
diff before.txt after.txt
```

`diff` prints nothing when every stream is in the state it was in.

A restart changes a few things that clients can see, whatever the version:

- Every `ETag` is new. A client that kept one gets 412 on its next conditional write, and reads again.
- The server has forgotten the logins that it remembered, so each user's first request is verified again.
- A runtime stream lives in memory only. It comes back when its publisher connects again.
- A play or publish token keeps working, because the secret that signed it is in the config file.
- The recordings on disk stay.

## Troubleshooting

**The service starts again every 5 seconds.**
The new version refuses the config file. It writes one line that starts with `openstreamer:`, with the reason and the place.
Read it with `journalctl -u openstreamer -o cat -n 20`, and make the change that the upgrade guide describes.

**A stream is `stopped`, and `load_errors` names it.**
The new version accepts that stream's part of the config and cannot run it, and starts the others. The entry gives the reason.
Correct the stream in the file and reload it. Every reload tries a stopped stream again.

**A stream is gone from the status, and `load_errors` names its place, such as `streams[3]`.**
The new version refuses that stream's part of the config, and skipped it. Until you correct the entry in the file and reload, every other reload and every edit through the API answers `422 invalid_config`.

**A stream with a ladder does not run, and its `last_error` says that the child speaks another wire version.**
The transcoder is from another release than the server. Replace the bundle as above, then restart the server.

**You need to go back.**
Stop the server, and install the old binaries with the commands of this guide.
Put the copy of the config back, then start the server:

```sh
cp -p /etc/openstreamer/openstreamer.yaml.before /etc/openstreamer/openstreamer.yaml
```

A config that was changed for the new version may hold keys that the old version does not know, which is why the copy goes back too.

## See also

- [Release notes](../releases/_index.md) has the upgrade guide of each release.
- [Run as a service](run-as-a-service.md) installs the files that this guide replaces.
- [Troubleshoot](troubleshoot.md) finds the cause of a stream that does not run.
- [Reload the config](reload-the-config.md) reads the status of the config in detail.

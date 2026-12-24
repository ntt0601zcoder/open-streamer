---
title: Run a soak
description: Rehearse, start, watch and end the two seven-day soak runs of a release candidate.
type: how-to
audience: [developers]
---

A soak runs a published release candidate under load, in two runs of seven days each.
This guide runs one, from the rehearsal to the verdict over both runs.
[Soak plan](soak-plan.md) says what the soak runs, how it is judged and what it takes to pass. Read it first.

The tool is [`ossoak`](../reference/cli.md#ossoak). It drives the load, samples the server and judges what it recorded.
Three scripts of `scripts/soak` do what needs root: `install.sh`, `upgrade.sh` and `uninstall.sh`. Each run has its own copy of them, beside its copy of the tool.

The two runs use one build, one after the other:

1. `ladders`, with the NVIDIA card.
2. `protocols`, without it.

Between them you remove the first install and move its data aside.
With the rehearsal, both runs take about 18 days when nothing pauses and nothing fails.

## Before you begin

- A Linux host with systemd, at least 8 CPUs, 14 GiB of memory and 50 GB of free disk. The run `ladders` also needs an NVIDIA card with no NVENC session open.
- No other Open Streamer on the host, neither a running process nor a user unit whose name starts with `openstreamer`. It stays that way until the second run is removed.
- The images that `internal/soak/plan.go` pins, pulled already. Nothing in the soak pulls one.
- `docker` for your user, and `sudo` for whoever runs the root scripts.
- Go, `git`, `curl`, `jq` and the `gh` command, signed in.
- A clean checkout of `origin/main`. Every command below runs from its root.
- For the rehearsal and for the last day of a run, a checkout of the console's repository at its `origin/main`, with `npm ci` done.

Settle these with the owner of the host before the first install:

- The host stays on AC power and awake for the whole soak. Closing a laptop's lid suspends it unless the settings say otherwise. A suspend is a pause, which costs time.
- Nobody upgrades the system by hand. An upgrade of Docker ends every source at once.
- During `ladders`, the package of the NVIDIA driver is held with `apt-mark hold`. An upgrade of the driver breaks new NVENC sessions until a reboot.
- The owner says so before a planned reboot, and is at the host for four sittings with `sudo` in each run: the install, the planned restart, the measure and the removal.

During the rehearsal and while the clock of a run counts, the load on the host is part of the result:

- Run no build, no test suite, no Docker test target, no NVENC test and no other heavy work on it. A pause of about 1.6 s of the tool's process is enough to end an SRT session, and `nice` does not rule one out.
- When the tool itself needs a fix, build it with the lines of [Fix a fault of the tool](#fix-a-fault-of-the-tool), and test it elsewhere.
- Merge product code into `main` only when it fixes a finding of the soak.

## Steps

### Set the variables

The commands of this guide use these variables. Set them again in each new shell, and first in each command line that you give to somebody else:

```sh
SOAK="$HOME/osv2-soak"
SOAKR="$HOME/osv2-soak-rehearsal"
V=<version>
```

`SOAK` is the data directory of the run in progress, and `SOAKR` the one of the rehearsal. `V` is the candidate, such as `v2.0.2`.

Once a run has passed and its directory is moved aside, set `D` to that directory too, for example `D="$SOAK-ladders-v2.0.2-20261231"`. This lists the names:

```sh
ls -d "$SOAK"-*-v*
```

> **Caution:** A data directory holds the soak's passwords and tokens. Never commit a file of it, and never paste one into an issue.

### Rehearse the whole load

The rehearsal comes once, before the first run. It runs every stream of both runs for at least an hour, as your own user and from a temporary layout.

1. Build the tool, and download the candidate:

   ```sh
   install -d -m 0700 "$SOAKR" "$SOAKR/bin"
   GOTOOLCHAIN=go1.26.12 go build -o "$SOAKR/bin/ossoak" ./cmd/ossoak
   gh release download "$V" -R ntt0601zcoder/open-streamer -p "open-streamer-$V-linux-amd64.tar.gz" -p SHA256SUMS -D "$SOAKR/release"
   ```

2. Make the data directory, unpack the release and check the host. Without `-run`, every stream runs:

   ```sh
   "$SOAKR/bin/ossoak" init -data "$SOAKR" -version "$V" -nvenc -layout-root "$SOAKR/root"
   "$SOAKR/bin/ossoak" release -data "$SOAKR" -archive "$SOAKR/release/open-streamer-$V-linux-amd64.tar.gz" -sums "$SOAKR/release/SHA256SUMS"
   "$SOAKR/bin/ossoak" preflight -data "$SOAKR"
   ```

   `release` prints the version and the SHA-256 of the archive. Go on only when every line of `preflight` says `ok`.

3. Start the server from the unpacked archive, under your own service manager:

   ```sh
   systemd-run --user --unit=osv2-soak-rehearsal-server --description='osv2 soak rehearsal server' --collect -p Restart=always -p RestartSec=5 "$SOAKR/release/open-streamer-$V-linux-amd64/openstreamer" -config "$SOAKR/root/etc/openstreamer/openstreamer.yaml"
   curl -s --retry 10 --retry-delay 1 --retry-connrefused http://127.0.0.1:28081/healthz
   ```

   The answer is `{"status":"ok"}`.

4. Start the load. `-rehearse` runs every operation, check and probe once first, which takes about 20 minutes:

   ```sh
   systemd-run --user --unit=osv2-soak-rehearsal --description='osv2 soak tool' --collect -p Restart=on-failure -p RestartSec=10 -p StartLimitIntervalSec=1h -p StartLimitBurst=6 "$SOAKR/bin/ossoak" run -data "$SOAKR" -rehearse -unit osv2-soak-rehearsal-server -user-unit
   ```

   Keep both unit names and both descriptions. The tool reads its own journal by the unit's name. Without a description, systemd writes the command line, and with it a path of your home, into that journal.

5. After the first pass, replace the country database once:

   ```sh
   cp "$SOAKR/geoip/country.mmdb" "$SOAKR/root/var/lib/openstreamer/geoip/country.mmdb.new"
   mv "$SOAKR/root/var/lib/openstreamer/geoip/country.mmdb.new" "$SOAKR/root/var/lib/openstreamer/geoip/country.mmdb"
   ```

   The next `reload` operation reads it, at most 10 minutes later. Then `load_errors` in the status of the config must be empty, and `out-hls-ts` must go on:

   ```sh
   jq -r '"user = \"\(.Viewer.Name):\(.Viewer.Password)\""' "$SOAKR/secrets.json" | curl -s -K - http://127.0.0.1:28081/api/v1/config/status | jq .load_errors
   ```

6. Open the console's tab for a short sample, as the last day of a run does for a day. `CONSOLE` is the full path of the console's checkout, and `OSC_SOAK_MIN_HOURS=0` lets the tab end when it is told to:

   ```sh
   CONSOLE="$HOME/open-streamer-console"
   mkdir -p "$SOAKR/console" "$CONSOLE/node_modules/.cache"
   docker run -d --rm --name osv2-console-soak-tab --ipc=host --network host --log-driver none \
     -u "$(id -u):$(id -g)" -e HOME="$CONSOLE/node_modules/.cache" \
     -v "$CONSOLE":"$CONSOLE" -w "$CONSOLE" \
     -v "$SOAKR/console-tab.json":"$SOAKR/console-tab.json":ro -v "$SOAKR/console":"$SOAKR/console" \
     -e OSC_E2E_ENV_FILE="$SOAKR/console-tab.json" -e OSC_SOAK_OUT="$SOAKR/console" -e OSC_SOAK_MIN_HOURS=0 \
     "$(jq -r .Images.Playwright "$SOAKR/plan.json")" npx playwright test e2e/soak-tab.spec.ts --project main
   ```

   Within two minutes the first line is there, with `"ok":true` and 4 cards:

   ```sh
   cat "$SOAKR/console/console-tab.jsonl"
   ```

   Then end the tab, before you kill anything. The second command prints `0` within a minute:

   ```sh
   touch "$SOAKR/console/stop"
   docker wait osv2-console-soak-tab
   ```

#### Kill each part once

The readings that the verdict rests on must meet a real restart before the first run does.

1. At about minute 25, kill the server:

   ```sh
   systemctl --user kill -s KILL osv2-soak-rehearsal-server
   ```

   The next report has one `server-restart` with the `api-down`, `stream-down` and stalls that a restart brings. It has no `stream-restart` and no `sample-blind`. The next check of `sign-ins` expects both standing sign-ins `restarted`, with no `auth-open`.

2. At about minute 30, kill the transcoder child of `abr-nv`. Its PID is in the table "Growth of the children" of the report:

   ```sh
   nice -n 19 "$SOAKR/bin/ossoak" report -data "$SOAKR"
   ```

   Put that number after `PID=`. The last line kills the process only when it is an `ostranscoder` child of the rehearsal's server, and does nothing without a number:

   ```sh
   PID=
   SERVER="$(systemctl --user show -p MainPID --value osv2-soak-rehearsal-server)"
   ps -o ppid=,comm= -p "${PID:?}" | grep -Eq "^ *$SERVER +ostranscoder\$" && kill -KILL "${PID:?}"
   ```

   The next report has one `transcoder-exit` on `abr-nv`, and no `encoder-fallback` and no `stream-restart`. Within 60 s the card has two sessions again:

   ```sh
   nvidia-smi --query-gpu=encoder.stats.sessionCount --format=csv,noheader
   ```

3. At about minute 35, kill the tool:

   ```sh
   systemctl --user kill -s KILL osv2-soak-rehearsal
   ```

   The unit is active again within 20 s and adopts the sources, so `docker ps` shows the same containers with the same age. The report shows a `resume` pause and its `reboot-recovery`. The tool then runs its first pass again, against the restarted server.

You can also suspend the host for 2 minutes once the second pass has ended, at about minute 57. Then wait 30 minutes. The first suspend of a run is otherwise the first one that anybody sees.

#### Read the rehearsal

After at least 60 minutes, and 30 minutes after a suspend, read the report. The rehearsal is done when all of this holds:

- Every row has evidence, but `conform-wrap`, `planned-restart` and `srt-rekey`, which an hour does not reach. The report asks for none of `console-tab`: its evidence is the line with `"ok":true` that the tab wrote.
- `out-srt-long` has no reconnect but those of the kills and of a suspend. [An SRT session that ended](#an-srt-session-that-ended) says how to look into another one.
- Every finding is explained: by a kill, or by the minutes before the setup was done.
- The table "Decode probes" has a count for every output without a secret, and "Picture and sound" a measure for each. A direct row at 45 ms or more is a fault of the server.
- The table "Failure restarts" has a row for every stream, and each reads 0.
- The host was under 85 % busy in every minute but those of the kills, and the [budgets](soak-plan.md#budgets) of the whole load hold.
- The share of each run is under the budget of a run. [Calibrate for an hour](#calibrate-for-an-hour) shows how to read the CPU of the sources.

A fault of the tool is fixed on `main`, and the rehearsal starts again.
An S1 or S2 of the server is fixed in a PATCH before the first run.

Then calibrate the bounds that [the soak plan](soak-plan.md#calibration-findings) lists, from what the rehearsal read. Each value is the S2 of the bound:

| Bound | Value |
|---|---|
| `docs-read` | The larger of 1000 ms and 5 times the 99th percentile of the judged `docs` checks. With so few checks, that is the slowest one. |
| `decode-errors` | One more than the most lines that a probe printed on an output with no other finding, `out-push` left out. |
| `av-offset-relay` | 440 ms, unless `play-s-fo`, `play-s-hls` or `play-s-rtsp` read more than 350 ms either way. Then 1.25 times the largest of these, rounded up to 10 ms. |
| `av-offset-push` | 800 ms, unless `out-push` read more than 640 ms either way. Then 1.25 times its largest, rounded up to 10 ms. |
| `av-creep` | The larger of 20 ms and twice the widest distance between two measures of one direct row, or of one relay row against the same base. |
| `player-reconnects`, `player-lost`, `output-resyncs`, `rung-gaps` | 1, unless a row or an output rose outside every planned and recovery window, with no other finding of its stream. Then 24 times its largest count in one hour, plus 1. |

`av-offset`, `av-marks` and `av-silent` are never calibrated. The lines of `out-push` are reported and never judged, so do not raise `decode-errors` for them.
The soak plan has the readings that the present values rest on.
The pull request says how many outputs and which rows each value rests on.

One pull request changes `internal/soak/bounds.go` and the page together, and merges before the first install.
After that no bound changes until both runs have passed.

#### Remove the rehearsal

```sh
systemctl --user stop osv2-soak-rehearsal osv2-soak-rehearsal-server
"$SOAKR/bin/ossoak" stop
rm -rf -- "${SOAKR:?}"
```

`ossoak stop` prints `0`, the number of containers that are left.

### Prepare a run

Do this step and the next ones once for `ladders`, and then once for `protocols`.

Build the tool from a clean checkout, and copy the root scripts beside it. The unit of the soak and the owner of the host run these copies, so a later checkout does not change them:

```sh
install -d -m 0700 "$SOAK" "$SOAK/bin"
GOTOOLCHAIN=go1.26.12 go build -o "$SOAK/bin/ossoak" ./cmd/ossoak
cp scripts/soak/lib.sh scripts/soak/install.sh scripts/soak/upgrade.sh scripts/soak/uninstall.sh "$SOAK/bin/"
```

For `ladders`, download the candidate and make the data directory:

```sh
gh release download "$V" -R ntt0601zcoder/open-streamer -p "open-streamer-$V-linux-amd64.tar.gz" -p SHA256SUMS -D "$SOAK/release"
"$SOAK/bin/ossoak" init -data "$SOAK" -version "$V" -nvenc -run ladders
```

For `protocols`, copy the archive from the directory of the first run, which [Go on with the other run](#go-on-with-the-other-run) moved aside to `$D`. Then make the data directory without `-nvenc`:

```sh
mkdir -p "$SOAK/release"
cp "$D/release/open-streamer-$V-linux-amd64.tar.gz" "$D/release/SHA256SUMS" "$SOAK/release/"
"$SOAK/bin/ossoak" init -data "$SOAK" -version "$V" -run protocols
```

In both cases, check the archive and the host:

```sh
"$SOAK/bin/ossoak" release -data "$SOAK" -archive "$SOAK/release/open-streamer-$V-linux-amd64.tar.gz" -sums "$SOAK/release/SHA256SUMS"
"$SOAK/bin/ossoak" preflight -data "$SOAK"
```

`init` prints 6 streams for `ladders` and 14 for `protocols`. Go on only when every line of `preflight` says `ok`.

### Install the server

The owner of the host runs the install, and then a first measure in the same sitting:

```sh
sudo sh "$SOAK/bin/install.sh" "$SOAK"
sudo sh "$SOAK/bin/uninstall.sh" "$SOAK" --measure | tee "$SOAK/measure-day0.txt"
```

With `--measure`, `uninstall.sh` reads and changes nothing. Taken now, it proves that the readings of the last day work.
It prints seven lines:

| Line | On day 0 |
|---|---|
| `measured-at` | Seconds since 1970, within two minutes of the install. |
| `dvr-bytes`, `state-other-bytes`, `webhook-file-bytes` | Each under 1048576, because nothing is recorded yet. |
| `webhook-file-limit` | `4194304` |
| `secret-files`, `secret-journal-lines` | `0` |

Then check the server, and that your user can read its journal:

```sh
systemctl is-active openstreamer
curl -s http://127.0.0.1:28081/healthz
journalctl -u openstreamer _TRANSPORT=stdout -n 1 -o json -q | grep -c '"_TRANSPORT"'
```

They print `active`, `{"status":"ok"}` and `1`. Start nothing before the last one prints `1`.

### Start the load

```sh
systemd-run --user --unit=osv2-soak --description='osv2 soak tool' --collect -p Restart=on-failure -p RestartSec=10 -p StartLimitIntervalSec=1h -p StartLimitBurst=6 "$SOAK/bin/ossoak" run -data "$SOAK"
```

The same line starts the tool again whenever its unit is gone. It goes on with the run, and adopts the sources that still run.
Never add `-new-run` to it: that flag only marks the start of another run, [after a PATCH](#fix-a-fault-of-the-server).

### Calibrate for an hour

Let the load run until the hourly checks, which start at 54 minutes and 40 seconds past each hour, have run twice. That takes up to two hours.
The check of the file webhook's filter compares two passes, so its first answer comes with the second one. When the server or the tool started again in between, wait for one more pass.
At the two ends of the last 60 minutes, read the CPU time of the containers, which no report has:

```sh
for c in $(docker ps --filter name=osv2-soak- --format '{{.Names}}'); do echo "$c"; docker top "$c" -o pid,cputimes; done
```

The difference over 3600 s is each container's share of a core. The report has the CPU of the server, its children and `ossoak`:

```sh
nice -n 19 "$SOAK/bin/ossoak" report -data "$SOAK" -day 0
```

The clock can start when all of this holds:

- Every active row with a cadence of an hour or less has evidence.
- The ledger has the answer of the file webhook's filter, `filtered`. This prints at least 1:

  ```sh
  grep -rh '"Row":"webhook-file"' "$SOAK/ledger" | grep -c '"Got":"filtered"'
  ```

- The run is within its [budgets](soak-plan.md#budgets), 3 cores and 3 GiB.
- The host was under 85 % busy in every minute.
- No S1 or S2 opened in the last 30 minutes, and each earlier one is explained. Streams are down before the setup is done, by design.

A run over its CPU or memory gets lighter, in this order:

1. Change a stream in `internal/soak/streams.go`: `preset: ultrafast` on the 360p rendition of `abr-sw` for `ladders`, or `abr-loop` without its 144p rendition for `protocols`. Merge the change into `main`, then [start the run over](#start-a-run-over-before-its-clock).
2. Stop `osv2-soak`, set `SourceHeight` to `270` in `plan.json`, and start it again. Give the other run the same height with `-source-height 270`.
3. Ask the owner of the host for a higher budget, or for a row to drop. The verdict then says that the row was not soaked.

#### Start a run over before its clock

A changed stream needs a new tool, a new `init` and a new install, and `init` and `install.sh` both refuse what is there already.
Before `clock-start` the directory holds no evidence, so remove both. Never do this to a run whose clock has started.

1. Stop the load. The second command prints `0`:

   ```sh
   systemctl --user stop osv2-soak
   "$SOAK/bin/ossoak" stop
   ```

2. The owner of the host removes the install. The script needs the data directory, so this comes first:

   ```sh
   sudo sh "$SOAK/bin/uninstall.sh" "$SOAK" --yes
   ```

3. Remove the data directory. The command keeps it when a clock has started, or when it cannot tell:

   ```sh
   test "$(grep -c '"clock-start"' "$SOAK/ledger/marks.jsonl")" = 0 && rm -rf -- "${SOAK:?}"
   ```

4. Update the checkout to `origin/main`, and go back to [Prepare a run](#prepare-a-run).

### Start the clock

First record where `main` stands. From here on, only fixes of the soak may change the product code.
This lists what changed since the candidate was cut:

```sh
git fetch origin
BASE="$V"
git diff --name-only "$BASE" origin/main -- cmd/openstreamer cmd/ostranscoder internal pkg third_party go.mod go.sum VERSION Makefile scripts docs ':!scripts/soak' ':!internal/soak' ':!internal/conform' ':!internal/avsync' ':!*_test.go' ':!docs/REBUILD_PLAN.md' ':!docs/superpowers' ':!docs/bug-review' ':!docs/testdata'
```

Every file must belong to the soak's docs, to the release notes or to a fix made for the soak. Otherwise stop, and ask the owner of the release.
Then save the base and start the clock:

```sh
git rev-parse origin/main > "$SOAK/freeze-base"
"$SOAK/bin/ossoak" mark -data "$SOAK" -kind clock-start
```

T0 is the time of this mark. A second one would count from zero again, so `ossoak mark` refuses it.
Within 10 s, `status.txt` in the data directory says `clock running` and gives T0 as `clock-start`.
Plan the daily check for T0 and every 12 hours after it, for example as a scheduled job.

### Daily check

Do this twice a day, at T0 and every 12 h after it. A check that comes late costs time, never evidence: the server, the load and the judge go on alone, and the clock stops by itself on an S1 or an S2.

Whoever does it needs nothing from the check before. The state is in the data directory: `status.txt`, `fixing.txt`, the reports and the ledger.
To take over a soak that somebody else started, begin here.

1. Read `status.txt`, and `fixing.txt` when it is there:

   ```sh
   cat "$SOAK/status.txt"
   cat "$SOAK/fixing.txt"
   ```

   `fixing.txt` is a claim: somebody works on a fix, or on the end of the run. A claim is alive when its time, its branch or its pull request moved within the last 24 h. While it is alive, only check that the tool runs, read the report and list what is new. Do not start, grade or fix anything. A dead claim is yours to take over: write it again with your own time.

2. Check that the tool runs:

   ```sh
   systemctl --user is-active osv2-soak
   ```

   After a reboot or a logout it does not. Start it with the line of [Start the load](#start-the-load), unless the claim says that the load was stopped to remove the run.

3. Judge the run. At T0 + 24 h, T0 + 48 h and so on, ask for the day that ended too, here day 3:

   ```sh
   nice -n 19 "$SOAK/bin/ossoak" report -data "$SOAK"
   nice -n 19 "$SOAK/bin/ossoak" report -data "$SOAK" -day 3
   ```

   Days are counted time, so after a pause a day is full later than the calendar says. Ask for it again then. The command exits 1 while an S1 or S2 is open.

4. Read the report's tables, as below, and [grade](#grade-a-finding) what waits for a grade.
5. For an S1 or an S2 that is a fault of the server, go to [Fix a fault of the server](#fix-a-fault-of-the-server). An S3 goes to the backlog, or into a docs fix.
6. From T0 + 144 h on, [open the console's tab](#open-the-console-tab) when `$SOAK/console/console-tab.jsonl` is not there.
7. When every condition that is still missing is one of the five `pending` ones, or can be met within two hours, claim the end of the run and [end it](#end-the-run). With a claim or without one, first [see whether the server was restarted](#see-whether-the-planned-restart-was-made): the planned restart is made once.

#### What to read in a report

| Table | What to look for |
|---|---|
| "Pass conditions still missing" | The column "Earliest". A condition that cannot be met before T0 + 168 h makes the run longer: tell the owner that day. |
| "Wraps and jumps" | From about T0 + 26 h on, one wrap seen and one window passed for every row that wraps. `play-s-fo` wraps later. A row without its window is a fault of the tool: fix it that day, while more wraps are to come. |
| "SRT key changes" | In `protocols`, at least one from about T0 + 26 h on. When the session of `out-srt-long` ended before its first change, find out why: a new session needs 26 h more. |
| "Sign-in checks" | The idle sign-in refused about every 13 h, and never an `auth-open`. |
| "Failure restarts" | 0 for every stream. The first one is an S2. |
| "Player losses and reconnects", "Output resyncs", "Rung gaps and input loss" | Rises that wait for a grade. |
| "Clock" | The paused and the starved hours, which have [budgets](soak-plan.md#pauses). |
| "Rows not in this run" | Only rows of the other run. |

#### The lines of `status.txt`

The tool writes the file again whenever a line changes.

| Line | Meaning |
|---|---|
| `clock` | `not-started`, `running` or `stopped`. |
| `counted-hours` | The whole hours that count, of 168. |
| `gate` | `closed` while a pause or the planned restart is being recovered from. The soak then starts no operation. |
| `in-flight` | The operations that run now. |
| `stopped-by` | A finding that stopped the clock. |
| `S1`, `S2`, `review` | An open finding, or one that waits for a grade, by its ID. |
| `missing`, `pending` | A pass condition that is not met. The `pending` ones come only with the end of the run. |

#### The operations of once a day

Some operations run once a day, at minute 46 of an hour, in UTC. Each explains something that looks like a fault in the journal or on a player:

| At | Runs in | Operation | What you see |
|---|---|---|---|
| 04:46 | `protocols` | `flap` | `s-fo` changes its input again and again for 2 minutes. |
| 05:46 | `protocols` | `listener-move` | The RTSPS port closes for a minute, and every RTSP player reconnects three times. |
| 06:46 | both | `sign-in-revoke` | The editor's password hash changes. The password stays the same. |
| 07:46 | both | `player-limit` | 48 SRT players on `s-vod`, and one refused. |
| 08:46 | both | `log-level` | The server's journal is quiet for about a minute, because the log level is `warn`. |
| 10:46 | `protocols` | `cli-token` | One short play of `s-srtc`. |

`storm` runs at 03:46, 09:46, 15:46 and 21:46 in both runs, and makes nearly every player reconnect.

#### The sign-ins that the tool holds

The tool keeps two sign-ins of the viewer open on the server for the whole run, for the row `sign-ins`.
Their tokens are in `sign-ins.json` in the data directory, so that a restart of the tool goes on with them. The file is a secret, with mode 0600.
Do not edit, copy or delete it during a run. Without it the tool opens new sign-ins, and the one that must reach the end of its 7 days starts from zero.
A restart of the server ends every sign-in. The next check then expects `restarted` for both, and opens them again.

### Grade a finding

A finding under `review` waits for a grade. Look at what the report shows for it, then give it a severity and one of the [fixed reasons](soak-plan.md#severity):

```sh
"$SOAK/bin/ossoak" grade -data "$SOAK" -finding stall.out-srt.20261224T03 -severity none -reason host-starved
```

An S1 or an S2 has stopped the clock already. A grade below S2 starts the clock again, as if it had never stopped.
For one that you confirm, use the reason `confirmed`, and go on with [Fix a fault of the server](#fix-a-fault-of-the-server).

These causes come from the host:

| What happened | Grade |
|---|---|
| Docker was upgraded or restarted, and every source ended at once. The host's package log has the time. | `source-fault` |
| The NVIDIA driver was upgraded, and `abr-nv` failed until the reboot. | `gpu-busy` |
| Somebody else opened NVENC sessions. Check with `nvidia-smi` that they are not the soak's two, and wait until they end. | `gpu-busy` |
| The tool or the host stood still for about 1.6 s or more, and an SRT session ended as `stalled`. The next section shows how to tell. | `host-starved` |

#### An SRT session that ended

The server ends an SRT session whose player acknowledges nothing for about 1.6 s. So a pause of the tool's process makes `out-srt-long` or `out-srt-pass` reconnect, and files a `player-reconnects` for review.
The heartbeats count the ended sessions by reason. Read them around the minute of the finding, here 03:17 UTC, with the share of the host's CPU that was busy:

```sh
grep -F '"At":"2026-12-24T03:17' "$SOAK/ledger/20261224.jsonl" | jq -c 'select(.k == "sample").Sample | {At, CPU: .Host.CPUBusy, Ended: (.Metrics // {} | with_entries(select(.key | startswith("openstreamer_output_sessions_ended_total{output=srt"))))}'
```

- The count of `stalled` rose while the host was busy, a heartbeat came late or something heavy ran on the host: grade it `none` with `host-starved`.
- The count of `stalled` rose with no such pause, or another reason rose: the server has to explain it. Look into it before you grade it.

After a reconnect of `out-srt-long`, the wait for a change of its SRT key starts again, and takes about 26 h.

#### Profiles

For a finding about memory, goroutines or descriptors, save the server's profiles while it still shows:

```sh
"$SOAK/bin/ossoak" profile -data "$SOAK"
```

It writes a heap profile and the goroutines into `profiles` in the data directory, and prints the two names. Never fetch them with `curl -u`, which puts the editor's password on a command line. Never commit them.

### Go on after a pause

A suspend, a reboot, a logout or a restart of the tool is a pause. It is not counted, and it does not set the clock back.

1. Start the tool with the line of [Start the load](#start-the-load) when its unit is gone.
2. After a reboot past T0 + 144 h, open the console's tab again. Its file stays, and its 24 h go on.
3. Read in the next report how long the recovery took, in "Recovery times", and what is left of the budgets of pauses.

The server comes back from a reboot by itself, because its unit is enabled.

### Fix a fault of the server

An S1 or S2 that you confirmed costs the run its days: the fix is another build, and the seven days start again on it.

1. Stop the clock for good, save the profiles, and claim the fix with the finding, the branch and the time:

   ```sh
   "$SOAK/bin/ossoak" mark -data "$SOAK" -kind stop-clock
   "$SOAK/bin/ossoak" profile -data "$SOAK"
   printf '%s\n' stall.out-srt.20261224T03 fix/out-srt-stall "$(date -u +%FT%TZ)" > "$SOAK/fixing.txt"
   ```

   `mark` judges the run first, which can take minutes late in a run. Write the time again at each step below. Do not set this mark before the fault is confirmed: only a new `clock-start` ends it.
   The command refuses the mark while the clock still counts, since no finding has stopped it then. `-again` writes it all the same, and the hours counted so far are lost.

   Leave the load running, so that later findings join the same fix. Stop it early only when the disk fills or the server crashes in a loop.

2. Fix the fault on a branch from `main`, with a failing test first, and merge the pull request. While the clock is stopped, the Docker test targets may run.

3. Check the freeze: run the `git diff` of [Start the clock](#start-the-clock) with `BASE="$(cat "$SOAK/freeze-base")"`. It must list only the files of the fixes, and docs pages.

4. [Withdraw the candidate](release.md#withdraw-a-candidate), then [make the next PATCH](release.md). For a fault of the console, release the console's PATCH first, and pin it in the bump.

5. Download the PATCH, and record it in the plan. `V` is now the PATCH, and `--clobber` replaces the old `SHA256SUMS`:

   ```sh
   V=<version>
   gh release download "$V" -R ntt0601zcoder/open-streamer -p "open-streamer-$V-linux-amd64.tar.gz" -p SHA256SUMS -D "$SOAK/release" --clobber
   "$SOAK/bin/ossoak" release -data "$SOAK" -archive "$SOAK/release/open-streamer-$V-linux-amd64.tar.gz" -sums "$SOAK/release/SHA256SUMS"
   ```

6. Stop the tool, so that the old run does not record the upgrade. When `$SOAK/console` is there, stop the tab and move its lines aside, also when the tab has ended already. `<version>` here is the build that failed:

   ```sh
   systemctl --user stop osv2-soak
   if [ -d "$SOAK/console" ]; then
     docker stop osv2-console-soak-tab
     mv -T -- "$SOAK/console" "$SOAK/console-<version>"
   fi
   ```

   `docker stop` finds no container when the tab has ended, which is fine. Lines left in place would count as the new run's, and the daily check would never open its tab.

7. The owner of the host upgrades the install. `upgrade.sh` reads the version from the data directory:

   ```sh
   sudo sh "$SOAK/bin/upgrade.sh" "$SOAK"
   ```

   When the fault was a secret in the server's log, the owner cleans the logs now, as [What stays after the removal](#what-stays-after-the-removal) says. The next measure counts the old lines again otherwise.

8. Mark the start of a new run, once. The command writes the mark and ends:

   ```sh
   "$SOAK/bin/ossoak" run -data "$SOAK" -new-run
   echo "$?"
   ```

   When it prints `0`, start the tool with the unchanged line of [Start the load](#start-the-load). It goes on with the new run, however often its unit restarts. `status.txt` then says `clock not-started`, and the seven days are counted from zero.
   On anything else there is no new run. Read the message, and do not start the tool before the command has printed `0`.

9. [Calibrate for an hour](#calibrate-for-an-hour) and [start the clock](#start-the-clock) again, with the PATCH as `V`. Move the daily check to the new T0, then remove the claim:

   ```sh
   (cd "${SOAK:?}" && rm -f -- fixing.txt)
   ```

A run that had passed on the older build is owed again on the PATCH, whole:

- When `ladders` finds the fault, nothing had passed yet. It starts again on the PATCH, and `protocols` follows on it.
- When `protocols` finds it, `protocols` goes first, in the install that is in place. After its pass and its removal, `ladders` is repeated on the same PATCH from a fresh install.

One thing spares a repeat: the files that differ between the two builds cannot run in the run that had passed.
Show that list to the owner of the release before the repeat starts, and ask whether the old run stands. Without a clear yes, repeat it.

### Fix a fault of the tool

A fault of `ossoak` needs no new run. Fix it on `main`, build the tool beside the running one, and replace it:

```sh
nice -n 19 env GOMAXPROCS=1 GOTOOLCHAIN=go1.26.12 go build -p 1 -o "$SOAK/bin/ossoak.new" ./cmd/ossoak
mv -f "$SOAK/bin/ossoak.new" "$SOAK/bin/ossoak"
systemctl --user restart osv2-soak
```

The restart is a pause, and the clock goes on after it.
When the fix changed a root script, copy the four scripts again too, as [Prepare a run](#prepare-a-run) does.
Every report judges the whole run again, so a changed rule holds from the start of the run. A changed bound is refused.
When a rule changed after the first run had passed, ask that run's verdict again with the new tool, on the directory that you moved aside. That answer counts.

### Open the console tab

At T0 + 144 h or later, open the console in a browser that stays there until after the planned restart.
`CONSOLE` is the full path of the console's checkout, and the image is the one that the plan pins:

```sh
CONSOLE="$HOME/open-streamer-console"
mkdir -p "$SOAK/console" "$CONSOLE/node_modules/.cache"
rm -f -- "$SOAK/console/stop"
docker run -d --rm --name osv2-console-soak-tab --ipc=host --network host --log-driver none \
  -u "$(id -u):$(id -g)" -e HOME="$CONSOLE/node_modules/.cache" \
  -v "$CONSOLE":"$CONSOLE" -w "$CONSOLE" \
  -v "$SOAK/console-tab.json":"$SOAK/console-tab.json":ro -v "$SOAK/console":"$SOAK/console" \
  -e OSC_E2E_ENV_FILE="$SOAK/console-tab.json" -e OSC_SOAK_OUT="$SOAK/console" \
  "$(jq -r .Images.Playwright "$SOAK/plan.json")" npx playwright test e2e/soak-tab.spec.ts --project main
```

The tab adds a line to `$SOAK/console/console-tab.jsonl` every 10 minutes. The first one comes within a minute or two.

### End the run

At T0 + 168 h or later, end the run in the order below. Two steps cannot be undone: the planned restart ends the uptime, and the removal takes the install away. So a verdict comes before each.

Claim the end of the run in `fixing.txt`, and write the claim again at each step:

```sh
printf '%s\n' epilogue 'verdict before the restart' "$(date -u +%FT%TZ)" > "$SOAK/fixing.txt"
```

If you take over a dead claim, go on from the step that it names.

#### See whether the planned restart was made

Do this first whenever you come to the end of a run, with a claim or without one. A claim can be gone after the restart, and the verdict before the restart still exits 0 then, so neither says that the restart was made.

This reads the last `planned-restart` mark of this run, and counts the starts of the server in the 10 minutes after it:

```sh
MARK="$(jq -rRn 'reduce (inputs | fromjson? | .mark) as $m (""; if $m.Kind == "run-start" then "" elif $m.Kind == "planned-restart" then $m.At else . end)' "$SOAK/ledger/marks.jsonl")"
if [ "$?" != 0 ]; then
  echo 'marks not read'
elif [ -z "$MARK" ]; then
  echo 'no mark'
else
  AT="$(date -d "$MARK" +%s)"
  journalctl -q -u openstreamer _PID=1 --since "@$AT" --until "@$((AT + 600))" -o cat | grep -c '^Started '
fi
```

- `marks not read`: this says nothing about the restart. Check that `SOAK` is set, and run it again.
- `no mark`: the restart was not made. Go on with the next section.
- `1` or more: the restart was made. Never make it again, and never go back before [End the console tab](#end-the-console-tab). Go on there, or from a later step that a claim names.
- `0`: the mark was written, and no restart followed. While the mark is less than 10 minutes old, wait and count again. After that, see [A planned restart that was not made](#a-planned-restart-that-was-not-made).

Do not use the time of the server's last start in place of the count. A later crash or reboot moves it.

#### Ask the verdict before the restart

The tab must be 24 h old:

```sh
nice -n 19 "$SOAK/bin/ossoak" verdict -data "$SOAK" -stage before-restart
echo "$?"
```

Go on only when it exits 0. It then has no reasons, and nothing under `pending` but `planned-restart`, `tab-after-restart` and the three that start with `uninstall-`.
On exit 1, remove the claim. The reasons say what to do:

- A span, a wrap, `tab-day` or `sign-in-life`: let the run go on until the time that the report gives as the earliest, then ask again.
- `evidence:` and a row: find out whether the tool or the server is at fault.
- `finding:` or `review:` and a finding: grade it, or fix it.

#### Restart the server

1. [See whether the restart was made](#see-whether-the-planned-restart-was-made) already, and go on only when it was not. Then ask the owner of the host to be ready. A mark that no restart follows within 10 minutes is an S1. If the wait takes more than an hour, ask the verdict above again.
2. Wait for minute 51 to 53 of an hour, when no long operation runs. In `ladders`, check that the card has exactly two sessions:

   ```sh
   nvidia-smi --query-gpu=encoder.stats.sessionCount --format=csv,noheader
   ```

   With more than two, somebody else uses the card: wait until they end, since the restarted ladder needs its sessions. With fewer, `abr-nv` does not encode: read its findings in a new report. Write no mark until the count is two. Leave this check out when `ladders` runs without `-nvenc`.

3. Write the mark, and wait until `status.txt` says `gate closed` and `in-flight 0`, which takes at most 20 s:

   ```sh
   "$SOAK/bin/ossoak" mark -data "$SOAK" -kind planned-restart
   grep -E '^(gate|in-flight)' "$SOAK/status.txt"
   ```

4. Within 5 minutes of the mark, the owner restarts the server:

   ```sh
   sudo systemctl restart openstreamer
   ```

The next report has a `restart-recovery` under 120 s and no `console-down`. It is timed from the last heartbeat that read the old process, so the wait for the owner is not part of it. The next check of `sign-ins` reads `restarted` for both, with no `auth-open`.

#### End the console tab

One hour after the restart, end the tab. The second command prints `0` within a minute. When it finds no such container, the tab has ended already:

```sh
touch "$SOAK/console/stop"
docker wait osv2-console-soak-tab
```

#### Ask the verdict before the measure

The server, the load and the tool still run:

```sh
nice -n 19 "$SOAK/bin/ossoak" verdict -data "$SOAK" -stage before-uninstall
echo "$?"
```

Go on only when it exits 0, with nothing under `pending` but the three conditions of the measure.
When a sample of the tab is what is missing, [open the tab](#open-the-console-tab) again, wait for its line and end it as before.

#### Measure

The owner of the host measures the install. Nothing stops, and nothing is removed:

```sh
sudo sh "$SOAK/bin/uninstall.sh" "$SOAK" --measure | tee "$SOAK/uninstall.txt"
```

It prints the seven lines of day 0. Both counts of secrets must be `0`.
When `secret-journal-lines` is above `0`, the server wrote a secret into its log: see [What stays after the removal](#what-stays-after-the-removal).

#### Ask the final verdict

Within an hour of the measure:

```sh
nice -n 19 "$SOAK/bin/ossoak" verdict -data "$SOAK" > "$SOAK/verdict.txt"
echo "$?"
head -n 1 "$SOAK/verdict.txt"
```

It prints `0` and `PASS`.
On a `FAIL`, remove nothing: the install, the load and the tool are still there. The cause is a line of the measure.
For a fault of the script or of the tool, fix it and measure again. For a fault of the server, go to [Fix a fault of the server](#fix-a-fault-of-the-server).

### Remove the run

After the pass, and within three hours of the measure, stop the load. A measure that is older than that counts as not taken.

1. End the job that starts the daily check, or it starts the load again.
2. Stop the tool, then remove its containers. The second command prints `0`:

   ```sh
   systemctl --user stop osv2-soak
   "$SOAK/bin/ossoak" stop
   ```

3. The owner of the host removes the install:

   ```sh
   sudo sh "$SOAK/bin/uninstall.sh" "$SOAK" --yes | tee "$SOAK/uninstall-final.txt"
   ```

   > **Warning:** This deletes the server, its config, its recordings, its VOD files and its user for good. Run it only after a `PASS`, or when the soak is given up.

4. Delete the secret files of the data directory. The rest is the evidence of the run, and stays:

   ```sh
   (cd "${SOAK:?}" && rm -f -- secrets.json scan.list openstreamer.yaml mediamtx.yml tls/key.pem console-tab.json sign-ins.json fixing.txt .tmp-*)
   ```

5. After `ladders`, release the NVIDIA driver with `apt-mark unhold`. Until then it gets no security update.

#### What stays after the removal

The removal deletes no log. Two things of the server stay on the host:

- the journal's entries of the unit `openstreamer`;
- a second copy of them in the system's syslog files, on a host whose journald forwards to syslog. A log shipper that reads those files has them too.

The first line prints `active` when a syslog daemon runs. The second shows the setting of the forwarding, of which the last line without a `#` counts:

```sh
systemctl is-active rsyslog
systemd-analyze cat-config systemd/journald.conf | grep ForwardToSyslog
```

Without a leak they hold no secret, and age out by themselves.
After a measure with `secret-journal-lines` above `0`, the owner of the host cleans both places, and what a shipper took from them.
After a fix, do it once `upgrade.sh` has installed the PATCH and before you mark the new run. When the soak is given up instead, do it before `scan.list` is deleted, which holds the secrets to look for.
journald cannot delete the entries of one unit. These two lines delete every older entry of the whole host, so ask its owner first:

```sh
sudo journalctl --rotate
sudo journalctl --vacuum-time=1s
```

Before you mark a new run, repeat the check of the journal from [Install the server](#install-the-server). While it prints `0`, the tool cannot tell that the journal is readable, and the run could never pass: restart the server and check again.
The secrets are the soak's own, and open nothing once the install is gone.

### Go on with the other run

Move the data directory aside, under a name with the run, the version and the date:

```sh
D="$SOAK-ladders-$V-$(date -u +%Y%m%d)"
test ! -e "$D" && mv -T -- "$SOAK" "$D"
```

Write `protocols` in the name when that is the run that ended.
Ask the owner of the host whether the other run may start, since it takes the host for eight days or more. Then go back to [Prepare a run](#prepare-a-run).

After the last run, undo what was changed on the host for the soak, such as the settings of the lid and of the suspend.

### Give up a soak

To end a soak without a verdict:

1. End the job that starts the daily check.
2. Stop the load, and the console's tab when it runs:

   ```sh
   systemctl --user stop osv2-soak
   "$SOAK/bin/ossoak" stop
   docker stop osv2-console-soak-tab
   ```

3. Remove the install and the secret files, as steps 3 to 5 of [Remove the run](#remove-the-run) say, and undo the settings of the host.

The ledger and the reports stay. The build is not promoted.

## Check it worked

The soak passed when both runs passed on one build and under the same bounds.
Compare the last passed directory of each run, here `$D` for the one moved aside and `$SOAK` for the last one:

```sh
for run in "$D" "$SOAK"; do
  head -n 1 "$run/verdict.txt"
  grep -E '^(version|archive_sha256)=' "$run/plan.env"
  grep '"clock-start"' "$run/ledger/marks.jsonl" | tail -n 1 | jq -r .mark.BoundsHash
done
```

Both runs print `PASS`, and the same version, SHA-256 and hash of the bounds.
When the owner of the release let a run stand on an older build, the version and the SHA-256 differ, and the owner's answer is on record.

If a rule of the judge changed after the first pass, ask that run again with the tool as it is now. It must exit 0:

```sh
nice -n 19 "$SOAK/bin/ossoak" verdict -data "$D"
```

Then [promote the build](release.md#try-it-and-promote-it), and say with it which cases the two verdicts name as not soaked.

## Troubleshooting

| Situation | What to do |
|---|---|
| `preflight` prints `FAIL` for `host load`, `memory`, `other servers` or `user units` | Find what else runs on the host, and stop it with its owner's consent. Then run `preflight` again. |
| `preflight` prints `FAIL` for `nvenc` | Something else uses the card. Wait until it ends. Without a free card, `ladders` can run without `-nvenc`, and the verdict then says that NVENC and AV1 were not soaked. |
| The check of the journal prints `0` after the install | Your user cannot read the system's journal. Join the group `systemd-journal`, log out and in again, and repeat the check. |
| `install.sh` fails halfway | Run `uninstall.sh` with `--yes`, then `install.sh` again. |
| `ossoak init` says that a file is there already | The directory holds a soak. `init` never writes over one, so use another directory or move that one aside. |
| `ossoak run` exits at once, and systemd gives up on the unit | Read `journalctl --user -u osv2-soak`. The tool refuses a server of another version than the run's, and a run whose clock started under other bounds. |
| The planned restart left a `restart-recovery` of severity S1 | See [A planned restart that was not made](#a-planned-restart-that-was-not-made) below. |
| `ossoak verdict` exits 2 | `uninstall.txt` is not a whole measure. The message names the line. Measure again. |

### A planned restart that was not made

Count the starts of the server in the 10 minutes after the mark, as [See whether the planned restart was made](#see-whether-the-planned-restart-was-made) says:

- `0`: the restart was not made, and `planned-restart` stays pending. Grade the finding `none` with the reason `tool-fault`, go back to [Ask the verdict before the restart](#ask-the-verdict-before-the-restart), and restart with a new mark.
- `1` or more: the restart was made and did not recover in time, which is a fault to look into. Do not restart again, and do not grade it `tool-fault` for this reason.

## See also

- [Soak plan](soak-plan.md)
- [`ossoak`](../reference/cli.md#ossoak)
- [Make a release](release.md)
- [Testing and CI](testing-and-ci.md)

---
title: Run osconsole
description: Serve the console on its own, for one server or several.
type: how-to
audience: [operators]
---

`osconsole` is a small Go binary from the console's repository.
It serves the same console as the server embeds, on its own address, and offers a named list of servers to pick from.
Use it on an operator's machine, or on one host that manages several servers.
This guide gets `osconsole`, gives it a list of servers, lets each server accept it, and serves it over HTTPS beyond loopback.

`osconsole` has no proxy: the browser calls each server's API itself.
So each server must list the console's origin in its `server.api.cors.origins`.

## Before you begin

- One or more running servers, whose API listeners the browser can reach. The examples use `192.0.2.10:8081` and `[2001:db8::1]:8081`.
- A way to edit each server's config file and to restart it.
- A Linux, macOS or Windows machine to run `osconsole` on, and a browser.
- `curl` and `sha256sum`, to get the binary and check the result.

## Steps

### Get osconsole

Each release of the [console repository](https://github.com/ntt0601zcoder/open-streamer-console/releases) carries `osconsole` for four platforms: `linux-amd64`, `linux-arm64`, `darwin-arm64` and `windows-amd64`.
The Windows file ends in `.exe`.
The release's `SHA256SUMS` lists the digest of each file.

Download the binary and `SHA256SUMS` from the same release, check the binary, and make it executable:

```sh
curl -fLO https://github.com/ntt0601zcoder/open-streamer-console/releases/download/<version>/osconsole-<version>-linux-<arch>
curl -fLO https://github.com/ntt0601zcoder/open-streamer-console/releases/download/<version>/SHA256SUMS
sha256sum -c --ignore-missing SHA256SUMS
chmod +x osconsole-<version>-linux-<arch>
mv osconsole-<version>-linux-<arch> osconsole
```

`sha256sum` prints `OK` after the file's name when the digest matches.
`./osconsole -version` prints `osconsole` and the release tag.

### Write the server list

`osconsole` reads one environment variable, `OPENSTREAMER_CONSOLE_SERVERS`: the servers that its login page offers by name.
`openstreamer` reads no console variable, and its embedded console has no list.

The value is a list of entries separated by commas. Each entry is a name, an `=` and an address:

```sh
export OPENSTREAMER_CONSOLE_SERVERS='edge-1=192.0.2.10:8081,lab=http://[2001:db8::1]:8081'
```

- **The name** is required: 1 to 40 letters, digits, spaces, `.`, `_` or `-`. No two names are the same, ignoring case.
- **The address** is `host:port`, with an optional `http://` or `https://` in front. The scheme is `http` by default, and is written in lower case.
- **The host** is an IPv4 address, an IPv6 address in brackets, or a DNS name, and is written in lower case.
- **The port** is required, from 1 to 65535. Leading zeros are dropped.
- **No path, query, user name or trailing `/`** may follow the port.
- **At most 32 entries.**

White space around an entry, a name or an address is trimmed, so `lab = http://[2001:db8::1]:8081` is the same entry.
An empty or unset variable gives no list: the login page then offers **Other address…** only.

A bad list stops `osconsole` with exit code 2.
The error names the entry's number and the rule it breaks, never the value:

| Error | Cause |
|---|---|
| `console: servers: entry 2: a name is required (name=address)` | The entry has no `=`, or nothing before it. A comma at the end of the list makes an empty entry too. |
| `console: servers: entry 2: the name is 1 to 40 letters, digits, spaces, '.', '_' or '-'` | The name is too long, or holds another character. |
| `console: servers: entry 2: the name is repeated` | An earlier entry has the same name, ignoring case. |
| `console: servers: entry 2: the address is not [http:// or https://]host:port` | The address breaks one of the rules above, such as a missing port. |
| `console: servers: more than 32 entries` | The list is too long. |

### Start osconsole

```sh
./osconsole
```

It serves on `127.0.0.1:8090` by default, and logs one JSON line on stderr when it listens, with the message `osconsole: listening` and its `addr`.
Open `http://127.0.0.1:8090/` and pick a server.

| Flag | Meaning |
|---|---|
| `-listen` | The address to serve on. The default is `127.0.0.1:8090`. |
| `-tls-cert` | A PEM certificate to serve HTTPS with. It needs `-tls-key`. |
| `-tls-key` | The PEM private key of `-tls-cert`. |
| `-hosts` | Extra host names, separated by commas, that may read the server list. IP addresses and `localhost` always may. |
| `-version` | Print `osconsole` and its version, and exit. |

- **Exit codes.** 0 after a clean stop by SIGINT or SIGTERM, 1 when serving fails, and 2 for a usage or configuration error.
- **Logs.** Once it listens, `osconsole` logs JSON lines on stderr. An error before that is one line of plain text on stderr.
- **Errors.** An error names the flag, as in `osconsole: -tls-cert: the file cannot be read`, or the entry of the list. It never names a file path or a value of the list.

### Let each server accept the console

The console's origin is the scheme, host and port in the browser's address bar.
For `osconsole` on its default address, that is `http://127.0.0.1:8090`.

On each server of the list, add that origin to `server.api.cors.origins`:

```yaml fragment
server:
  api:
    cors:
      origins: [http://127.0.0.1:8090]
      expose_headers: [ETag, Retry-After]
```

Then restart that server: like every `server.api` key, `server.api.cors` takes effect at the next start.

> **Caution:** The browser sends your password to each server you sign in to.
> To an `http://` address on another machine, the password crosses the network in clear, and the console says so.
> Give such a server `server.api.tls_listen`, and list it by its `https://` address.
[Allow another origin](allow-another-origin.md) explains each key, and what the API then sends.

### Serve it beyond loopback

On a `-listen` address that is not a loopback address, serve HTTPS: give `-tls-cert` and `-tls-key`.
Without them, `osconsole` logs one warning at start, because anyone on the network path can change the page and read passwords:

```text
osconsole: -listen is not a loopback address and has no TLS: anyone on the network path can change the page and read passwords; set -tls-cert and -tls-key
```

Serve it over HTTPS, under the name that the browser uses:

```sh
./osconsole -listen 0.0.0.0:8443 -tls-cert console.crt -tls-key console.key \
  -hosts console.example.net
```

The console's origin is then `https://console.example.net:8443`, and that is the origin each server lists.
A console served over HTTPS cannot call a server's `http://` API on another machine: serve that API over `server.api.tls_listen`.
[Allow another origin](allow-another-origin.md) covers the https page and the http server.

### Name the hosts that open it

`osconsole` serves its server list as `config.json`, at the root of its address.
It serves that file only when the request's `Host` header is an IP address, `localhost`, or a name given in `-hosts`, compared ignoring case.
Any other host gets a 404.

This stops DNS rebinding.
A hostile web page can point its own DNS name at your console's address, and the browser then treats the console as that page's origin.
Such a request carries the hostile name in `Host`, so it gets the 404, and the page cannot read your list of servers.

So when you open the console by a name, give that name:

```sh
./osconsole -hosts console.example.net,ops.example.net
```

`-hosts` takes DNS names only. An IP address in it stops `osconsole` with `osconsole: -hosts: entry 1: not a host name`.

The rest of the console, the page and its files, is served to any host: it holds nothing private.

## Check it worked

Ask `osconsole` for its server list:

```sh
curl -s http://127.0.0.1:8090/config.json
```

```json
{"mode":"standalone","version":"<version>","servers":[{"name":"edge-1","url":"http://192.0.2.10:8081"},{"name":"lab","url":"http://[2001:db8::1]:8081"}]}
```

Each address is written in full, with its scheme.
Ask for it again under a name that `-hosts` does not list:

```sh
curl -s -o /dev/null -w '%{http_code}\n' -H 'Host: other.example.org' http://127.0.0.1:8090/config.json
```

The answer is `404`.

In the browser, open `http://127.0.0.1:8090/`, pick `edge-1` under **Server**, and sign in.
The slate at the top of the page shows the server and your user name.

## Troubleshooting

**"This console's server list isn't served for the host name".**
You opened the console by a name that `-hosts` does not list.
Start `osconsole` with `-hosts` and that name, or open it by its IP address.
**Other address…** still works.

**"Can't reach edge-1."**
That server does not list the console's origin in `server.api.cors.origins`, or it is down or slow.
The message names the origin to list. Add it, as [Allow another origin](allow-another-origin.md) shows, and restart that server.

**`osconsole: -listen: the address cannot be listened on`.**
Another process holds the address, or the address is not one of this machine's. It exits with code 1.

**An error that `-tls-cert` and `-tls-key` must be set both or neither.**
Give both flags, or neither. The two files must hold a PEM certificate and its private key.

## See also

- [Use the console](use-the-console.md) walks through signing in and the console's pages.
- [The console](../concepts/console.md) explains the embedded and the standalone console.
- [Allow another origin](allow-another-origin.md) covers `server.api.cors`.
- The [console repository's README](https://github.com/ntt0601zcoder/open-streamer-console/blob/main/README.md) and its [security notes](https://github.com/ntt0601zcoder/open-streamer-console/blob/main/SECURITY.md).

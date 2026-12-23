# Deploying ops-cockpit

The Cockpit is one binary and one data directory. It runs on any host that can run a Go binary (Linux, macOS or Windows, amd64 or arm64) and it assumes no cloud, tunnel or identity provider. This page covers three shapes:

| Shape | Who reaches the server | How |
|---|---|---|
| [A. One machine](#a-one-machine-on-loopback) | the machine it runs on | plain HTTP on `127.0.0.1` |
| [B. A private network](#b-a-private-network-with-a-tls-front) | your machines on a private network (a LAN or a mesh VPN) | HTTPS from a TLS front on that network, plain HTTP on loopback behind it |
| [C. A public host](#c-a-public-host) | anything on the internet that has a credential | HTTPS from a reverse proxy, or the server's built-in TLS |

Then: [running it as a service](#running-it-as-a-service), [tokens and secrets](#tokens-and-secrets), [backup and restore](#backup-and-restore), [upgrades](#upgrades), [resource use](#resource-use), [limits and advice](#limits-and-advice) and [removal](#removal).

What was tested is said where it matters. Shape A and the token commands were run on Windows; shape B was run with a mesh VPN's HTTPS proxy in front of a server on a Windows host, with a Windows and a macOS machine. Parts marked **Not tested** are written from the code and the settings but were not run as a whole.

## Before you start

- **The binary.** A release archive, or `make build` from source; see the [README](../README.md#get-the-binary). A host never needs ops-kit installed: the server only imports its wire contract at build time.
- **The data directory** holds the database (`ops-cockpit.db`, with `-wal` and `-shm` beside it) and, unless you supply them, two generated keys: `token-pepper` and `session-key`. The default is `<user config dir>/ops-cockpit`. On Unix the server keeps the directory `0700` and its files `0600` at every start. **On Windows it changes no permissions:** keep the data directory under the user profile of the account that runs the server (the default is), never in a shared place such as `C:\ProgramData`, where other local users could read the keys.
- **Secrets** come from files or environment variables, never from the command line. Each is at least 32 random bytes. Keep the secret files beside the data directory, not inside it, readable by the server's user only.
- **Every machine needs** its own machine token (see [tokens and secrets](#tokens-and-secrets)), and the shared read token too, unless it runs opskit v0.4.0 or newer and its reads and writes go to the same address (scheme, host and port): such an `opskit` reads with its machine token when no read token is set. No machine needs the admin token.
- **Pointing a machine at the server** is two edits in the kit's config, `cockpit_url` and `cockpit.machine_id` in `profile.yaml` and two secret references in `equip.yaml`, as in the [README](../README.md#pair-a-machine). Use the server's public origin as `cockpit_url` (for example `https://cockpit.example.com`).

## A. One machine, on loopback

The [README's quick start](../README.md#quick-start-on-one-machine) is this shape: the server on `127.0.0.1:8740`, the browser and the machine's `opskit` on the same host. Nothing else is needed: the public origin defaults to the listen address, and the session key and pepper are generated in the data directory.

- Sign-in works over plain HTTP in Chrome and Firefox. Safari drops the secure cookie on plain HTTP; use shape B or C (or a local TLS front) for Safari.
- To serve a second server on the same machine, give it another `--listen` port and another data directory. The session cookie's name carries the port, so the two keep separate sessions.
- Tested on Windows: the server and a machine's `opskit` on one host; inventory, bus, memory, sign-in, revocation and an outage (below).

**When the server is down** (tested): nothing on the machine fails. `opskit bus send` still succeeds and keeps the message in its local outbox, `opskit daemon run --once` exits 0 with a warning, and the next daemon cycle after the server is back delivers what was queued.

## B. A private network with a TLS front

Your machines reach the server over a private network, through something on that network that terminates HTTPS and forwards plain HTTP to the server on loopback. That front can be the HTTPS proxy of a mesh VPN (for example `tailscale serve`), or a reverse proxy such as Caddy or nginx with a certificate your machines and browsers trust.

On the server host (Unix shell; the PowerShell secrets block in the README works the same):

```sh
umask 077 && mkdir -p ~/cockpit && cd ~/cockpit
openssl rand -hex 32 > read-token
openssl rand -hex 32 > login-secret
ops-cockpit serve --data-dir data --read-token-file read-token --login-secret-file login-secret \
  --listen 127.0.0.1:8740 --behind-tls-proxy --public-origin https://cockpit.example.com
```

Then point the front at `http://127.0.0.1:8740` under the name `cockpit.example.com`, reachable only inside the private network.

- `--behind-tls-proxy` is needed even on loopback: without it every client arrives from `127.0.0.1` and all share one sign-in rate limit, so anyone who can reach the front could keep you from signing in with five wrong tries a minute.
- **The front must append `X-Forwarded-For`.** The server takes the right-most entry as the client's address, and trusts exactly one hop. A front that does not append it, or a port that clients can reach without going through the front, lets a client choose its own rate-limit key. Check your front's documentation; whether a given mesh VPN proxy appends it was not tested.
- `--public-origin` is the `https://` address browsers and machines use. The server answers only that host (and loopback names), and a browser write must carry exactly that `Origin`.
- The session cookie is `__Host-ops-cockpit-session`; every browser that trusts the certificate can sign in.
- Each machine's `profile.yaml` has `cockpit_url: https://cockpit.example.com`. The kit must trust the certificate (the system trust store).
- The front must not buffer `GET /v1/fleet-events/stream` and must allow an idle connection longer than 25 s (the stream's ping interval). **Not tested** with a proxy other than the one below.

Tested this way: a mesh VPN's HTTPS proxy on a Windows host in front of a loopback server, with a Windows and a macOS machine. Inventory, bus and the doctor's Cockpit checks worked from both machines. A server outage of about 45 s left a bus message in the sender's outbox, and it was delivered about 20 s after the restart. A revoked token was refused with `401` on its next request. Sign-in over HTTPS with the `__Host-` cookie was tested by script, not in a browser.

**Built-in TLS on a private address instead of a front** (**Not tested**): `--listen <private-ip>:8740 --tls-cert cert.pem --tls-key key.pem --public-origin https://cockpit.example.com:8740`, with a certificate from a private CA your machines trust, or a public name with a DNS challenge. Allow the port from the private network only. A new certificate needs a restart.

## C. A public host

The server is reachable from the internet, so every credential and every limit in [SECURITY.md](../SECURITY.md) matters. **Not tested** as a whole; the server-side settings are the same as shape B's, which were.

- **Behind a reverse proxy** (recommended): the server on `127.0.0.1:8740` with `--behind-tls-proxy --public-origin https://cockpit.example.com`, and a reverse proxy (Caddy, nginx, a load balancer or a tunnel) that terminates TLS, appends `X-Forwarded-For`, forwards to the server and is the only way in. If the proxy runs on another host, bind the server to a private address and firewall it to the proxy; the server warns at start-up that plain HTTP is reachable there.
- **Built-in TLS:** `--listen 0.0.0.0:443 --tls-cert ... --tls-key ... --public-origin https://cockpit.example.com`. The server speaks HTTP/1.1 and HTTP/2 and has no connection limit of its own; a proxy in front is the better place for rate and connection limits.
- **Supply the session key and the pepper** from your secret store (`--session-key-file`, `--token-pepper-file`, or the `OPS_COCKPIT_*_FILE` variables) when the data volume is snapshotted or shared, so that the volume alone holds no key.
- **The proxy:** one hop, no response buffering on `/v1/fleet-events/stream`, an idle timeout above 25 s, and a request body limit of at least 1 MiB.

Without TLS or `--behind-tls-proxy`, a non-loopback listen address refuses to start and creates nothing. `--behind-tls-proxy` without `--public-origin` refuses, and so does an `http` public origin off loopback.

## Phone approval (`--approvals`)

`--approvals` (or `OPS_COCKPIT_APPROVALS=true`) turns on the server side of the phone approval queue of contract 1.9. It is off by default. On, the server refuses to start unless `--public-origin` is set explicitly, because a passkey is bound to that origin: use the `https://` address of shape B or C. Passkeys work only on an `https` origin or on `localhost`; the server does not check which one you gave it.

- **Shape A has no use for it.** On a loopback-only server the phone cannot reach the server, and on the same machine the terminal is the better place to approve. Leave it off.
- **A passkey needs a name.** The phone's browser makes and uses a passkey only on `https` with a DNS name and a certificate it trusts, or on `localhost`. An IP address cannot hold a passkey, not even over `https`. Shape B can use it with the mesh VPN's name and certificate; shape C with its public name and certificate.
- **The screens.** With `--approvals` on, the web app shows Approvals in its navigation and serves the enrollment page that `opskit` links to. Off, neither exists.
- **An answer acts only where a person set it up.** An `opskit` from v0.3.0 on acts on an answer only on a machine where a person has set phone approval up; on any other machine an answer given on the phone changes nothing. This has not yet been proven end to end with a real phone.
- **Nothing is deleted.** Every request, with its whole command text, and every enrollment is kept. Read the [phone approval section of SECURITY.md](../SECURITY.md#phone-approval-off-by-default) before you turn it on: every holder of the read token can read the command texts.

## Web push (`--web-push`)

`--web-push` (or `OPS_COCKPIT_WEB_PUSH=true`) lets the server tell the owner's phones and browsers that a machine's approval request is waiting. It is off by default and needs `--approvals`. With it on, the server makes outbound connections, which it never does otherwise. Read the [web push part of SECURITY.md](../SECURITY.md#web-push-off-by-default) before you turn it on. **Not tested** with a real phone; the repository's browser tests cover the Notifications panel and the service worker.

```sh
ops-cockpit serve --data-dir data --read-token-file read-token --login-secret-file login-secret \
  --listen 127.0.0.1:8740 --behind-tls-proxy --public-origin https://cockpit.example.com --approvals --web-push
```

- **At start.** Without `--approvals` the server refuses to start and says `--web-push needs --approvals`. Each push names a contact to the push service: `--web-push-contact` (`OPS_COCKPIT_WEB_PUSH_CONTACT`), an `https:` URL or a `mailto:` address with an `@`. Its default is the public origin, so the push services learn the Cockpit's name. Set another contact if you do not want that. A contact that breaks the rule makes the server refuse to start, and so does the default when the public origin is plain `http`. A contact given while web push is off is ignored, with a warning. Once on, the log has the line `"msg":"web push: on"` with the server key's id and the number of devices.
- **Shape A** (one machine): leave it off. Phone approval has no use there, so web push has none either.
- **Shape B** (a private network): it works if the server host can open HTTPS connections to the internet on port 443. The push goes from the server to the phone's push service on the internet; opening the Cockpit after a tap still needs the phone on your private network. The default contact tells the push services the Cockpit's private name, for example a mesh VPN name; set `--web-push-contact` if that matters to you.
- **Shape C** (a public host): it works. An egress firewall is the place to hold the server to the push services (see below).
- **Egress.** The server connects to the push service of each subscribed browser, over HTTPS on port 443, with no proxy. It also needs DNS. The browser's maker chooses the push service. Some hosts in use today, as examples only, because they can change: `*.push.apple.com` (Apple), `fcm.googleapis.com` (Google Chrome), `updates.push.services.mozilla.com` (Firefox), `*.notify.windows.com` (Microsoft Edge). `ops-cockpit web-push list` shows the host each of your devices uses. An egress firewall must allow outbound TCP 443 to those hosts. Behind an egress proxy web push does not work, because the server uses none. When the server cannot connect, the device's state is `present-inert` with the failure `unreachable`. The panel then says "The last notification to this device failed at 14:02: the push service could not be reached." Requests still show in the Approvals view.
- **Choose the public address, port included, before the first passkey is enrolled and before the first device turns notifications on.** Then keep it.
  - A passkey belongs to the RP ID it was made for, a domain name without a port. Each machine also checks that an approval comes from the exact origin it pinned, port included (V6 and V7 of ADR-0008 in ops-kit). A new port means pinning the new origin again at each machine's terminal. A new name means enrolling every passkey again.
  - The page registers its service worker on its own origin (`/sw.js`, scope `/`), and a push subscription belongs to that worker. The Home Screen app on an iPhone or iPad is the web app manifest of that origin. A device that turned notifications on at the old address does not move with it. Turn notifications on again from the new address, and on an iPhone or iPad add the Cockpit to the Home Screen again.
  - The server does not record which address a device subscribed on, so it goes on sending to the old devices. Remove them with `ops-cockpit web-push forget --all` before you turn notifications on again.
  - Each machine's `cockpit_url` changes too ([before you start](#before-you-start)).
- **The phone.** Notifications are turned on per device, in the Notifications panel of the Approvals view. The browser's prompt appears only after you tap **Turn on notifications**, never when a page loads.
  - **iPhone and iPad:** notifications work only in the Cockpit added to the Home Screen. In Safari the panel says so. Open the public address in Safari, then Share, then Add to Home Screen. Open the Cockpit from its Home Screen icon and sign in there. Open Approvals, tap **Turn on notifications** and allow notifications.
  - **Android:** open the public address in the browser and sign in. Open Approvals, tap **Turn on notifications** and allow notifications. Nothing else is needed.
  - If you refused the prompt, the panel says "Notifications are blocked for this site in the browser's settings." Allow them again in the browser's or the phone's settings.
  - The Cockpit has no quiet hours. The phone's own focus or do-not-disturb settings decide whether a notification buzzes at night.
- **The session key now covers web push too.** The server key that signs every push is derived from the session key, so it has no file of its own: back up the session key and you have it. A new session key removes every device at the next start, and each person turns notifications on again ([tokens and secrets](#tokens-and-secrets)).
- **Devices on the server host.** `ops-cockpit web-push list` (`--json` for JSON) shows each device's id, its push service's host, when it was added, its state, the push service's last HTTP status and the last failure. It never shows the path of a push address or the browser's keys. `ops-cockpit web-push forget <id>` removes one device, and `ops-cockpit web-push forget --all` removes every one. Run them as the server's user with the same data directory; they may run while the server runs. Use `forget` for a lost phone. Use `forget --all` after you change the login secret, because a stolen session could have added its own device. A forgotten device gets no more notifications; its browser keeps its own subscription until it is turned off there. The server holds at most 10 devices.
- **Check that it works.** The panel says what the server knows of this device:
  - "Notifications are off on this device." Turn them on here.
  - "On. No notification has reached this device yet." The device is stored and nothing has been sent yet.
  - "The last notification to this device failed at 14:02: …" The reason follows in words: the push service could not be reached, refused it, did not accept this server's key, said it was too large, or asked the server to send less often.
  - "On. The push service accepted the last notification at 14:02. This device has not confirmed it yet." The push service took it, and the device has not said it arrived.
  - "On. The last notification arrived at 14:02." The device confirmed it.
  - "This server does not send notifications." The server runs without `--web-push`.

  A device gets one test notification when it is turned on, unless the server-wide limit below is reached. **Send a test** sends another one, "Cockpit: notifications work", at most once every 30 seconds per device and 10 a minute for the whole server. Other devices are listed below the panel, each with its state and **Remove**. If the log warns that an interface network of this server is very wide, every push to an address in that network is refused.

## Running it as a service

**Not tested**, except the PowerShell background start below. The server needs no root rights and no capabilities except binding its port. It stops cleanly on `SIGTERM` or `Ctrl+C` (open streams and waits end, then the database is closed).

**Linux, systemd.** A system unit with a dedicated user, the data directory under `/var/lib/ops-cockpit` and the secrets passed as credentials:

```ini
# /etc/systemd/system/ops-cockpit.service
[Unit]
Description=ops-cockpit
After=network-online.target
Wants=network-online.target

[Service]
User=ops-cockpit
ExecStart=/usr/local/bin/ops-cockpit serve --data-dir /var/lib/ops-cockpit \
  --listen 127.0.0.1:8740 --behind-tls-proxy --public-origin https://cockpit.example.com
LoadCredential=read-token:/etc/ops-cockpit/read-token
LoadCredential=login-secret:/etc/ops-cockpit/login-secret
Environment=OPS_COCKPIT_READ_TOKEN_FILE=%d/read-token
Environment=OPS_COCKPIT_LOGIN_SECRET_FILE=%d/login-secret
StateDirectory=ops-cockpit
StateDirectoryMode=0700
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
Restart=on-failure

[Install]
WantedBy=multi-user.target
```

Create the user with `useradd --system --no-create-home ops-cockpit`, put the secrets in `/etc/ops-cockpit` (owned by root, `0600`), then `systemctl enable --now ops-cockpit`. Run the operator commands as that user: `sudo -u ops-cockpit ops-cockpit token issue --machine-id <id> --data-dir /var/lib/ops-cockpit`. For a single user's machine, the same unit without `User=` under `systemctl --user` works too.

**macOS.** A LaunchAgent (for your own user) or a LaunchDaemon with `UserName` (for a dedicated user), with `ProgramArguments` set to the serve line, `KeepAlive` true, and `StandardErrorPath` for the log.

**Windows.** The binary has no Windows service handler. Run it at log-on with Task Scheduler, or with a service wrapper under a dedicated account. To run it in the background from PowerShell (tested), give it its own working directory and two log files, and keep the process id:

```powershell
$p = Start-Process ops-cockpit -ArgumentList 'serve','--data-dir','data','--read-token-file','read-token','--login-secret-file','login-secret' `
  -WorkingDirectory ~\cockpit -WindowStyle Hidden -PassThru `
  -RedirectStandardOutput ~\cockpit\out.log -RedirectStandardError ~\cockpit\err.log
$p.Id
```

Stop it with `Stop-Process -Id <id>`. A forced stop leaves the database's `-wal` file behind; the next start uses it, losing nothing that was committed.

**The log** is one JSON line per request on standard error, plus start-up and error lines; it never holds a secret, a header or a body. A daemon's relay claims, sent every few seconds, are not logged at the default level when they change nothing; a daemon restart, two daemons with one machine id, and claims that hand out or fail work are.

## Tokens and secrets

- **The read token** is one shared secret that every machine holds (with opskit v0.4.0 or newer, a machine whose reads and writes go to the same address can go without it), so one leak means changing it everywhere: write a new file, restart the server, update each machine's secret store. It reads everything the server holds.
- **Machine tokens** are per machine: `ops-cockpit token issue --machine-id <id> --data-dir <dir>` on the server host, as the server's user, prints the token once; pipe it into the machine's secret store. `ops-cockpit token list` shows ids and last use, never a token; `ops-cockpit token revoke <token-id>` takes effect on the next request and ends that token's open event stream within about 25 s. Issue one per machine, and revoke a machine's token when you retire it or it misbehaves.
- **The shared machine token** (`--machine-token-file`) can act as any machine. Do not use it; issue per-machine tokens.
- **The admin token** (`--admin-token-file`) is the owner of every room for every owner action except daemon starts, and messages sent with it look like yours. No machine needs it. If you use it at all, keep it off every computer where agents run; use the signed-in browser instead.
- **The login secret** opens a browser session that can do everything the owner can. Changing or removing it and restarting signs everyone out; the server keeps only a keyed fingerprint of it. Changing the session key ends every session and changes the code of every open room invite.
- **The session key** also derives the web push server key. With `--web-push` on, a new session key removes every device at the next start, and each person turns notifications on again ([web push](#web-push---web-push)).
- The token commands in detail, and the recovery when the pepper is lost, are in [reference.md](reference.md#machine-tokens).

## Backup and restore

```sh
ops-cockpit backup <file> --data-dir <dir>     # while the server runs; same OS user and data directory as the server
```

Tested in the test suite: a backup taken while the server writes, and restores into a fresh directory with and without the keys.

- **Online and consistent.** The command copies the database with SQLite's `VACUUM INTO` on its own read-only connection: one snapshot as of one commit, while the server keeps serving and writing. The write-ahead log cannot be trimmed while the copy runs, so the `-wal` file grows by what the server writes in that time and keeps that size until the server's clean shutdown. The command never creates a database: a data directory with none fails with a message that names `--data-dir`.
- **The file** is a complete SQLite database at the source's schema version, checked with `PRAGMA integrity_check` before it is put in place. It is written under a temporary name in the target directory and linked to `<file>` at the end, so a failed backup leaves nothing that looks valid (a killed one can leave `.<file>.partial-*`; delete it). `<file>` is never overwritten; its directory must exist; it may not be in the data directory; on Windows it may not be a network path; and a file system that cannot hard-link is refused. On Unix the file is `0600`; on Windows choose a directory only the server's account can read.
- **Treat the file as sensitive.** It holds every bus message, memory entry, room transcript and node inventory in plain text, and the token hashes (useless without the pepper).
- **The keys are not in the backup.** The command prints, on standard error, the paths of `token-pepper` and `session-key` in the data directory, and never copies them. Keep them with the backup but apart from it, readable by you only; if you supply them from elsewhere, keep those values. Without the pepper a restored database cannot verify any machine token and `serve` refuses to start until you revoke every token (`ops-cockpit token revoke --all`) and issue new ones. Without the session key a new one is generated: everyone signs in again and open room invites need making again. With `--web-push` on, every device is also removed and each person turns notifications on again.
- **Restore:** stop the server; in the data directory remove `ops-cockpit.db` **and any `ops-cockpit.db-wal` and `ops-cockpit.db-shm`** (a leftover beside the restored file makes the server refuse it); copy the backup to `ops-cockpit.db`; put `token-pepper` and `session-key` back (or supply them as before); start the server. Tokens issued and rows pushed after the backup are gone: machines push again; reissue those tokens.
- **Fallback:** stop the server, copy the whole data directory, start it. Never copy the files while the server runs: committed rows may still be only in the `-wal`.
- How often, and where the copies go, is up to you.

## Retention

By default the server keeps everything forever, and an upgrade deletes nothing. Retention starts only when you give a kind of data an age, in whole days, with the same flag-or-variable pattern as every other setting:

| Flag | Variable | Removes |
|---|---|---|
| `--retain-bus-days N` | `OPS_COCKPIT_RETAIN_BUS_DAYS` | a finished (`done` or `failed`) bus message, N days after it finished |
| `--retain-memory-days N` | `OPS_COCKPIT_RETAIN_MEMORY_DAYS` | a memory entry, N days after the server last stored a change to it |
| `--retain-rooms-days N` | `OPS_COCKPIT_RETAIN_ROOMS_DAYS` | a closed room with everything in it (transcript, asks, pins, reactions, turns, members, invites), N days after it closed |

`0` (the default) keeps that kind forever. Any other age is at least 7 days and at most 3650; a shorter one is refused at start-up. Seven days is seven times the longest time window in the wire contract (24 hours: a bus lease, an invite, a request, a silent seat), so a machine that is away for a week loses nothing it has not seen.

**Rooms retention departs from the contract.** The wire contract says a closed room keeps its transcript and latest brief. With `--retain-rooms-days` set, a closed room and its transcript are removed after the age: the room then reads as unknown (`404`) and is gone from the list of closed rooms.

**What is never removed**, whatever its age: an unread or in-progress bus message; an open or paused room; a closed room in which something still waits (a queued or running turn, an open ask, a failed turn not yet dismissed, a pending or open invite: dismiss them in the room to let it go); seats, tokens, node inventories and room requests. Ages are the server's own times, never a date a machine sent.

**What a machine sees afterwards.** Memory is kept on each machine first, so a removed entry is still on the machine that wrote it; if that machine edits the entry, its next push stores it again as a new entry with a fresh age. A removed bus message sent again (only an outbox that never saw the server's answer does that) is stored once more as unread. A seat's read of a removed room is `404`. An open page in the web app shows removed rows until it reloads them.

**Look first, back up, then turn it on:**

```sh
ops-cockpit backup ~/cockpit-before-retention.db --data-dir <dir>                  # a copy to go back to
ops-cockpit prune --dry-run --data-dir <dir> --retain-bus-days 90 --retain-rooms-days 180
ops-cockpit prune --yes --data-dir <dir> --retain-bus-days 90 --retain-rooms-days 180   # only if you want a pass now
```

The dry run removes nothing. Per kind it prints how many rows would go (for rooms: rooms, and the rows inside them), the bytes of text in them, the oldest and newest date among them, and what is older than the age but kept because it is still live. It also prints the ages the running server recorded when it last started and what its last pass removed. `ops-cockpit prune` with neither flag prints the same, then says that nothing was removed; only `ops-cockpit prune --yes` runs one pass by hand. It takes the same flags and variables as `serve`, so a service's environment file gives both the same ages; it may run while the server runs (same OS user, same data directory).

**After an import of old data**, run the dry run before you turn retention on or restart a server that has it on. Ages come only from the server's own columns (when a message finished, when an entry last changed, when a room closed): rows imported with their original dates in those columns are all older than the age at once, and the first pass removes them.

**The running server** makes a pass 5 minutes after it starts and then every hour, in batches of at most 200 rows. Each batch is one short write transaction that waits its turn with the requests, so the server never holds the write lock for long. A crash or a stop in the middle rolls back the open batch only; the next pass goes on. Each pass writes one log line with the counts per kind (`"msg":"retention pass"`), and the start-up line says `retention` per kind (`bus=90d memory=off rooms=180d`). The kinds run one after the other and each on its own: a kind that fails logs an error, the others still run, and the next pass tries it again; `ops-cockpit prune --dry-run` shows, per kind, a pass that did not finish and why. The web app does not show retention yet: the wire contract has no field for it.

**The clock.** Ages are counted on the host's clock: keep time sync on. A pass removes nothing when the clock is behind a pass already recorded, or behind a time the server already stored (the clock ran back); the log line and `ops-cockpit prune` say why, and the next pass checks again. While the server runs, it counts each pass's time from its start on the monotonic clock, so the clock stepping forward then moves nothing. Two things no check catches: a server that starts with its clock far ahead removes, at its first pass, everything older than the age by that clock; and rows stored while the clock was behind carry that early time, so once the clock is right they can be past the age at once.

**Space.** SQLite reuses the space of removed rows for new ones; the database file does not get smaller. To shrink it, stop the server, write a backup (`ops-cockpit backup` writes a compact copy) and restore it as described above.

## Upgrades

Back up, stop the server, replace the binary, start it. Migrations run at start-up and are forward-only. An older binary refuses a database newer than it knows and says so, so going back means restoring the backup taken before the upgrade. A server and a machine's `opskit` agree through the contract version in `GET /v1/meta`; a minor version adds things and removes nothing. Upgrade the server first when a new `opskit` needs a newer contract. **Tested:** migrating a database written by an older version, and the refusal of a newer one (both in the test suite).

## Resource use

Measured on a Windows workstation, idle after use by one machine: the server's working set about 19 MiB, private memory about 53 MiB, 15 threads; the data directory about 370 KiB (database 124 KiB, `-wal` 213 KiB, `-shm` 32 KiB, two 44-byte keys). The machine's `opskit daemon run` was about 26 MiB.

Unless you set retention (above), nothing is deleted on its own: bus messages, memory entries and room transcripts accumulate. Memory measured about 19 MiB per 10,000 entries, including its search index. Watch the disk.

## Limits and advice

[SECURITY.md](../SECURITY.md) is the full trust model. In short:

- One operator, their own machines. Every machine with the read token can read everything: all rooms, the bus, memory and the board.
- Use per-machine tokens, never the shared machine token, and keep the admin token off every computer where agents run.
- The machine is the boundary. Agent sessions on one machine are not separated from each other: any of them can act as any seat of that machine and as that machine on the bus.
- On the bus, any machine can claim a message and complete one that nobody claimed. A live claim can be completed or released only by the machine that made it, and a finished message released only by the machine that finished it; a claim whose lease has passed can be released by anyone. `from_agent` and `from_project` are the sender's own words; only the stamped machine is checked.
- There is no write quota per machine, and nothing is deleted unless you set retention. A machine that misbehaves can fill the disk: watch it, and revoke that machine's token.
- Plain HTTP only on loopback or behind a TLS front. Behind a front, set `--behind-tls-proxy` and make the front append `X-Forwarded-For`.
- On Windows, keep the data directory under the server account's user profile.

## Removal

Stop and remove the service; revoke every token (`ops-cockpit token revoke --all`); delete the data directory, the secret files and any backups. On each machine remove `cockpit_url`, the `cockpit:` block and the two references from the kit's config, and the tokens from its secret store.

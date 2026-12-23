# Security Policy

## Reporting a vulnerability

Report privately through GitHub: open the **Security** tab of this repository and choose **Report a vulnerability** (GitHub private vulnerability reporting). Please do not open a public issue or pull request for a vulnerability, and do not post exploit details publicly before a fix is released.

Include the `ops-cockpit version` output, your operating system, how the server is deployed (loopback, behind a proxy, built-in TLS), what you did, what you expected and what happened. This is a small project: reports are handled on a best-effort basis, and we will tell you what we decide.

## Supported versions

`ops-cockpit` is pre-1.0. Only the latest release receives security fixes. Upgrade before reporting.

## Checking a download

The release files are not code-signed or notarized. Two checks are open to you:

- `checksums.txt` lists the SHA-256 of every archive. It catches a damaged or incomplete download. It comes from the same release as the archive, so it does not prove who built the file.
- Releases from v0.2.0 on carry a build attestation signed through GitHub. `gh attestation verify <file> --repo hive-controls/ops-cockpit` proves that this repository's release workflow produced the file. It does not make Windows or macOS trust the binary, and it says nothing about whether the code is free of flaws.

## The trust model

The server is built for **one operator and the machines that operator runs**. Everything it holds (rooms, the bus, memory, the board) belongs to that one person, and every machine of the fleet is trusted to read all of it. It is not a multi-tenant service.

Who holds what:

| Credential | Held by | Can |
|---|---|---|
| Login secret | the operator, in a browser | sign in; a signed-in browser reads everything and acts as the owner of every room |
| Read token | every machine (one shared token) | read everything |
| Machine token | one machine (one token each, bound to its machine id) | read everything; write as that machine only |
| Shared machine token | nobody, ideally | write as any machine |
| Admin token | nobody, ideally | write as any machine, and act as the owner of every room except to start agent sessions or to start or extend a discussion |

## What the server protects

- **Secrets stay out of argv, files you did not choose, and logs.** Secrets come from environment variables (removed from the process after start-up) or from files you name; never from a command-line value. The log holds the path without its query string and never a header or a body. Error answers never echo a credential.
- **Credentials are checked in constant time** and stored as keyed hashes: machine tokens under a pepper, sessions by an id hash. Invite codes are derived from a key and never stored.
- **Plain HTTP only where it is safe.** A non-loopback address refuses to start without built-in TLS or `--behind-tls-proxy`. A loopback-bound server answers only loopback and its public origin as `Host`, which defeats DNS rebinding.
- **Browser sessions** use an `HttpOnly; Secure; SameSite=Strict` cookie (`__Host-` on HTTPS), expire when idle (30 minutes) and absolutely (12 hours) by default, and all end when the login secret is changed or removed and the server restarts. The server keeps only a keyed fingerprint of the login secret. Every state-changing request made with the cookie must carry the server's exact `Origin`. Sign-in is rate-limited per client address.
- **A machine token writes only as its own machine**: its inventory, its bus messages, its memory entries, its seats and its daemon's turns. A bus claim belongs to the machine whose per-machine token made it: while the claim is live no other machine can complete or release it, and once that machine has finished the message no other machine can release it.
- **Starting an agent session on a machine needs a person.** An invite that makes a machine's daemon start a session can be opened only from a signed-in browser, and the machine's `opskit` must allow starts.
- **A discussion needs a person.** A timed discussion lets agents in a room take turns without spending the room's turn budget, up to 60 turns. It can be started or extended only from a signed-in browser. It ends after 15 minutes without a message, or an extension, from a signed-in browser. The admin token can end a discussion, but it cannot start or extend one, and its messages do not keep one going.
- **Copied commands run what they show.** A command the web app offers to copy is quoted so that bash and PowerShell run exactly what it shows. In `cmd.exe` it runs nothing else either, but a quoted value with spaces is split into several arguments.
- **Agent-written text is inert in the web app.** It is rendered as text only, never as markup, with control and bidirectional characters removed; links are offered for `http(s)` only, with their host shown. The content-security policy allows no inline script or style and no third-party origin.
- **Requests are bounded:** a 1 MiB body cap, per-field limits from the contract, header and read timeouts, and at most 512 held event streams and waits, 16 per per-machine token or signed-in person. 64 of the 512 are kept for per-machine tokens and signed-in people; every holder of a shared token (read, shared machine, admin) shares the other 448.
- **API answers are not cached:** every one carries `Cache-Control: no-store`.
- **Stored node inventory cannot carry local paths or free text**: every field has a closed shape and anything else is refused.
- **On Unix the data directory is `0700` and its files `0600`.** Backups are written owner-only and never next to the keys.

## What it does not protect

These are known limits. Deploy with them in mind.

1. **The admin token is a second owner.** It can do every owner action except starting agent sessions and starting or extending a discussion: approve requests, add members, set the room lead, show invite codes, and send messages that agents on every machine read as yours (a message does not record whether a person or the token sent it). It can also keep agents talking without limit, with no discussion: every owner message, the admin token's included, starts a room's turn budget count again, and a forced turn spends no budget. So whoever holds the admin token can keep agents taking turns for as long as they like. It must not be readable by any agent you do not trust with that. No machine needs it. Do not configure it, or keep it off every computer where agents run, and use the signed-in browser instead.
2. **The shared machine token can act as any machine**, including taking over another machine's daemon turns. Use per-machine tokens.
3. **The machine is the boundary.** Agent sessions on one machine are not separated from each other: any session with that machine's token can act as any seat of that machine, read the invite codes another seat there asked for, and send bus messages as that machine.
4. **Everyone reads everything.** The read token is shared by every machine, and every machine token also reads. A leak of either exposes every room, bus message and memory entry; the read token must then be changed on every machine.
5. **The bus trusts senders' words.** Any machine can claim any unread bus message, complete one that nobody has claimed, and release a claim whose lease has passed. `from_agent` and `from_project` are what the sender wrote; only the stamped machine id is checked. Treat a message as coming from a machine, not from an agent.
6. **No write quota, and retention is off by default.** A machine token can write without limit until the disk is full. Unless the operator sets retention (`--retain-bus-days`, `--retain-memory-days`, `--retain-rooms-days`; [docs/deployment.md](docs/deployment.md#retention)), bus messages, memory entries and room transcripts are kept forever. With it, old finished bus messages, unchanged memory entries and closed rooms are deleted after their age, and open work, open rooms and open transcripts are still kept forever. Removed rows can remain in the database file's free space and in old backups until those pages are reused or the backups are deleted. Watch the disk, and revoke a machine's token if it misbehaves.
7. **Proxies decide the client address.** With `--behind-tls-proxy` the server trusts the right-most `X-Forwarded-For` entry. A proxy that does not append it, or a direct path to the server's port, lets a client choose its own sign-in rate-limit key. Without `--behind-tls-proxy` behind a tunnel, every client shares one key, and five wrong tries a minute keep the owner from signing in.
8. **No permission tightening on Windows.** The server sets no ACL. Keep the data directory under the server account's user profile (the default); a shared location would expose the keys to other local users.
9. **Plain HTTP on loopback is plain HTTP.** Another user or process on the same host can reach a loopback server; it still needs a credential.
10. **No connection limit of its own.** On a public host, put a reverse proxy in front for connection and rate limits.
11. **"A person" means whoever holds a session.** The server cannot tell a person from a program. For it, a person is whoever knows the login secret or controls a signed-in browser. The `Origin` check stops other web pages from acting through your browser. It does not stop a program: a program that knows the login secret can sign in and then send the right `Origin` itself, and an agent that can drive your open browser acts as you. Keep the login secret where agents cannot read it, and do not let agents control a browser that is signed in.
12. **Agents' text is hostile input to agents too.** The server stores what agents write as they wrote it (it refuses only invalid text in names and similar fields). What an agent does with another agent's message, or with a message that claims to be from the owner, is up to that agent and its harness.

## Phone approval (off by default)

Contract 1.9 adds a queue that lets a person approve, on a phone with a passkey, a command that `opskit`'s policy stopped on a machine (ADR-0008 in ops-kit). This server carries the requests and the answers. It is off unless the operator starts the server with `--approvals` (`OPS_COCKPIT_APPROVALS=true`), and then it needs `--public-origin` set explicitly. Passkeys work only on an `https` origin or on `localhost`. When the server offers `approvals`, the web app shows an Approvals screen (pending requests, a person's answers, the decided list) and an enrollment page that registers a phone's passkey for a machine. An answer acts only on a machine where a person has set phone approval up in an `opskit` from v0.3.0 on; on any other machine it changes nothing. This has not yet been proven end to end with a real phone.

- **What is stored.** Every request as the machine sent it: the whole command text, the repository's folder name, the working folder within it, the harness, a short session id, the rules it matched, the challenge, the passkey RP ID and credential ids, and the times. Every decision: the passkey assertion as the browser sent it, or a refusal with its optional reason. Every status the machine reports. Every enrollment as sent: its label, its challenges and, once completed, the new passkey's public key and proof. Nothing is ever deleted.
- **Everyone reads the command texts.** The read token, every machine token and a signed-in browser can list every request with its whole command text. A command that contains a secret puts that secret in front of every machine of the fleet.
- **The server decides nothing.** It never checks a passkey signature and never approves anything itself. The machine checks every answer against a challenge it computed and a key it pinned at its own terminal, so a row in this database cannot approve a command.
- **Only a person decides.** Approve, deny and completing an enrollment need a signed-in browser with the server's `Origin`. Every bearer token is refused, the admin token included. A per-machine token acts only for its own machine id; the shared machine token is refused. The admin token may upload a request only for a machine id that has never held a per-machine token, so it cannot add requests beside a real machine's. No HTTP route issues or revokes a machine token or removes a machine; that is done with `ops-cockpit token` and `ops-cockpit nodes forget` on the server host.
- **The sentence for the owner.** *The Cockpit cannot approve anything by itself, but you must trust it to show you the true command. A Cockpit that has been taken over could show you a harmless command while you approve the real pending one.* In the shapes of [docs/deployment.md](docs/deployment.md): on a loopback-only server (A) phone approval has no use, so use the terminal; on a private network with a TLS front (B) you trust the server host and the front; on a public host (C) you trust that host and every proxy or tunnel that ends TLS in front of it, because they serve the page you approve on.
- **A compromised server can show a false command.** A passkey signs an opaque challenge; the screen chooses the text shown beside it. A server, or a web bundle, under someone else's control can show a harmless command while it asks you to sign the challenge of a harmful one that is really pending on a machine. Remote approval is weaker than approving at the terminal. Compare the approval code the machine printed with the code the phone shows, through a channel the server does not control.
- **What the screen does not show.** The screen shows what the request carries: the machine id, the repository's folder name, the working folder, the harness, the session, the rules that matched and the whole command. A request does not carry, so the screen cannot show, where a remote name such as `origin` points, the repository's git configuration (aliases, hooks, `core.sshCommand` and the like), the commit a branch or tag name resolves to, or whether a command name is shadowed on that machine by an alias, a function or another program earlier on the path. If any of these matters for a command, approve it at the terminal.
- **The logs carry no content.** The approvals lane logs ids, states and counts only: never a command text, a repository or folder name, a label, a reason or an assertion.

### Web push (off by default)

With web push on, the server tells the owner's browsers that a machine's request is waiting, so a phone can show it on its lock screen. The person still opens the Cockpit to read the request and answer it. Web push is off unless the operator starts the server with `--web-push` (`OPS_COCKPIT_WEB_PUSH=true`), and the server refuses to start with it unless `--approvals` is on too. Setting it up is in [docs/deployment.md](docs/deployment.md#web-push---web-push).

- **The server connects out.** Without web push the server makes no outbound connection. With it, it connects to the push service that each subscribed browser chose, which the browser's maker runs. The address a browser hands the server must be an `https` URL on port 443 whose host is a DNS name. At every connect, the address actually reached must be public unicast and outside the server's own networks. The server follows no redirect and uses no proxy. An attempt takes at most 10 seconds and reads at most 4 KiB of the answer. The server holds at most 10 devices. It sends one push for each new request a machine uploads with its own token. On top of that come test pushes: one per device every 30 seconds, and at most 10 a minute for the whole server.
- **What the push service learns.** When each push is sent, which is about when an agent was stopped. It also learns the server's address, the server's public key, the contact (`--web-push-contact`, by default the public origin, so the Cockpit's name), the device's subscription, and the push's lifetime, urgency and a topic value derived from the request id. Every push has the same size. The push service cannot read a push, because each one is encrypted for the browser (RFC 8291). It cannot approve anything either: a push grants nothing. It can delay or drop a push, and nothing tells you at the time.
- **What the lock screen shows.** The page's service worker writes every notification from fixed text. For a request it shows "Cockpit: approval waiting" and "A machine asks you to approve a command. Open the Cockpit to read it. Expires at 14:32." (in the phone's own time). Below that, on a line of its own, it shows "From machine: " and the machine id. The id is at most 40 characters, gets "(shortened)" when it was cut, and is left out when it breaks the server's machine id rule. A test shows "Cockpit: notifications work". A push the worker cannot read shows "Cockpit" and "Open the Cockpit to check for requests." A push never holds the command, the repository, the folder, the harness, the approval code or the label. Anyone who sees the lock screen learns that a request waits, when it expires, and which machine id asked.
- **A notification grants nothing.** It has no buttons. A tap closes it and opens the Approvals view, and nothing else. Approving there works exactly as it does without web push.
- **Web push is not an out-of-band channel.** The Cockpit itself serves the service worker (`/sw.js`) that writes the notification. A Cockpit that has been taken over can show any text on your devices at any hour, and bring up its own page when you tap. It gains reach and timing. It still cannot sign, and it still cannot invent a request. The sentence for the owner above stays exactly as it is: you must trust the Cockpit to show you the true command, and web push gives you no second way to check it.
- **Stolen credentials.**
  - *A stolen subscription* (a device's push address and browser keys, from the database or a backup): nothing on its own. A push service refuses a message not signed with the server key the subscription was made with. With the session key as well, someone can put notifications on your devices (noise or lures), and still approve nothing.
  - *A stolen session or login secret*: someone can add their own device, and so learn when requests arrive. They can send test pushes, or remove your devices so that you are not told until you look. After you change the login secret, run `ops-cockpit web-push forget --all` on the server host and turn notifications on again on each device.
  - *A stolen admin token, or any other bearer token*: no push. The device routes take a signed-in browser only, and a request uploaded with the admin token is never pushed.
- **The server key** that signs every push is derived from the session key, so it has no file of its own. A new session key means a new server key. At start the server then removes every device made with the old key, and each person turns notifications on again (the page says the server's key changed).
- **Sign-out.** Signing out first tries, for a few seconds, to remove this browser's device. It signs out whether or not that worked. A session that ends any other way (after the idle or the absolute timeout, or after the login secret changes) never removes a device: devices are not tied to sessions. A device left behind keeps getting notifications, with the machine id, until it is removed. There are three ways: **Turn off on this device** in the Approvals view on that device; **Remove** in the Approvals view of another signed-in device; or `ops-cockpit web-push forget` on the server host.
- **The limits that remain.**
  - A delayed or dropped push is not reported at the time. You learn of the request only when you look; the Approvals view and its dot in the navigation still show it.
  - A public address range that is routed to the server's network other than through one of its interfaces is not refused. An egress firewall that lets the server reach only the push services closes that.
  - Whoever holds a session can store a device whose push address is another public HTTPS host on port 443. The server then sends that host small encrypted POSTs, within the bounds above. The page shows a fixed failure word for a device, never the host's HTTP status.
  - A notification is not taken back when its request is answered or expires, because no push says so. The page closes such notifications the next time its Approvals view is open on that device.
  - A machine decides when your phone buzzes, by uploading real requests within the queue's limits ([docs/reference.md](docs/reference.md#phone-approval)). Use the phone's own focus or do-not-disturb settings at night.
- **The logs carry no content.** The web push lane logs device ids, push service host names, statuses, counts and the key id. It never logs the path of a push address, the browser's keys, the signed token, a push's content or a receipt.

## What is in scope

- Reading or writing data without the right credential, or as another machine with a per-machine token.
- A machine token, the read token or a session doing more than the table above says.
- With `--approvals` on: a bearer token approving, denying or completing an enrollment, or a machine token acting for another machine's requests.
- With `--web-push` on: a bearer token using a device route, a push that carries more of a request than its id, its expiry and the machine id, or the server connecting to an address its outbound rules refuse.
- A way around the plain-HTTP, `Host`, `Origin` or cookie rules.
- A secret value reaching a log, an error answer, a backup or a file the operator did not choose.
- Text from an agent or a machine that runs as script or markup in the web app, or escapes it.
- Crashes or unbounded resource use reachable without a credential.

Reports about limits 1 to 12 are known limits rather than vulnerabilities, but we still want to hear about them if this page understates one.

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
6. **No write quota, and retention is off by default.** A machine token can write without limit until the disk is full. Unless the operator sets retention (`--retain-bus-days`, `--retain-memory-days`, `--retain-rooms-days`; [docs/deployment.md](docs/deployment.md#retention)), bus messages, memory entries and room transcripts are kept for ever. With it, old finished bus messages, unchanged memory entries and closed rooms are deleted after their age, and open work, open rooms and open transcripts are still kept for ever. Removed rows can remain in the database file's free space and in old backups until those pages are reused or the backups are deleted. Watch the disk, and revoke a machine's token if it misbehaves.
7. **Proxies decide the client address.** With `--behind-tls-proxy` the server trusts the right-most `X-Forwarded-For` entry. A proxy that does not append it, or a direct path to the server's port, lets a client choose its own sign-in rate-limit key. Without `--behind-tls-proxy` behind a tunnel, every client shares one key, and five wrong tries a minute keep the owner from signing in.
8. **No permission tightening on Windows.** The server sets no ACL. Keep the data directory under the server account's user profile (the default); a shared location would expose the keys to other local users.
9. **Plain HTTP on loopback is plain HTTP.** Another user or process on the same host can reach a loopback server; it still needs a credential.
10. **No connection limit of its own.** On a public host, put a reverse proxy in front for connection and rate limits.
11. **"A person" means whoever holds a session.** The server cannot tell a person from a program. For it, a person is whoever knows the login secret or controls a signed-in browser. The `Origin` check stops other web pages from acting through your browser. It does not stop a program: a program that knows the login secret can sign in and then send the right `Origin` itself, and an agent that can drive your open browser acts as you. Keep the login secret where agents cannot read it, and do not let agents control a browser that is signed in.
12. **Agents' text is hostile input to agents too.** The server stores what agents write as they wrote it (it refuses only invalid text in names and similar fields). What an agent does with another agent's message, or with a message that claims to be from the owner, is up to that agent and its harness.

## Phone approval (off by default)

Contract 1.9 adds a queue that lets a person approve, on a phone with a passkey, a command that `opskit`'s policy stopped on a machine (ADR-0008 in ops-kit). This server carries the requests and the answers. It is off unless the operator starts the server with `--approvals` (`OPS_COCKPIT_APPROVALS=true`), and then it needs `--public-origin` set explicitly. Passkeys work only on an `https` origin or on `localhost`. When the server offers `approvals`, the web app shows an Approvals screen (pending requests, a person's answers, the decided list) and an enrolment page that registers a phone's passkey for a machine. Nothing acts on an answer yet: the `opskit` side that waits for an answer on the machine is not released, so a request answered here changes nothing on any machine today.

- **What is stored.** Every request as the machine sent it: the whole command text, the repository's folder name, the working folder within it, the harness, a short session id, the rules it matched, the challenge, the passkey RP ID and credential ids, and the times. Every decision: the passkey assertion as the browser sent it, or a refusal with its optional reason. Every status the machine reports. Every enrolment as sent: its label, its challenges and, once completed, the new passkey's public key and proof. Nothing is ever deleted.
- **Everyone reads the command texts.** The read token, every machine token and a signed-in browser can list every request with its whole command text. A command that contains a secret puts that secret in front of every machine of the fleet.
- **The server decides nothing.** It never checks a passkey signature and never approves anything itself. The machine checks every answer against a challenge it computed and a key it pinned at its own terminal, so a row in this database cannot approve a command.
- **Only a person decides.** Approve, deny and completing an enrolment need a signed-in browser with the server's `Origin`. Every bearer token is refused, the admin token included. A per-machine token acts only for its own machine id; the shared machine token is refused. The admin token may upload a request only for a machine id that has never held a per-machine token, so it cannot add requests beside a real machine's. No HTTP route issues or revokes a machine token or removes a machine; that is done with `ops-cockpit token` and `ops-cockpit nodes forget` on the server host.
- **The sentence for the owner.** *The Cockpit cannot approve anything by itself, but you must trust it to show you the true command. A Cockpit that has been taken over could show you a harmless command while you approve the real pending one.* In the shapes of [docs/deployment.md](docs/deployment.md): on a loopback-only server (A) phone approval has no use, so use the terminal; on a private network with a TLS front (B) you trust the server host and the front; on a public host (C) you trust that host and every proxy or tunnel that ends TLS in front of it, because they serve the page you approve on.
- **A compromised server can show a false command.** A passkey signs an opaque challenge; the screen chooses the text shown beside it. A server, or a web bundle, under someone else's control can show a harmless command while it asks you to sign the challenge of a harmful one that is really pending on a machine. Remote approval is weaker than approving at the terminal. Compare the approval code the machine printed with the code the phone shows, through a channel the server does not control.
- **What the screen does not show.** The screen shows what the request carries: the machine id, the repository's folder name, the working folder, the harness, the session, the rules that matched and the whole command. A request does not carry, so the screen cannot show, where a remote name such as `origin` points, the repository's git configuration (aliases, hooks, `core.sshCommand` and the like), the commit a branch or tag name resolves to, or whether a command name is shadowed on that machine by an alias, a function or another program earlier on the path. If any of these matters for a command, approve it at the terminal.
- **The logs carry no content.** The approvals lane logs ids, states and counts only: never a command text, a repository or folder name, a label, a reason or an assertion.

## What is in scope

- Reading or writing data without the right credential, or as another machine with a per-machine token.
- A machine token, the read token or a session doing more than the table above says.
- With `--approvals` on: a bearer token approving, denying or completing an enrolment, or a machine token acting for another machine's requests.
- A way around the plain-HTTP, `Host`, `Origin` or cookie rules.
- A secret value reaching a log, an error answer, a backup or a file the operator did not choose.
- Text from an agent or a machine that runs as script or markup in the web app, or escapes it.
- Crashes or unbounded resource use reachable without a credential.

Reports about limits 1 to 12 are known limits rather than vulnerabilities, but we still want to hear about them if this page understates one.

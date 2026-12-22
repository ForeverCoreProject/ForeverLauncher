# Security Policy

## What the launcher does to a player's computer

The launcher is built for **one** server: its address and the public certificate of that server's CA are compiled
in. On a player's machine it:

- **Trusts the server's CA** in the system certificate store and, on Windows and Linux, **adds the server to the
  hosts file**, once, after asking for administrator rights (UAC on Windows, `pkexec` on Linux, the macOS password
  prompt). On macOS no hosts entry is written: the key patch module answers the game's lookups of the portal name
  with the server's address, inside the game only. Trusting a CA lets
  whoever holds its private key impersonate any TLS site to that machine, so `forever_root_ca.key` must never leave
  the server (see *Rules* in [`AGENTS.md`](AGENTS.md)).
- **Puts the server's public key into the running game client**, in memory; the game files are never changed. On
  macOS this means re-signing a copy of the game and loading `app/macos/keypatch.c` into it ([`docs/MACOS.md`](docs/MACOS.md)).
- **Updates itself only when the player clicks "Update now"**, and only to a build signed with the server operator's
  key (compiled in as `FOREVER_UPDATER_PUBKEY`) whose signature names the version offered, so an older or foreign build
  is refused. The check goes to the server's website; it never installs while the game runs.
- **Keeps a 30-day launcher token** from the bnetserver in its config folder (`session.json`), never the password.
- **Installs addons** only after checking the listed checksum, that every file stays inside the folders the list
  names, and never replaces or removes a symlinked addon folder. All of those checks are in Rust (`addons.rs`).
- **Bots tab (optional)**: starts Ollama listening on `127.0.0.1` only, downloads it from its official release with
  a checksum check when it is missing, and stops only an Ollama it started.

## What the website does

The website creates game accounts through the worldserver's SOAP interface (rate limited per IP), reads the auth
database, and serves the launcher's admin API (`docs/ADMIN_API.md`), which re-checks on every call that the account
holds a game account at security level 3.

## Supported versions

Only the latest release and `main` receive fixes. Each server publishes its own launcher build, so a fix reaches
players when that server rebuilds.

## Reporting a vulnerability

**Do not open a public issue.** Report it privately through GitHub:
[Security → Report a vulnerability](https://github.com/ForeverCoreProject/ForeverLauncher/security/advisories/new).

Include the affected version or commit, what an attacker can do, and the steps to reproduce. You should receive a
response within a week.

In scope, among others:

- an addon list, download or zip that makes the launcher write outside the addon folders, or skip a checksum
- anything that makes the launcher trust a certificate other than the compiled-in CA, or edit the hosts file for
  another name
- the admin API acting for an account below security level 3, or account creation bypassing its rate limit
- the launcher token or a password written somewhere readable by other users, or sent anywhere but the server
- Ollama reachable from another machine because of the launcher
- the launcher installing an update that the operator's key did not sign, or a version older than its own

Out of scope: a server operator's own CA key or passwords being leaked by that operator, and problems in the game
client or in ForeverCore itself (report those to [ForeverCore](https://github.com/Karrz1/ForeverCore)).

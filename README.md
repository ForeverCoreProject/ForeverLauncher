# ForeverLauncher

[![CI](https://github.com/ForeverCoreProject/ForeverLauncher/actions/workflows/ci.yml/badge.svg)](https://github.com/ForeverCoreProject/ForeverLauncher/actions/workflows/ci.yml)
[![CodeQL](https://github.com/ForeverCoreProject/ForeverLauncher/actions/workflows/codeql.yml/badge.svg)](https://github.com/ForeverCoreProject/ForeverLauncher/actions/workflows/codeql.yml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/ForeverCoreProject/ForeverLauncher/badge)](https://scorecard.dev/viewer/?uri=github.com/ForeverCoreProject/ForeverLauncher)

The players' side of a [ForeverCore](https://github.com/ForeverCoreProject/ForeverCore) server for **World of Warcraft
Forever** (client 1.60.1): an **account sign-up website** and a **launcher** for Windows, Linux and macOS.

The server itself (MySQL, worldserver, bnetserver) runs in Docker from ForeverCore's `docker` branch
([`docker/README.md`](https://github.com/ForeverCoreProject/ForeverCore/blob/docker/docker/README.md)), or on Kubernetes (AWS
EKS) from its `eks` branch. The website runs next to it; the launcher is built for it.

![In game](docs/screenshots/game.jpg)

| Launcher | Website |
|---|---|
| ![Launcher](docs/screenshots/launcher.jpg) | ![Website](docs/screenshots/website.jpg) |
| ![Patch notes](docs/screenshots/launcher-patchnotes.png) | ![Launcher login](docs/screenshots/launcher-login.png) |
| ![Launcher settings](docs/screenshots/launcher-settings.png) | ![Character selection](docs/screenshots/game-characters.jpg) |
| ![Addons](docs/screenshots/launcher-addons.png) | ![An addon's page and its Gallery](docs/screenshots/launcher-addon-gallery.jpg) |

## How it works

1. **The server** runs in Docker (ForeverCore): MySQL, `worldserver`, `bnetserver` (Battle.net login over TLS). The
   website from this repository runs beside it, on the same Docker network.
2. **Players create their account on the website** (open sign-up, rate limited per IP) and **name it**: the name
   becomes the account's BattleTag (`Name#1234`, the server adds the number), which the launcher and friends lists
   show. The website asks the worldserver to create and name it, exactly like the `bnetaccount create` and
   `bnetaccount set battletag` console commands.
3. **Players download the launcher** from the website, which offers the right file for their system. On first use
   the launcher prepares the PC: it trusts the server's certificate and, on Windows and Linux, adds the login
   server to the hosts file (on macOS the launcher points the game at it from inside the game, no hosts entry).
4. **They log in once in the launcher and click Play**. The launcher remembers them for 30 days, logs them into
   the game automatically and puts the server's key in the game client (in memory, the game files are not changed).

### One login, every realm

Like Battle.net, a server has **one central login**: one `bnetserver` and one auth database, and every realm's
worldserver registers in it (`auth.realmlist`), test realms included. The launcher logs in to that one login server
and keeps one session. Realms come in **groups**, like Classic's super realms: the realms of one group (its
`realmlist.Battlegroup`) are its rulesets, such as Normal, PvP and RP, and a test realm (the PTR) is a group of its own.
The login server tells the launcher which groups the account may enter; with several, the game picker above Play lists
each one (`WoW: <group>`; a group named PTR or LTR as `PTR (WoW: Forever)`, on top), and Play opens the game on the one
chosen. In the game, the ruleset screen shows that group's rulesets as cards, the game returns to the ruleset last
played, and the in-game ruleset switch stays inside the group: there is no realm choice in the game. Test realms are
hidden from players by the login server itself (`realmlist.allowedSecurityLevel`), so only administrators see them.
Every realm uses the one website. (Groups need ForeverCore 0.1.43-rc.6 or later; an older bnetserver lists each realm
on its own.)

### A launcher build is for one server setup

A launcher build works **only with the server setup it was built for**: its central login (address, port and
certificate are compiled in from the build variables below) and the realms registered in that login. It is not a
generic client for other servers. To run your own server, publish your own build (see **Publish the launcher for
your server**).

The launcher and the website are in English, French, Spanish and Portuguese (Latin America), following the system
or browser language.

**Requirements on the player side**: the World of Warcraft Forever client (1.60.1, installed with Battle.net) in a
build the server accepts (its `CLIENT_BUILD`).

**No Blizzard assets**: this repository contains no game client, game data, artwork or logo (only screenshots of the
game running on this server). The launcher's artwork is original SVG drawn for it (see **Artwork** below); the
website is styled in CSS. The game data the
server needs is extracted from your own client.

## Run the website

The ForeverCore server must be up first: the website creates accounts through the worldserver's SOAP and reads the
auth database, both only reachable on the server's `forever` Docker network.

```sh
cp .env.example .env    # the server's DB_PASSWORD, a SOAP_PASSWORD, PUBLIC_ADDRESS, CERTS_DIR
docker compose up -d
```

`CERTS_DIR` is the server's certificate folder (next to a ForeverCore checkout: `../ForeverCore/docker/certs`); only
the public `ca/forever_root_ca.crt` is read and offered to players. The website creates its SOAP admin account on
start, once the worldserver has finished its first database import.

It listens on `127.0.0.1:8088`. To publish it on a domain with HTTPS (open ports 80 and 443):

- **Traefik**: set `SITE_DOMAIN` in `.env` (and the Traefik network/entrypoint/resolver names if yours differ), then
  ```sh
  docker compose -f docker-compose.yml -f docker-compose.traefik.yml up -d
  ```
- **Dokploy**: a second *Compose* application next to the server's, path `docker-compose.yml`, same variables as
  `.env`, then *Domains*: service **web**, port **8000**, your domain, HTTPS with Let's Encrypt.
- **Kubernetes (AWS EKS)**: [k8s/README.md](k8s/README.md).

## The Addons tab

The launcher's **Addons** tab lists, installs, updates and removes addons for WoW Forever: **My Addons** (what is
installed), **Discover** (cards, featured first) and **Browse** (a sortable table), each with an addon page
(Overview, Changelog, Versions). The website builds the list from up to five sources, served together at
`/api/addons`:

| Source | What it is | Set up with |
|---|---|---|
| **The server's own addons** | Addons public sites won't host (GM tools, the Passport exporter, Forever Binds) | Their zips and `catalog.json` in `ADDONS_DIR` (default `/addons`): `forever-web addons /path/to/addons` (or `go run ./web/cmd/forever-web addons /path/to/addons`) reads each zip's TOC, records its SHA-256 and writes the catalog; an optional `meta.json` adds a description, changelog, tags, icon or `featured` per addon |
| **Community (GitHub)** | Addons from their authors' GitHub releases | `sources.json` in `ADDONS_DIR`, e.g. `[{"repo": "funkydude/BugSack", "tags": ["Debug"]}]`; `"asset": "<prefix>"` picks one zip of a release that carries several addons, so one repository can list each as its own entry; `"tag": "v1.2.3"` pins the entry to that release instead of the latest (the launcher's own check of installed addons, below, still follows the latest). The website reads each release's `release.json` (the BigWigs packager's) for the WoW Forever zip and checks it against GitHub's published SHA-256 Once installed, an addon is also checked by the launcher itself against its repository's latest release (GitHub's published SHA-256, cached ten minutes), so a new release shows at once rather than at the website's next sync |
| **Addon index** | Every GitHub repository whose release carries a WoW Forever addon, found without anyone listing it: the `wow-forever-addon` topic, Lua repositories with the `wow-forever` topic, and TOCs listing interface 16001 (GitHub code search), plus the curated `addon-index/sources.json` (`"skip": true` leaves a repository out). Each goes through the Community checks below; the ones left out are listed under `"skipped"` with why. A discovered addon's categories come from its repository's GitHub topics (`unit-frames`, `bags`, `quests`…, mapped to WowUp Hub's category names); a curated entry's `"tags"` win | `ADDONS_INDEX_URL=https://forevercoreproject.github.io/ForeverLauncher/addons-index.json` (off without it), read hourly. The index is built every six hours by `.github/workflows/addon-index.yml` (`forever-web index -code -sources addon-index/sources.json OUT`) and published on this repository's GitHub Pages. An author gets listed by tagging their repository `wow-forever-addon` and attaching a zip for WoW Forever to a release |
| **WowUp Hub** | The index behind the WowUp addon manager, which has a WoW Forever list | On by default (`WOWUP_HUB=0` turns it off). Synced by the website every six hours, never by players' launchers; each zip's SHA-256 is computed by the website since the hub gives none |
| **CurseForge** | CurseForge's WoW Forever addons | `CURSEFORGE_API_KEY` (an approved key from console.curseforge.com). The key stays on the website, which also proxies the downloads; without it CurseForge stays off |

Each addon page has a **Gallery** when there is something to preview: CurseForge's screenshots, the images in the
author's README (GitHub and WowUp Hub addons; badges and buttons are left out), or the server's own list, a
`"screenshots"` entry in `meta.json` (image files beside the zips, or https URLs) or in a `sources.json` item. The first
three show at the top of Overview; a click opens them full size.

Every install is checked by the launcher: the download must match the listed SHA-256 (CurseForge: SHA-1), every
file in the zip must sit inside the folders the list names, the new copy replaces the old one only once it has
unpacked completely, and an addon folder that is a symlink (a developer's linked checkout) is never replaced or
removed. Community addons download straight from GitHub, so nothing is re-hosted.

Settings also has **Hide the launcher while playing**: the window hides when the game starts and comes back when it
closes.

## Publish the launcher for your server

The launcher is a [Tauri](https://tauri.app) app in `app/` (Rust + HTML/CSS/JS). It holds your server's address
and certificate, so each server publishes its own build. GitHub does it for you, no code to edit:

1. Put this repository on your GitHub account (fork it, or push it to a new repository) and make sure its
   **Actions** are enabled (GitHub turns them off on forks).
2. In that repository, **Settings > Secrets and variables > Actions > Variables**, add these repository variables:

   | Variable | Value |
   |---|---|
   | `FOREVER_CA_CERT` | the whole text of the server's `certs/ca/forever_root_ca.crt` (the public certificate, **never** the `.key`) |
   | `FOREVER_SERVER_ADDRESS` | public IP or DNS name of your login server, the bnetserver (`PUBLIC_ADDRESS` in `.env`) |
   | `FOREVER_WEBSITE` | optional, `https://...` of your website (sign-up link and news in the launcher) |
   | `FOREVER_SERVER_NAME` | optional, the server's name shown in the launcher (default `Forever`) |
   | `FOREVER_PROFILE` | optional, for a local test build only: its settings and login go in a folder of their own, so it runs beside the installed launcher |

3. **Actions > Launcher > Run workflow**, type a version (e.g. `1.0.0`) and run. About 15 minutes later the
   release **v1.0.0** holds the Windows installer (and a portable `.exe`), the Linux AppImage and the macOS dmg. (Without a version, the
   builds are only kept on the run page. This repository itself releases through release-please; see
   `CONTRIBUTING.md`.)
4. Point your website at it: `LAUNCHER_REPO=<owner>/<repo>` in `.env` (plus `GITHUB_TOKEN` if that repository is private).
   The website then offers each visitor the right file. Other options in `.env.example`; `LAUNCHER_TAG=v1.5.0` pins
   the release offered (downloads, self-update and the launcher's patch notes) instead of following the latest.

**Installing for a test realm**: with several realms, the first plays from the game Battle.net installed, and the others show
**Install** first. The launcher then makes a second game folder beside it (`_forever_ltr_`) from the player's own install, with its own
addons and settings; the 50 GB of game data are shared. Or, unticked, the realm plays from the first one's folder. When
Battle.net updates the game, the launcher updates the copy. It never downloads the game: that stays Battle.net's.

Players have no server to set: the build names the one login server, and that server lists the realms at login. If its
address ever changes, publish a new launcher.

**Patch notes**: the launcher's Patch Notes tab (and the featured patch on its home page) shows the GitHub release
notes of your server core and of the launcher, newest first. Set `PATCH_NOTES_REPO=<owner>/<repo>` (the core's
repository) in `.env`; the launcher's own notes come from `LAUNCHER_REPO`. Write each release's notes in Markdown on
GitHub: headings, lists, bold, code and links are drawn; version numbers are highlighted. The website asks GitHub at
most every 10 minutes (`/api/patchnotes`). The server's notes follow the realm chosen in the launcher: a test realm
(PTR, LTR) shows only the core's prereleases (its release candidates), live only its final releases.

**News**: the News cards on the website and on the launcher's home page (`/api/news`) come from `launcher_news.json`
in `NEWS_DIR` (beside the Breaking News files; in EKS the `forever-breaking-news` ConfigMap, `k8s/README.md`), read
on every request. It is a list of posts, newest first: `[{"tag": "Server", "title": "Raids open", "body": "...",
"url": "https://...", "image": "/static/...", "date": "2026-12-13", "locales": {"fr": {"title": "..."}}}]`; only
`title` is required, `locales` overrides any field per language (fr, en, es, pt). Without the file (or with one that
holds no post) both show their built-in cards (`web/internal/launchernews`).

**Artwork**: the launcher's backdrops, crest and home-page tiles are original SVGs in `app/ui/art/`, drawn by
`app/art` (`go run ./app/art` rewrites them). Replace them with your own images if you have
the rights to them; never with game artwork.

**Building by hand**: set the same variables in your shell (or copy the certificate to
`app/src-tauri/resources/forever_root_ca.crt`), then `cd app && npx @tauri-apps/cli@2 build`
(Linux needs `libwebkit2gtk-4.1-dev`).

The macOS launcher works differently because of Apple's protections: [docs/MACOS.md](docs/MACOS.md). It is not
signed by Apple, so players run `xattr -cr "/Applications/Forever Launcher.app"` once.

## Launcher updates

The launcher checks your website for a newer version at start and every six hours. When there is one it shows
**Launcher x.y.z is available — Update now**; one click downloads it, checks its signature, installs it and restarts
the launcher (not while the game runs). Nothing is installed without the player's click.

![A new launcher is available](docs/screenshots/launcher-update.jpg)

Updates are signed with **your** key, so a launcher only ever installs what you published:

1. Make a key pair once: `npx @tauri-apps/cli@2 signer generate -w forever-updater.key`. Keep the private key safe
   and out of the repository: if it leaks, anyone can sign "updates"; if you lose it, players reinstall by hand.
2. In the launcher's repository: the variable `FOREVER_UPDATER_PUBKEY` (the text of `forever-updater.key.pub`) and the
   secret `TAURI_SIGNING_PRIVATE_KEY` (the text of `forever-updater.key`, plus `TAURI_SIGNING_PRIVATE_KEY_PASSWORD` if
   you gave it one).
3. Publish releases as before. Each release then also carries the signature files and `latest.json`.

The website answers the launchers from that `latest.json` (`LAUNCHER_REPO`, or `DOWNLOADS_DIR`, or
`LAUNCHER_UPDATE_URL` when the files are on a CDN; see `.env.example`). Players who installed a launcher built before
the key was set update once by hand; every build after that updates itself.

## Bot chat (Bots tab)

With a server running the PlayerbotV2 bots and their bot bridge, the **Bots** tab (server administrators only, see
below) manages the language model the bridge talks to. The bridge asks an OpenAI-compatible server for the model in
`BOT_BRIDGE_MODEL`. The tab has two modes; it opens on **Server** when the website runs in the cluster, else on
**This Mac / This PC**, and remembers the one picked.

**Server** manages the model in the server's cluster, through the website's admin API (`/api/admin/bots/...`, see
[docs/ADMIN_API.md](docs/ADMIN_API.md)): the `bot-chat` Deployment (Ollama) and, when there is one, `llama-gpu`
(llama.cpp serving the active model on the GPU). It lists, downloads and deletes models, turns Ollama on and off,
and picks the model the bots use. It suggests `llama3.2:3b` and warns before a model over 4 GB, which answers too
slowly on the server's CPU.

**This Mac / This PC** runs the model on the admin's own computer with [Ollama](https://ollama.com), for a server
on that same computer: the tab points the model name **`forevercore-bots`** at the chosen model, on
`127.0.0.1:11434`.

- **Tiers** (a tested list): No graphics card `llama3.2:1b`, Low (card 4 GB+) `lfm3:1.7b`, Medium (8 GB+)
  `llama3.1:8b`, High (16 GB+) `gemma4:12b`, plus a few other models. The tab suggests one from the graphics memory
  (Apple Silicon: the share of the unified memory macOS lets the GPU use; Windows: the driver's 64-bit
  `HardwareInformation.qwMemorySize`; Linux: `nvidia-smi`). Any tier can be picked by hand.
- **Check and turn on**: uses an Ollama already listening on `127.0.0.1:11434`, else starts one (`ollama` on PATH,
  Ollama.app, a copy WoW Forever Launcher downloaded, or the official release downloaded into the launcher's data
  folder, checksum verified). It listens on **127.0.0.1 only** and stops when the launcher quits (it starts again at the next launch). Then it
  downloads the model if missing, points `forevercore-bots` at it and loads it once. The choice is remembered and
  Ollama is started again at the next launch.
- **Turn off** removes the `forevercore-bots` name (the bots go back to their usual lines) and stops the Ollama the
  launcher started, never one it did not start. **Remove models** deletes only the models the tab downloaded.
- Models are in Ollama's usual folder (`~/.ollama/models`), so models already downloaded are reused.

## Admin tools (Bots and Server tabs)

The **Bots** and **Server** tabs are shown only to server administrators: an account with a game account at security
level 3, as the bnetserver's launcher login reports it (`security` per game account; an older server that does not
send it shows no admin tools). The launcher asks again at every start and every launch of the game.

The **Server** tab talks to the website's admin API (`<FOREVER_WEBSITE>/api/admin/...`) with the launcher's login
token, and the website checks the account's level again: the realm and the worldserver/bnetserver status (refreshed
every 10 seconds), Start / Stop / Restart for the whole server or one component (asks before stopping, and names
the players online before going ahead anyway), Create account (with its security level) and a Console. Without a
configured website the tab says so; when the website does not run the server (no orchestrator, as under Docker
Compose), start, stop and restart are off.

**Settings** in the same tab edits the server settings the website exposes (`GET`/`PUT /api/admin/settings`): bots,
rates and realm, each with a **Default** button that goes back to the server's default. Save sends only the changed
fields; a value the website refuses is shown next to its field, and after a save the tab names the components to
restart and offers **Restart now** for exactly those. Without an orchestrator the settings are read-only.

## Good to know

- **Using an AI assistant**: [AGENTS.md](AGENTS.md) explains the project and the steps to it.
- **Update the website**: `docker compose build && docker compose up -d`.
- **Tests**: the website's with `go test -race ./...` (from the repository's root); the launcher's
  with `cd app/src-tauri && cargo test --lib`.

## Contributing

Issues and pull requests are welcome: read [CONTRIBUTING.md](CONTRIBUTING.md) first (no Blizzard files, no secrets,
four languages in sync, a signed [CLA](CLA.md)). Security problems go through [SECURITY.md](SECURITY.md), which also
explains exactly what the launcher changes on a player's computer. Problems with the game itself belong to
upstream [ForeverCore](https://github.com/Karrz1/ForeverCore); this server's Docker and EKS packaging is the
[ForeverCoreProject/ForeverCore](https://github.com/ForeverCoreProject/ForeverCore) fork.

## License

GNU GPL v2.0 or later, like TrinityCore. See [LICENSE](LICENSE) and [NOTICE](NOTICE): the project began as
jibay442's "Forever 1.0.0".

Not affiliated with or endorsed by Blizzard Entertainment. World of Warcraft is a trademark of Blizzard
Entertainment, Inc. You need your own access to the game.

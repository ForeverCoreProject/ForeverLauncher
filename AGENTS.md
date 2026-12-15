# Instructions for AI coding assistants

This repository, **ForeverLauncher**, is the players' side of a [ForeverCore](https://github.com/blairham/ForeverCore) server for
**World of Warcraft Forever** (client 1.60.1): the account sign-up website and the launcher. The server itself
(MySQL, worldserver, bnetserver) is ForeverCore's `docker` branch (Docker, in its `docker/` folder) or its `eks` branch
(Kubernetes on AWS EKS). Read `README.md` first; this file adds what an assistant needs to help someone set it up.

## Layout

| Path | What it is |
|---|---|
| `web/` | Website (FastAPI + Jinja): account sign-up through worldserver SOAP, status, launcher downloads, 4 languages (`web/app/i18n.py`). `admin.py` + `settings.py`: the launcher's admin API (`docs/ADMIN_API.md`). The Addons tab's sources, merged at `/api/addons`: `addons.py` (the server's own catalog in `ADDONS_DIR`), `community.py` (authors' GitHub releases from `sources.json`), `wowup.py` (WowUp Hub's WoW Forever list), `curseforge.py` (off until `CURSEFORGE_API_KEY`); `gallery.py` gives each entry its `screenshots` (README images, CurseForge's, meta.json/sources.json lists). `breakingnews.py`: the game's Breaking News box at `/service/…`, from `NEWS_DIR` (in EKS the optional ConfigMap `forever-breaking-news`, `k8s/README.md`); `launchernews.py`: the website's and the launcher's News cards (`/api/news`) from `launcher_news.json` in the same folder, the built-in `news1`… texts without it. `LAUNCHER_TAG` pins the launcher release offered (`updates.release_url`); a `sources.json` entry's `"tag"` pins that addon. `games.py`: the games this server offers at `/api/games`, from the JSON list in `GAMES_FILE` (default `/games/games.json`; no file: WoW Forever alone). Tests: `cd web && docker build --target test .` (pytest, inside the image). |
| `docker-compose.yml` | The website, joining the server's external `forever` network. `docker-compose.traefik.yml` publishes it through Traefik. |
| `k8s/` | The website in the server's EKS cluster: a kustomization (`rbac.yaml`, `web.yaml`, `ingress.yaml`) that a deployment's own, out-of-repo kustomization builds on (`k8s/README.md`). |
| `app/` | Launcher (Tauri 2: Rust in `app/src-tauri/src`, UI in `app/ui`), 4 languages (`i18n.rs`, `ui/i18n.js`). `bots.rs` is the Bots tab's This Mac / This PC mode: a local Ollama on 127.0.0.1:11434 serving the `forevercore-bots` model alias to the server's bot bridge. `admin.rs` is the Server tab (the website's `/api/admin/*`, server settings included) and the Bots tab's Server mode (`/api/admin/bots/*`: the cluster's Ollama and its models). Both tabs are shown only to server admins (a game account at security 3 in the bnetserver's launcher login). `addons.rs` + `ui/addons.js` are the Addons tab, for every player (`addon_releases.rs`: an installed GitHub-sourced addon asks its own repository for its latest release, so updates show without waiting for the website, unless the website pins it (`"pinned": true`): the pinned release is then the one offered and installed): every safety check (checksum, paths inside the listed folders, never touching a symlinked addon folder) is in Rust. `ui/patchnotes.js` is the Patch Notes tab and the home page's featured patch: release notes from the website's `/api/patchnotes` (`web/app/patchnotes.py`: the GitHub releases of `PATCH_NOTES_REPO` and `LAUNCHER_REPO`), Markdown drawn with DOM nodes only, never `innerHTML`. `games.rs` is the game model: the enabled games of `/api/games` (built-in WoW Forever when there are none), each naming its client's Battle.net products, game folders, executables, macOS app and portal, which `config.rs` finds the client with; the UI offers a game choice only when the server enables several. `config.rs` also holds the realms: `settings.realms` lists every server the launcher knows (the built-in one, id `forever`, from the build variables, plus realms added in Settings, e.g. a local cluster as a PTR), `settings.server` is the selected one; each realm has its own login (`session.json` for the built-in realm, `session-<id>.json` otherwise), its own optional CA (`caCert`, else the built-in one), its own Bots tab mode, and its website drives the Server/Bots/Addons tabs, so acting on one realm never touches another. Only the built-in realm's website offers launcher updates. The game picker lists the realms. On macOS the game reaches the selected realm without a hosts entry: `keypatch.c` answers the game's `getaddrinfo`/`gethostbyname` for the portal name with the realm's IP (`FOREVER_PORTAL_HOST`/`FOREVER_PORTAL_IP` from `macos.rs`), so switching realms needs no administrator; on Windows and Linux switching re-runs the PC checks (hosts entry, CA), which only one realm can own at a time. `update.rs` is the self-update (Tauri's updater plugin, only in builds with `FOREVER_UPDATER_PUBKEY`): it asks the website's `/api/launcher/update/<target>/<arch>/<version>` (`web/app/updates.py`, from the release's `latest.json` that `launcher.yml` writes) and installs only on the player's click, never while the game runs. Artwork: `ui/art/*.svg`, written by `app/art/make_art.py`; original shapes only (see Rules). |
| `.github/workflows/launcher.yml` | Builds, signs and releases the launcher for Windows, Linux and macOS. This repository releases through `release-please.yml` (the `chore(main): release X.Y.Z` PR; merging it tags and calls `launcher.yml`); forks run it by hand with a version. Never tag by hand. |
| `.github/workflows/web-image.yml` | Builds `web/Dockerfile` on arm64 and pushes it to ECR through the deployment's OIDC role (`AWS_ECR_PUSH_ROLE_ARN`, `AWS_ACCOUNT_ID`, optional `AWS_REGION` repository variables): `forever-web:vX.Y.Z` for each release (called by `release-please.yml`; a version tag is never overwritten), and `forever-web:<short SHA>` for every commit on `main`. ForeverDeploy's `WEB_TAG` names a release tag; a SHA tag is only for an urgent fix between releases. |
| `.github/workflows/` (others) | `ci.yml` (pre-commit, website tests, compose check, launcher `cargo test --lib` on all three systems with a throwaway CA), `codeql.yml`, `scorecard.yml`, `pr-title.yml`. |
| `CONTRIBUTING.md`, `SECURITY.md`, `NOTICE`, `CLA.md` | Open-source policy: contribution rules, the launcher's trust model, credits (jibay442's Forever 1.0.0), the CLA. |
| `docs/` | `MACOS.md` (how the macOS launcher works), screenshots. |

## Helping someone run the website

1. The ForeverCore server runs first (ForeverCore `docker/README.md`): it owns MySQL, the certificates and the
   `forever` network.
2. `cp .env.example .env`: the server's `DB_PASSWORD`, a new `SOAP_PASSWORD`, `PUBLIC_ADDRESS`, and `CERTS_DIR`
   pointing at the server's certificate folder. Then `docker compose up -d`.
3. Ports 80/443 for the website through Traefik or Dokploy (a second Dokploy compose application).

## Publishing their launcher (GitHub Actions)

Explain the steps of "Publish the launcher for your server" in `README.md`: the repository on their GitHub account with Actions enabled, repository **variables**
`FOREVER_CA_CERT` (text of the server's `certs/ca/forever_root_ca.crt`) and `FOREVER_SERVER_ADDRESS` (optional
`FOREVER_WEBSITE`, `FOREVER_SERVER_NAME`), then Actions > Launcher > Run workflow with a version. With the GitHub CLI:

```sh
gh variable set FOREVER_CA_CERT < ../ForeverCore/docker/certs/ca/forever_root_ca.crt
gh variable set FOREVER_SERVER_ADDRESS --body "play.example.com"
gh variable set FOREVER_WEBSITE --body "https://play.example.com"
gh workflow run launcher.yml -f version=1.0.0
```

Then `LAUNCHER_REPO=<owner>/<repo>` in this repository's `.env` so the website offers the downloads.

## Rules

- **Never** commit, upload or paste `forever_root_ca.key`, `forever.key.pem`, `.env` or passwords.
  `forever_root_ca.crt` is public and is what the launcher needs.
- Do not add Blizzard files: no game client, game data, artwork, logos or download links to the client.
- Do not suggest ways to get the WoW Forever client without access.
- Server changes (game fixes, configs, the Docker image) belong in ForeverCore, not here.
- Keep the 4 languages in sync when changing texts (FR, EN, ES, PT); `cargo test --lib` checks the Rust messages.

## Checks

```sh
docker compose --env-file .env.example config -q            # compose files
cd web && docker build --target test .                       # website tests (pytest)
cd app/src-tauri && FOREVER_CA_CERT="$(cat ../../certs/ca/forever_root_ca.crt)" cargo test --lib
# end to end against a running website: the real catalog, downloads, checksums and installs
cd app/src-tauri && ADDONS_WEBSITE=http://localhost:8088 cargo test --lib live_website -- --ignored --nocapture
```

## Contributing

- Call it the **launcher** (and the website), never the "client": the client is Blizzard's game.
- Pull request titles are Conventional Commits (`pr-title.yml`); PRs are squash-merged. See `CONTRIBUTING.md`.
- `pre-commit install`; the hooks scan for secrets and lint YAML and prose. CI runs every check: push and read it
  rather than running the whole suite locally, but build the launcher locally before asking for a review, since
  CI does not build the app bundles.

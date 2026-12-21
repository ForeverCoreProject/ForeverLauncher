# Instructions for AI coding assistants

This repository, **ForeverLauncher**, is the players' side of a [ForeverCore](https://github.com/blairham/ForeverCore) server for
**World of Warcraft Forever** (client 1.60.1): the account sign-up website and the launcher. The server itself
(MySQL, worldserver, bnetserver) is ForeverCore's `docker` branch (Docker, in its `docker/` folder) or its `eks` branch
(Kubernetes on AWS EKS). Read `README.md` first; this file adds what an assistant needs to help someone set it up.

## Layout

| Path | What it is |
|---|---|
| `web/` | Website (FastAPI + Jinja): account sign-up through worldserver SOAP, status, launcher downloads, 4 languages (`web/app/i18n.py`). `admin.py` + `settings.py`: the launcher's admin API (`docs/ADMIN_API.md`), and `/api/account/me` (any logged-in player's BattleTag). `accounts.py`: the admin API's account search and security levels. `admin_site.py`: the administrators' web page, a second app in the same image (`uvicorn app.admin_site:app`, `k8s/admin`): sign-in through bnetserver with an authenticator required, realm groups, Argo CD and Kargo, restarts, announcements and promotions, every action audited; English only, like Forever Control. Sign-up asks for the account's name and sets it as its BattleTag (`bnetaccount set battletag`) after creating it. The Addons tab's sources, merged at `/api/addons`: `addons.py` (the server's own catalog in `ADDONS_DIR`), `community.py` (authors' GitHub releases from `sources.json`), `wowup.py` (WowUp Hub's WoW Forever list), `curseforge.py` (off until `CURSEFORGE_API_KEY`); `gallery.py` gives each entry its `screenshots` (README images, CurseForge's, meta.json/sources.json lists). `breakingnews.py`: the game's Breaking News box at `/service/…`, from `NEWS_DIR` (in EKS the optional ConfigMap `forever-breaking-news`, `k8s/README.md`); `launchernews.py`: the website's and the launcher's News cards (`/api/news`) from `launcher_news.json` in the same folder, the built-in `news1`… texts without it. `LAUNCHER_TAG` pins the launcher release offered (`updates.release_url`); a `sources.json` entry's `"tag"` pins that addon. `games.py`: the games this server offers at `/api/games`, from the JSON list in `GAMES_FILE` (default `/games/games.json`; no file: WoW Forever alone). Tests: `cd web && docker build --target test .` (pytest, inside the image). |
| `web/cmd/forever-web`, `web/internal/` | The website's Go port, under way (`go.mod` at the root; the image still runs the Python website). Phase 1 is the public website: every route of `web/app/main.py` but the admin API, with the modules it uses (`site` routes and the page, `i18n`, `updates`, `games`, `addons`, `curseforge`, `wowup`, `community`, `gallery`, `breakingnews`, `launchernews`, `soap`, `store`, `accounts`' data layer). Phase 2 is the launcher's admin API (`adminapi`: `admin.py`, `settings.py`, `bots_model.py`, the `/api/admin/accounts` routes and `/api/account/me`) and `forever-web authenticator`, which answers ForeverDeploy's `forever authenticator` as its `python -c` script did (`authenticator`). Phase 3 is the administrators' page, `admin_site.py` with `admin_orders.py`, `admin_settings.py` and `templates/admin` (`site.AdminSite`, `adminsite_*.go`, `templates/admin/*.tmpl`), served by `forever-web admin` on :8001; `forever-web addons DIR` is `python -m app.addons`. `pyyaml` reproduces PyYAML's safe_load and safe_dump for the Settings tab's files. It answers byte for byte as FastAPI did: `py` and `pyjson` reproduce Python's string, URL and JSON rules, and the page is `text/template` with every value escaped by `esc` (a test walks the template). `web/parity` (`-tags parity`, `PARITY_PYTHON=<venv>/bin/python`) runs both websites against the same fakes and diffs every answer. Its admin half gives each website its own fake MySQL (the wire protocol, so pymysql and the Go driver both reach it) and fake Ollama and also compares the statements each ran; `PARITY_FOREVERDEPLOY=<checkout>` adds the authenticator against ForeverDeploy's own script. The administrators' page runs both websites in containers of the image's deps stage (`PARITY_DOCKER=<a folder Docker can mount>`), behind a fake proxy that plays the cluster and GitHub over TLS, and also compares those calls and the audit lines; `TestAddonsParity` compares `forever-web addons` with `python -m app.addons`. `go test -race ./...` in CI. |
| `docker-compose.yml` | The website, joining the server's external `forever` network. `docker-compose.traefik.yml` publishes it through Traefik. |
| `k8s/` | The website in the server's EKS cluster: a kustomization (`rbac.yaml`, `web.yaml`, `ingress.yaml`) that a deployment's own, out-of-repo kustomization builds on (`k8s/README.md`). |
| `app/` | Launcher (Tauri 2: Rust in `app/src-tauri/src`, UI in `app/ui`), 4 languages (`i18n.rs`, `ui/i18n.js`). `bots.rs` is the Bots tab's This Mac / This PC mode: a local Ollama on 127.0.0.1:11434 serving the `forevercore-bots` model alias to the server's bot bridge. `admin.rs` is the Server tab (the website's `/api/admin/*`, server settings included) and the Bots tab's Server mode (`/api/admin/bots/*`: the cluster's Ollama and its models). Both tabs are shown only to server admins (a game account at security 3 in the bnetserver's launcher login). `addons.rs` + `ui/addons.js` are the Addons tab, for every player (`addon_releases.rs`: an installed GitHub-sourced addon asks its own repository for its latest release, so updates show without waiting for the website, unless the website pins it (`"pinned": true`): the pinned release is then the one offered and installed): every safety check (checksum, paths inside the listed folders, never touching a symlinked addon folder) is in Rust. `ui/patchnotes.js` is the Patch Notes tab and the home page's featured patch: release notes from the website's `/api/patchnotes` (`web/app/patchnotes.py`: the GitHub releases of `PATCH_NOTES_REPO` and `LAUNCHER_REPO`), Markdown drawn with DOM nodes only, never `innerHTML`. `games.rs` is the game model: the enabled games of `/api/games` (built-in WoW Forever when there are none), each naming its client's Battle.net products, game folders, executables, macOS app and portal, which `config.rs` finds the client with; the UI offers a game choice only when the server enables several. One server, one login: the launcher logs in to the server's one central bnetserver (`settings.server`, always the build variables': players cannot change it and a saved one is ignored; one `session.json`) and that login lists the realms the account may enter (`api::Realm`): with several, the game picker offers each, and the one chosen goes behind the login ticket (`ticket_for`). `installs.rs` + `ui/installs.js`: the first realm plays from Battle.net's game folder; each other one is installed first, either with a folder of its own beside it (`_forever_ltr_`: own addons and settings, shared `Data`, refreshed after a game update) or with the first one's. It only ever copies the player's own install, never downloads the game, and only changes folders carrying its `.launcher-install.json`; what concerns the game as played uses `play_settings` (`lib.rs`), not `state.settings`. Logging in has its own window (`ui/login.html`, `login.js`, `login.css`; `show_login` in `lib.rs`), shown instead of the launcher's while there is no login (`config.rs` `read_settings` / `forget_realm_files` read 1.10.0's per-realm settings as the one server and remove its per-realm logins). The account's name is its BattleTag, from the website's `/api/account/me` (`api::battle_tag`, kept in `session.json`), else the e-mail's local part. On macOS the game reaches the login server without a hosts entry: `keypatch.c` answers the game's `getaddrinfo`/`gethostbyname` for the portal name with the server's IP (`FOREVER_PORTAL_HOST`/`FOREVER_PORTAL_IP` from `macos.rs`); Windows and Linux keep the hosts entry. `update.rs` is the self-update (Tauri's updater plugin, only in builds with `FOREVER_UPDATER_PUBKEY`): it asks the website's `/api/launcher/update/<target>/<arch>/<version>` (`web/app/updates.py`, from the release's `latest.json` that `launcher.yml` writes), downloads and verifies a newer one in the background, and installs it only on the player's "Restart and update" (a green arrow on the logo, the last item of its menu, as Battle.net's), never while the game runs. Artwork: `ui/art/*.svg` and the app icon's SVG, written by `app/art/make_art.py` (the launcher's logo is a knot for TrinityCore, not one game's; `emblem.svg` above Play is WoW Forever's); original shapes only (see Rules). |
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
go test -race ./...                                           # the website's Go port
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

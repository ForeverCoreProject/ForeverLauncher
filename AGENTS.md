# Instructions for AI coding assistants

This repository, **ForeverLauncher**, is the players' side of a [ForeverCore](https://github.com/ForeverCoreProject/ForeverCore) server for
**World of Warcraft Forever** (client 1.60.1): the account sign-up website and the launcher. The server itself
(MySQL, worldserver, bnetserver) is ForeverCore's `docker` branch (Docker, in its `docker/` folder) or its `eks` branch
(Kubernetes on AWS EKS). Read `README.md` first; this file adds what an assistant needs to help someone set it up.

## Layout

| Path | What it is |
|---|---|
| `web/` | Website, in Go (`go.mod` at the root; Go 1.27.5): account sign-up through worldserver SOAP, status, launcher downloads, 4 languages (`web/internal/i18n/texts.go`). One binary, `web/cmd/forever-web`, with five modes: the public website (default, :8000); `forever-web admin`, the administrators' web page (:8001, `k8s/admin`: sign-in through bnetserver with an authenticator required, realm groups, Argo CD and Kargo, restarts, announcements and promotions, Copy character (an administrator's own live character to a PTR realm, or as a `.pdump` file imported on the LTR's admin page, through ForeverCore's `.pdump export` and `.pdump import`), every action audited; English only, like Forever Control); `forever-web authenticator`, which answers ForeverDeploy's `forever authenticator` (`{"email","secret"}` on stdin, one `RESULT …` line out); `forever-web addons DIR`, which writes the server's own addons' `catalog.json`; `forever-web index OUT`, which builds the addon index. Packages in `web/internal/`: `site` (the routes, the page and the admin page; templates embedded from `site/templates`), `adminapi` (the launcher's admin API, `docs/ADMIN_API.md`, and `/api/account/me`: any logged-in player's BattleTag), `accounts` (account search and security levels), `config` (the environment), `store` (MySQL), `soap`, `authenticator`. Sign-up asks for the account's name and sets it as its BattleTag (`bnetaccount set battletag`) after creating it. `/characters` (`site/characters.go`) is the players' Copy character page: sign-in through bnetserver's login REST (`BNET_REST_URL`, its authenticator step when the account has one) or a link to sign-up, then one of their live characters copied to a test realm through the world servers' `.pdump export` and `.pdump import`, once a day per character (kept in memory); `CHARACTER_COPY_FROM` and `CHARACTER_COPY_TO` (`name,soap URL,characters database` each, separated by `;`) name the realms, and the page is closed without them. The Addons tab's sources, merged at `/api/addons`: `addons` (the server's own catalog in `ADDONS_DIR`), `community` (authors' GitHub releases from `sources.json`), `addonindex` (the WoW Forever addon index: `forever-web index` finds every GitHub repository releasing a WoW Forever addon, by topic and code search plus `addon-index/sources.json`, and `.github/workflows/addon-index.yml` publishes it on GitHub Pages every six hours; the website reads it with `ADDONS_INDEX_URL`), `wowup` (WowUp Hub's WoW Forever list), `curseforge` (off until `CURSEFORGE_API_KEY`); `gallery` gives each entry its `screenshots`. `breakingnews`: the game's Breaking News box at `/service/…`, from `NEWS_DIR` (in EKS the optional ConfigMap `forever-breaking-news`, `k8s/README.md`); `launchernews`: the website's and the launcher's News cards (`/api/news`) from `launcher_news.json` in the same folder, the built-in `news1`… texts without it. `LAUNCHER_TAG` pins the launcher release offered (`updates`); a `sources.json` entry's `"tag"` pins that addon. `games`: the games this server offers at `/api/games`, from the JSON list in `GAMES_FILE` (default `/games/games.json`; no file: WoW Forever alone). The website replaced a Python (FastAPI) one and still answers byte for byte as it did: `py`, `pyjson` and `pyyaml` reproduce the Python rules its answers and files depend on (string, URL, JSON and YAML), and the pages are `text/template` with every value escaped by `esc` (a test walks every template). Static files are `web/static` (served from `./static`, `-static` to change). Image: `web/Dockerfile`, built from the root, distroless, uid 10001, entrypoint `forever-web`. Tests: `go test -race ./...`, with fakes for MySQL (`fakesql`), HTTP (`fakehttp`), SOAP, Kubernetes and Ollama. |
| `docker-compose.yml` | The website, joining the server's external `forever` network. `docker-compose.traefik.yml` publishes it through Traefik. |
| `k8s/` | The website in the server's EKS cluster: a kustomization (`rbac.yaml`, `web.yaml`, `ingress.yaml`) that a deployment's own, out-of-repo kustomization builds on (`k8s/README.md`). |
| `app/` | Launcher (Tauri 2: Rust in `app/src-tauri/src`, UI in `app/ui`), 4 languages (`i18n.rs`, `ui/i18n.js`). `bots.rs` is the Bots tab's This Mac / This PC mode: a local Ollama on 127.0.0.1:11434 serving the `forevercore-bots` model alias to the server's bot bridge. `admin.rs` is the Server tab (the website's `/api/admin/*`, server settings included) and the Bots tab's Server mode (`/api/admin/bots/*`: the cluster's Ollama and its models). Both tabs are shown only to server admins (a game account at security 3 in the bnetserver's launcher login). `addons.rs` + `ui/addons.js` are the Addons tab, for every player (`addon_releases.rs`: an installed GitHub-sourced addon asks its own repository for its latest release, so updates show without waiting for the website, unless the website pins it (`"pinned": true`): the pinned release is then the one offered and installed): every safety check (checksum, paths inside the listed folders, never touching a symlinked addon folder) is in Rust. `ui/patchnotes.js` is the Patch Notes tab and the home page's featured patch: release notes from the website's `/api/patchnotes` (`web/internal/patchnotes`: the GitHub releases of `PATCH_NOTES_REPO` and `LAUNCHER_REPO`), Markdown drawn with DOM nodes only, never `innerHTML`; the server notes follow the chosen realm (a PTR or LTR shows the core's prereleases, live its final releases). `games.rs` is the game model: the enabled games of `/api/games` (built-in WoW Forever when there are none), each naming its client's Battle.net products, game folders, executables, macOS app and portal, which `config.rs` finds the client with; the UI offers a game choice only when the server enables several. One server, one login: the launcher logs in to the server's one central bnetserver (`settings.server`, always the build variables': players cannot change it and a saved one is ignored; one `session.json`) and that login lists the realms the account may enter (`api::Realm`): with several, the game picker offers each, and the one chosen goes behind the login ticket (`ticket_for`). `installs.rs` + `ui/installs.js`: the first realm plays from Battle.net's game folder; each other one is installed first, either with a folder of its own beside it (`_forever_ltr_`: own addons and settings, shared `Data`, refreshed after a game update) or with the first one's. It only ever copies the player's own install, never downloads the game, and only changes folders carrying its `.launcher-install.json`; what concerns the game as played uses `play_settings` (`lib.rs`), not `state.settings`. Logging in has its own window (`ui/login.html`, `login.js`, `login.css`; `show_login` in `lib.rs`), shown instead of the launcher's while there is no login; an account with an authenticator (every administrator's) gets a code step after the password (`login_code`: `/login/authenticator/` with the `/login/` answer's cookies, the flow of the website's Copy character page, a wrong code tried again) (`config.rs` `read_settings` / `forget_realm_files` read 1.10.0's per-realm settings as the one server and remove its per-realm logins). The account's name is its BattleTag, from the website's `/api/account/me` (`api::battle_tag`, kept in `session.json`), else the e-mail's local part. On macOS the game reaches the login server without a hosts entry: `keypatch.c` answers the game's `getaddrinfo`/`gethostbyname` for the portal name with the server's IP (`FOREVER_PORTAL_HOST`/`FOREVER_PORTAL_IP` from `macos.rs`); Windows and Linux keep the hosts entry. `update.rs` is the self-update (Tauri's updater plugin, only in builds with `FOREVER_UPDATER_PUBKEY`): it asks the website's `/api/launcher/update/<target>/<arch>/<version>` (`web/internal/updates`, from the release's `latest.json` that `launcher.yml` writes), downloads and verifies a newer one in the background, and installs it only on the player's "Restart and update" (a green arrow on the logo, the last item of its menu, as Battle.net's), never while the game runs. Artwork: `ui/art/*.svg` and the app icon's SVG, written by `go run ./app/art` (`app/art`, Go: Python's Mersenne Twister and seeds, so it rewrites the committed files byte for byte, which its test checks; the launcher's logo is a knot for TrinityCore, not one game's; `emblem.svg` above Play is WoW Forever's); original shapes only (see Rules). |
| `.github/workflows/launcher.yml` | Builds, signs and releases the launcher for Windows, Linux and macOS. This repository releases through `release-please.yml` (the `chore(main): release X.Y.Z` PR; merging it tags and calls `launcher.yml`); forks run it by hand with a version. Never tag by hand. |
| `.github/workflows/web-image.yml` | Builds `web/Dockerfile` on arm64 and pushes it to ECR through the deployment's OIDC role (`AWS_ECR_PUSH_ROLE_ARN`, `AWS_ACCOUNT_ID`, optional `AWS_REGION` repository variables): `forever-web:vX.Y.Z` for each release (called by `release-please.yml`; a version tag is never overwritten), and `forever-web:<short SHA>` for every commit on `main`. ForeverDeploy's `WEB_TAG` names a release tag; a SHA tag is only for an urgent fix between releases. |
| `.github/workflows/` (others) | `ci.yml` (pre-commit; website: Go build, vet and race tests, the image and the compose files; launcher `cargo test --lib` on all three systems with a throwaway CA), `codeql.yml`, `scorecard.yml`, `pr-title.yml`, `addon-index.yml` (the addon index, above). |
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
go test -race ./...                                           # the website (and the art generator)
docker build -f web/Dockerfile -t forever-web .              # the website's image, from the root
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

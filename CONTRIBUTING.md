# Contributing

Thank you for considering a contribution. Please read the rules below before opening a pull request.

## 1. No Blizzard files, no secrets

- No game client, game data, artwork, logos or download links to the client, and no help getting the WoW Forever
  client without access. Screenshots of the game running on a server are the only exception.
- Never commit a private key (`forever_root_ca.key`, `forever.key.pem`), an `.env` or a password.
  `forever_root_ca.crt` is public, and is what the launcher needs. The pre-commit hooks scan for secrets.

## 2. The Contributor License Agreement

Contributions require a signed CLA; the text is in [`CLA.md`](CLA.md). It does **not** take your copyright: you keep
it, you grant a license broad enough to include sublicensing, and you affirm the work is your own.

## Practical

- Server changes (game fixes, configs, the Docker image) belong in
  [ForeverCore](https://github.com/Karrz1/ForeverCore), not here.
- Open an issue before a large change, so the design can be agreed first.
- Work on a branch and open a pull request against `main`. Pull requests are squash-merged, with the title as the
  commit subject, so **the title is a [Conventional Commit](https://www.conventionalcommits.org/en/v1.0.0/)**
  (`feat(launcher): …`, `fix(web): …`, `docs: …`); the required **PR title** check fails one that is not.
- Commit messages explain the **why**, not a restatement of the diff. Commits must be signed.
- Keep the four languages in sync (French, English, Spanish, Portuguese) when changing a text: `web/internal/i18n/texts.go`,
  `app/src-tauri/src/i18n.rs` and `app/ui/i18n.js`. `cargo test --lib` checks the Rust messages.
- `pre-commit install` once per checkout; never bypass the hooks with `--no-verify`.
- **New behavior comes with tests in the same pull request**, and a bug fix with the test that would have caught it.
  Tests never touch the real hosts file, certificate store, game folder or config folder.

  ```sh
  go test -race ./...                                           # website (and the art generator)
  cd app/src-tauri && FOREVER_CA_CERT="$(cat path/to/forever_root_ca.crt)" cargo test --lib
  ```

  CI runs both, plus the compose check, on every pull request.

## Releases

Releases are release-please's. Every merge to `main` updates one standing pull request, `chore(main): release X.Y.Z`,
with the next version (from the PR titles: `feat:` minor, `fix:` patch, `!` major) and its `CHANGELOG.md` section.
Merging it is the release: it tags `vX.Y.Z`, publishes the notes, and builds, signs and attaches the launcher; servers'
websites then offer it as a download and as an update in the launcher. Never tag by hand. Releases are batched: the
release pull request waits until the maintainer merges it.

Please also read the [Code of Conduct](CODE_OF_CONDUCT.md). Security issues go through [SECURITY.md](SECURITY.md),
never a public issue.

# The macOS launcher

The native macOS client (`_forever_/World of Warcraft.app`, universal arm64 + x86_64) is signed with Apple's hardened
runtime, so unlike on Windows and Linux the launcher cannot write the server key into the running game, and the
key store is not stored in clear in the binary. What the launcher does instead:

1. **Game copy**: `_forever_/World of Warcraft Forever.app` is a copy of the official app, re-signed ad hoc
   without the hardened runtime (original entitlements plus `get-task-allow`, `disable-library-validation`,
   `allow-dyld-environment-variables`). It is redone when the official executable changes (game update).
   The original app is never modified.
2. **Key patch module**: `app/macos/keypatch.c`, built by `build.rs` into a universal dylib embedded in the
   launcher, is loaded into the copy with `DYLD_INSERT_LIBRARIES`. It finds the key store (12 entries of 40 bytes)
   in the game's memory and writes the server's public key in the region group 8 entry, like the Windows/Linux
   patcher (`app/src-tauri/src/patcher/`).
3. **PC setup**: the hosts entry is written through `osascript ... with administrator privileges`; the CA is
   trusted with `security add-trusted-cert -d -r trustRoot` from the user session (macOS shows its own prompt).
4. **Automatic login**: the login ticket goes to the `net.battle` preferences (`Launch Options/WoW/WEB_TOKEN`,
   AES-128-CBC with a PBKDF2 key derived from the client's entropy and `$USER`), then the copy is started with
   `-launcherlogin -config ForeverLauncher.wtf`.

Known issue: the very first realm login of a session can fail ("server identity check failed") because the game
creates and uses its key store before the module replaces the key. Click **Reconnect** in the game, the second
attempt works.

## Signing the launcher itself

`.github/workflows/launcher.yml` signs the launcher app with a Developer ID, the hardened runtime and Apple
notarization when the `APPLE_*` secrets are set (README: "Signing the macOS launcher"). Players then open it with a
double click. The hardened runtime of the launcher does not reach the game copy: the copy is started through
`open`, so it is a separate process with its own ad hoc signature and entitlements, and `keypatch.dylib` is loaded
by the copy, never by the launcher.

Without the secrets the launcher is signed ad hoc. macOS refuses it the first time, and players click **Open
Anyway** in System Settings > Privacy & Security. Builds made before ad hoc signing have a broken signature that
macOS reports as "damaged"; for those, players run once:

```sh
xattr -cr "/Applications/Forever Launcher.app"
```

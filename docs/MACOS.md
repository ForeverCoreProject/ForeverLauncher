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
3. **PC setup**: no hosts entry. The game reaches the login server through its portal name, which the module
   answers itself: `keypatch.c` interposes the game's `getaddrinfo` / `gethostbyname` for that one name and returns
   the login server's IP (`FOREVER_PORTAL_HOST` / `FOREVER_PORTAL_IP`, set by `macos.rs`); every other name resolves
   as usual, and TLS still checks the certificate against the portal name. The CA is trusted with
   `security add-trusted-cert -d -r trustRoot` from the user session (macOS shows its own prompt).
4. **Automatic login**: the login ticket goes to the `net.battle` preferences (`Launch Options/WoW/WEB_TOKEN`,
   AES-128-CBC with a PBKDF2 key derived from the client's entropy and `$USER`), then the copy is started with
   `-launcherlogin -config ForeverLauncher.wtf`.

Known issue: the very first realm login of a session can fail ("server identity check failed") when the game
creates and uses its key store before the module's memory scan finds it: the store appears when the realm
connection opens and is checked about 1.6 s later. Click **Reconnect** in the game, the second attempt works. To
see which happened, compare `keypatch.log` in the launcher's settings folder (millisecond timestamps, and the
duration and size of a scan pass) with the game's `Logs/Connection.log`.

The app is not signed by Apple. Players run once:

```sh
xattr -cr "/Applications/Forever Launcher.app"
```

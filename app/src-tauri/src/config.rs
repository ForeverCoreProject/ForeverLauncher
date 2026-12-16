//! Settings (game folder, language, Linux runner...), server definition and the saved login session.

use crate::games::{self, Client, Game};
use serde::{Deserialize, Serialize};
use std::path::{Path, PathBuf};

/// Public half of the Ed25519 key built into stock TrinityCore (used by the forever branch too).
pub const STOCK_PUBLIC_KEY: &str = "02596F0D0C061A8B30745988FD72C59E29EC367FB0F341F28E0F08D037BAFC69";
/// Public certificate of the server's private CA (never the key).
pub const CA_PEM: &str = include_str!(concat!(env!("OUT_DIR"), "/forever_root_ca.crt"));

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct Server {
    pub name: String,
    /// Host name the client and the certificate use: the chosen game's portal.
    pub portal: String,
    /// Where that host name really is (IP or DNS name of the server).
    pub address: String,
    pub bnet_port: u16,
    pub rest_port: u16,
    pub world_port: u16,
    pub public_key: String,
    pub region_group: u32,
    pub website: String,
}

/// A build-time setting (FOREVER_SERVER_ADDRESS...), set by GitHub Actions from the repository variables.
fn built_in(value: Option<&'static str>, default: &str) -> String {
    value.filter(|v| !v.trim().is_empty()).unwrap_or(default).trim().to_string()
}

/// Your server, from the FOREVER_SERVER_NAME / FOREVER_SERVER_ADDRESS / FOREVER_WEBSITE variables at build time.
/// Not a setting: one launcher build is for one server, which lists its realms at login.
impl Default for Server {
    fn default() -> Self {
        Self {
            name: built_in(option_env!("FOREVER_SERVER_NAME"), "Forever"),
            portal: games::forever().client.portal,
            address: built_in(option_env!("FOREVER_SERVER_ADDRESS"), "127.0.0.1"),
            bnet_port: 1119,
            rest_port: 8081,
            world_port: 8085,
            public_key: STOCK_PUBLIC_KEY.into(),
            region_group: 8,
            website: built_in(option_env!("FOREVER_WEBSITE"), ""),
        }
    }
}

impl Server {
    /// The LTR's login, for administrators: a test server on this computer (a local kind cluster), where a server build
    /// is tried before it is released. FOREVER_TEST_LOGIN_ADDRESS, 127.0.0.1 by default. None when the build's own
    /// server is already there (a launcher built for the LTR itself).
    pub fn test_login() -> Option<Self> {
        let own = Self::default();
        let address = built_in(option_env!("FOREVER_TEST_LOGIN_ADDRESS"), "127.0.0.1");
        (address != own.address).then(|| Self { name: "LTR".into(), address, website: String::new(), ..own })
    }
}

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct LinuxSettings {
    /// Proton folder (run through umu-run) or "wine".
    pub runner: String,
    pub prefix: String,
    pub gamescope: bool,
    pub gamescope_args: String,
    pub keyboard: String,
}

impl Default for LinuxSettings {
    fn default() -> Self {
        Self {
            runner: String::new(),
            prefix: home().join("Games/forever-wow").to_string_lossy().into_owned(),
            gamescope: false,
            gamescope_args: "-f".into(),
            keyboard: String::new(),
        }
    }
}

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct Settings {
    /// The central login server, from the build: never read from settings.json or taken from the window, so a server an
    /// older launcher saved there is not used. The realms come from its login (`Session::realms`).
    #[serde(skip_deserializing)]
    pub server: Server,
    /// The game Play starts, an id of the website's `/api/games` (games.rs); "forever" by default.
    pub game: String,
    /// The game folder: for WoW Forever `_forever_` (Wow.exe) since client 70790, `_classic_beta_` (WowB.exe)
    /// before; on macOS the folder holding the game .app. One folder for every game: switching games looks for the new
    /// one's folder again (TODO: remember a folder per game).
    pub game_dir: String,
    /// textLocale / audioLocale, e.g. frFR.
    pub locale: String,
    /// Launcher language: fr, en, es, pt, or empty for the system language.
    pub language: String,
    pub linux: LinuxSettings,
    /// Hide the launcher window while the game runs; it comes back when the game closes.
    pub hide_while_playing: bool,
    /// The game account Play logs in with (a name from the login's game accounts, e.g. 1#2); empty: the first.
    pub game_account: String,
    /// The realm Play opens the game on, an id of the login's realms (`Session::realms`); 0: the first. Not named
    /// `realm`: launcher 1.10.0 saved a text under that name.
    pub realm_id: u32,
    /// The login of that realm (`api::Realm::login`): "" the launcher's own, "ltr" the LTR's.
    pub realm_login: String,
    /// How each realm after the first is installed (installs.rs): its own game folder, or "" for the first one's. A
    /// realm not listed is not installed yet.
    pub installs: std::collections::BTreeMap<u32, String>,
    /// The e-mail that logged in last, for the login window: it asks only for the password then.
    pub last_email: String,
}

impl Default for Settings {
    fn default() -> Self {
        Self {
            server: Server::default(),
            game: games::DEFAULT_ID.into(),
            game_dir: String::new(),
            locale: String::new(),
            language: String::new(),
            linux: LinuxSettings::default(),
            hide_while_playing: false,
            game_account: String::new(),
            realm_id: 0,
            realm_login: String::new(),
            installs: Default::default(),
            last_email: String::new(),
        }
    }
}

/// settings.json as saved, or the defaults. One server: launcher 1.10.0 also saved `realms` (test realms added in
/// Settings) and `realm` (the one selected); both are ignored, as is the `server` it saved, and the next save drops them. Every realm now registers with the one central login, which picks the
/// realm in game.
fn read_settings(path: &Path) -> Settings {
    let mut settings: Settings = read_json(path).unwrap_or_default();
    settings.follow_portal();
    settings
}

/// Removes what launcher 1.10.0 kept per added realm: its logins (`session-<id>.json`, a launcher token of another
/// login server, never used again) and the CA copies it handed to the system (`realm-<id>_ca.crt` on macOS,
/// `realm_ca.crt` on Windows). session.json, the one login, stays.
fn forget_realm_files(dir: &Path) {
    let Ok(entries) = std::fs::read_dir(dir) else { return };
    for entry in entries.flatten() {
        let name = entry.file_name();
        let Some(name) = name.to_str() else { continue };
        let stale = (name.starts_with("session-") && name.ends_with(".json"))
            || (name.starts_with("realm-") && name.ends_with("_ca.crt"))
            || name == "realm_ca.crt";
        if stale && entry.file_type().is_ok_and(|t| t.is_file()) {
            let _ = std::fs::remove_file(entry.path());
        }
    }
}

/// Login kept between launches: the 30-day launcher token of the bnetserver, never the password.
#[derive(Clone, Debug, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct Session {
    pub email: String,
    pub token: String,
    pub expires: u64,
    /// A game account of this login is a server administrator (security 3), as the bnetserver last said.
    pub admin: bool,
    /// The login's game accounts (e.g. 1#1, 1#2), as the bnetserver last listed them, for the account picker.
    pub game_accounts: Vec<String>,
    /// The realms this account may enter, as the bnetserver last listed them, for the game picker.
    pub realms: Vec<crate::api::Realm>,
    /// The account's BattleTag ("Name#1234"), as the website last said (`/api/account/me`); empty: none known, the
    /// launcher then names the account after its e-mail.
    pub battle_tag: String,
    /// "Keep me logged in" was off: this login ends when the launcher quits.
    pub until_quit: bool,
}

pub const LOCALES: &[&str] = &["frFR", "enUS", "enGB", "deDE", "esES", "esMX", "itIT", "ptBR", "ruRU", "koKR", "zhCN", "zhTW"];

pub fn home() -> PathBuf {
    dirs::home_dir().unwrap_or_else(|| PathBuf::from("."))
}

/// The launcher's folder name, under the user's config and data folders. A build with FOREVER_PROFILE=<name> has its own
/// (settings, login, addon list), so a test build for another server runs beside the installed launcher without
/// signing it out or changing its settings.
pub fn app_dir_name() -> String {
    dir_name(option_env!("FOREVER_PROFILE"))
}

fn dir_name(profile: Option<&str>) -> String {
    let profile: String = profile.unwrap_or("").chars().filter(|c| c.is_ascii_alphanumeric() || *c == '-').collect();
    if profile.is_empty() { "forever-launcher-app".into() } else { format!("forever-launcher-app-{profile}") }
}

pub fn config_dir() -> PathBuf {
    dirs::config_dir().unwrap_or_else(home).join(app_dir_name())
}

fn read_json<T: for<'de> Deserialize<'de>>(path: &Path) -> Option<T> {
    serde_json::from_slice(&std::fs::read(path).ok()?).ok()
}

fn write_private(path: &Path, data: &[u8]) -> std::io::Result<()> {
    std::fs::create_dir_all(path.parent().unwrap())?;
    let tmp = path.with_extension("tmp");
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        use std::io::Write;
        let mut f = std::fs::OpenOptions::new().write(true).create(true).truncate(true).mode(0o600).open(&tmp)?;
        f.write_all(data)?;
    }
    #[cfg(not(unix))]
    std::fs::write(&tmp, data)?;
    std::fs::rename(tmp, path)
}

impl Settings {
    pub fn load() -> Self {
        let dir = config_dir();
        forget_realm_files(&dir);
        let mut s = read_settings(&dir.join("settings.json"));
        if s.game.is_empty() {
            s.game = games::DEFAULT_ID.into();
        }
        s.find_game();
        if s.locale.is_empty() {
            s.locale = installed_locale(Path::new(&s.game_dir), &s.client()).unwrap_or_else(|| "enUS".into());
        }
        #[cfg(target_os = "linux")]
        {
            if s.linux.runner.is_empty() {
                s.linux.runner = crate::system::default_runner();
            }
            if s.linux.keyboard.is_empty() {
                s.linux.keyboard = crate::system::keyboard_layout();
            }
        }
        s
    }

    pub fn save(&self) -> std::io::Result<()> {
        write_private(&config_dir().join("settings.json"), &serde_json::to_vec_pretty(self).unwrap())
    }

    /// The chosen game, or the default one when the website no longer offers it.
    pub fn game_def(&self) -> Game {
        games::get(&self.game)
    }

    /// How the chosen game's client is found.
    pub fn client(&self) -> Client {
        self.game_def().client
    }

    /// The game folder for the chosen game: the saved one resolved, or, when it is empty or the game is not there
    /// (moved, a wrong pick, another game's folder), looked for again; what was saved is kept when nothing is found,
    /// so the settings still show it.
    pub fn find_game(&mut self) {
        let client = self.client();
        self.game_dir = resolve_game_dir(&self.game_dir, &client);
        if self.game_dir.is_empty() || !game_binary(Path::new(&self.game_dir), &client).exists() {
            if let Some(found) = detect_game_dir(&client) {
                self.game_dir = found;
            }
        }
    }

    /// The portal is the chosen game's; also run once the website's games are known.
    pub fn follow_portal(&mut self) {
        self.server.portal = self.client().portal;
    }

    /// Switches to game `id`: its portal and its game folder.
    pub fn select_game(&mut self, id: &str) {
        self.game = id.to_string();
        self.follow_portal();
        self.find_game();
    }

    /// Wow.exe / WowB.exe for WoW Forever (Windows, Linux/Wine) or the game .app (macOS).
    pub fn exe(&self) -> PathBuf {
        game_binary(Path::new(&self.game_dir), &self.client())
    }

    pub fn game_found(&self) -> bool {
        !self.game_dir.is_empty() && self.exe().exists()
    }
}

/// The LTR's login (`Server::test_login`), beside session.json. Not `session-<id>.json`: `forget_realm_files` removes
/// those (1.10.0's).
const TEST_SESSION: &str = "test-login.json";

impl Session {
    fn load_file(name: &str) -> Option<Self> {
        read_json::<Session>(&config_dir().join(name)).filter(|s| !s.token.is_empty())
    }

    pub fn load() -> Option<Self> {
        Self::load_file("session.json")
    }

    pub fn save(&self) -> std::io::Result<()> {
        write_private(&config_dir().join("session.json"), &serde_json::to_vec(self).unwrap())
    }

    pub fn clear() {
        let _ = std::fs::remove_file(config_dir().join("session.json"));
    }

    /// The LTR's login, kept apart from the launcher's own: its accounts are the test server's.
    pub fn load_test() -> Option<Self> {
        Self::load_file(TEST_SESSION)
    }

    pub fn save_test(&self) -> std::io::Result<()> {
        write_private(&config_dir().join(TEST_SESSION), &serde_json::to_vec(self).unwrap())
    }

    pub fn clear_test() {
        let _ = std::fs::remove_file(config_dir().join(TEST_SESSION));
    }

    /// Ends a login that was not to be kept: when the launcher quits, and at start after one that could not.
    pub fn clear_unkept() {
        if Self::load().is_some_and(|s| s.until_quit) {
            Self::clear();
        }
        if Self::load_test().is_some_and(|s| s.until_quit) {
            Self::clear_test();
        }
    }
}

/// A .build.info row of the game (its Product column is one of the game's Battle.net products).
fn is_game_row(line: &str, client: &Client) -> bool {
    line.split('|').any(|f| client.products.iter().any(|p| p == f))
}

/// Language the client was installed with, from the Tags column of .build.info next to the game folder.
pub fn installed_locale(game_dir: &Path, client: &Client) -> Option<String> {
    let info = std::fs::read_to_string(game_dir.parent()?.join(".build.info")).ok()?;
    let line = info.lines().find(|l| is_game_row(l, client))?;
    LOCALES.iter().find(|l| line.contains(&format!("{l} text"))).map(|l| l.to_string())
}

/// Full client version (e.g. 1.60.1.70450), from the Version column of .build.info next to the game folder.
pub fn installed_version(game_dir: &Path, client: &Client) -> Option<String> {
    let info = std::fs::read_to_string(game_dir.parent()?.join(".build.info")).ok()?;
    let mut lines = info.lines();
    let header: Vec<&str> = lines.next()?.split('|').map(|c| c.split('!').next().unwrap_or("")).collect();
    let version = header.iter().position(|c| *c == "Version")?;
    let product = header.iter().position(|c| *c == "Product")?;
    lines
        .map(|l| l.split('|').collect::<Vec<_>>())
        .find(|row| row.get(product).is_some_and(|p| client.products.iter().any(|x| x == p)))
        .and_then(|row| row.get(version).map(|v| v.to_string()))
        .filter(|v| !v.is_empty())
}

#[cfg(not(target_os = "macos"))]
fn game_binary(dir: &Path, client: &Client) -> PathBuf {
    client
        .exes
        .iter()
        .map(|exe| dir.join(exe))
        .find(|p| p.exists())
        .unwrap_or_else(|| dir.join(client.exes.first().map(String::as_str).unwrap_or("Wow.exe")))
}

/// Re-signed copy of the game app that the launcher starts on macOS (see macos.rs), next to the original.
#[cfg(target_os = "macos")]
pub const MAC_COPY_NAME: &str = "World of Warcraft Forever.app";

/// The game's own .app when the game names one and it is there, else the first .app in the folder (the Classic beta
/// app name is not fixed), other than the launcher's copy.
#[cfg(target_os = "macos")]
fn game_binary(dir: &Path, client: &Client) -> PathBuf {
    if let Some(app) = client.mac_app.as_deref().map(|a| dir.join(a)).filter(|p| p.exists()) {
        return app;
    }
    std::fs::read_dir(dir)
        .ok()
        .and_then(|d| {
            let mut apps: Vec<PathBuf> = d
                .flatten()
                .filter(|e| {
                    let name = e.file_name().to_string_lossy().into_owned();
                    !name.starts_with('.') && name != MAC_COPY_NAME
                })
                .map(|e| e.path())
                .filter(|p| p.extension().is_some_and(|x| x == "app"))
                .collect();
            apps.sort();
            apps.into_iter().next()
        })
        .unwrap_or_else(|| dir.join("World of Warcraft.app"))
}

/// The game folder for what the player typed or picked: the game folder itself (`_forever_`...), the "World of
/// Warcraft" folder above it (the install location Battle.net shows), or the game's executable. Quotes and spaces
/// around a pasted path are dropped. A path where no game is found comes back as typed, so the settings still show it.
pub fn resolve_game_dir(input: &str, client: &Client) -> String {
    let typed = input.trim().trim_matches('"').trim();
    if typed.is_empty() {
        return String::new();
    }
    let path = Path::new(typed);
    let is_exe = path
        .file_name()
        .map(|n| n.to_string_lossy().to_ascii_lowercase())
        .is_some_and(|n| client.exes.iter().any(|e| e.to_ascii_lowercase() == n));
    if is_exe && path.is_file() {
        if let Some(parent) = path.parent() {
            return parent.to_string_lossy().into_owned();
        }
    }
    // The game folders below come first: on macOS the "World of Warcraft" folder holds other apps than the game.
    for d in &client.game_dirs {
        let child = path.join(d);
        if game_binary(&child, client).exists() {
            return child.to_string_lossy().into_owned();
        }
    }
    typed.to_string()
}

/// Absolute Windows paths in Battle.net's product.db (protobuf): each install path is a string field, so it is
/// read with the length written just before it. Battle.net writes them with forward slashes.
#[cfg_attr(not(windows), allow(dead_code))]
fn product_db_paths(db: &[u8]) -> Vec<String> {
    let mut paths: Vec<String> = Vec::new();
    for i in 1..db.len().saturating_sub(2) {
        if !(db[i].is_ascii_alphabetic() && db[i + 1] == b':' && matches!(db[i + 2], b'/' | b'\\')) {
            continue;
        }
        // the length: one varint byte, or two for a path of 128 bytes or more
        let len = if db[i - 1] < 0x80 {
            db[i - 1] as usize
        } else {
            continue;
        };
        let len = if i >= 2 && db[i - 2] >= 0x80 && db[i - 1] > 0 {
            (db[i - 2] & 0x7f) as usize | (len << 7)
        } else {
            len
        };
        let Some(bytes) = db.get(i..i + len) else { continue };
        let Ok(text) = std::str::from_utf8(bytes) else { continue };
        let path = text.trim_end_matches(['/', '\\']).replace('/', "\\");
        if path.len() > 3 && !paths.contains(&path) {
            paths.push(path);
        }
    }
    paths
}

fn detect_game_dir(client: &Client) -> Option<String> {
    let game_dirs = &client.game_dirs;
    let mut candidates: Vec<PathBuf> = Vec::new();
    #[cfg(windows)]
    {
        // Where Battle.net itself installed the game, which can be any folder the player chose.
        let program_data = std::env::var_os("ProgramData").map(PathBuf::from).unwrap_or_else(|| PathBuf::from("C:\\ProgramData"));
        if let Ok(db) = std::fs::read(program_data.join("Battle.net").join("Agent").join("product.db")) {
            for root in product_db_paths(&db) {
                let root = PathBuf::from(root);
                for d in game_dirs {
                    candidates.push(root.join(d));
                }
                candidates.push(root);
            }
        }
        // Battle.net's usual places, on every drive.
        for letter in 'C'..='Z' {
            let drive = format!("{letter}:\\");
            for base in ["Program Files (x86)", "Program Files", "", "Games", "Battle.net"] {
                for d in game_dirs {
                    candidates.push(Path::new(&drive).join(base).join("World of Warcraft").join(d));
                }
            }
        }
    }
    #[cfg(target_os = "macos")]
    for root in ["/Applications/World of Warcraft", &home().join("Applications/World of Warcraft").to_string_lossy()] {
        for d in game_dirs {
            candidates.push(Path::new(root).join(d));
        }
    }
    #[cfg(target_os = "linux")]
    {
        // a Lutris entry that already points at Wow.exe / WowB.exe
        if let Ok(dir) = std::fs::read_dir(home().join(".local/share/lutris/games")) {
            for entry in dir.flatten() {
                if let Ok(text) = std::fs::read_to_string(entry.path()) {
                    for line in text.lines() {
                        if let Some(exe) = line.trim().strip_prefix("exe:") {
                            let exe = exe.trim().trim_matches(|c| c == '\'' || c == '"');
                            let lower = exe.to_ascii_lowercase();
                            if client.exes.iter().any(|e| lower.ends_with(&format!("/{}", e.to_ascii_lowercase()))) {
                                if let Some(parent) = Path::new(exe).parent() {
                                    candidates.push(parent.to_path_buf());
                                }
                            }
                        }
                    }
                }
            }
        }
        for base in ["Games/battlenet/drive_c/Program Files (x86)/World of Warcraft", "Games/World of Warcraft"] {
            for d in game_dirs {
                candidates.push(home().join(base).join(d));
            }
        }
    }
    candidates.into_iter().find(|p| game_binary(p, client).exists()).map(|p| p.to_string_lossy().into_owned())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn forever() -> Client {
        games::forever().client
    }

    /// The deploy repository's Cataclysm Classic entry.
    fn cata() -> Client {
        serde_json::from_value(serde_json::json!({"products":["wow_classic"],"gameDirs":["_classic_"],
            "exes":["WowClassic.exe"],"macApp":"World of Warcraft Classic.app","build":60895,
            "portal":"trinity.actual.battle.net"}))
        .unwrap()
    }

    fn install(root: &Path, game: &str) -> PathBuf {
        let dir = root.join("World of Warcraft").join(game);
        std::fs::create_dir_all(&dir).unwrap();
        #[cfg(not(target_os = "macos"))]
        std::fs::write(dir.join("Wow.exe"), b"").unwrap();
        #[cfg(target_os = "macos")]
        std::fs::create_dir_all(dir.join("World of Warcraft Classic.app")).unwrap();
        dir
    }

    fn s(p: &Path) -> String {
        p.to_string_lossy().into_owned()
    }

    #[test]
    fn a_profile_build_has_its_own_folder() {
        assert_eq!(dir_name(None), "forever-launcher-app");
        assert_eq!(dir_name(Some("  ")), "forever-launcher-app");
        assert_eq!(dir_name(Some("local")), "forever-launcher-app-local");
        assert_eq!(dir_name(Some("../x/y")), "forever-launcher-app-xy");
    }

    #[test]
    fn battle_net_install_location_resolves_to_the_game_folder() {
        let tmp = tempfile::tempdir().unwrap();
        let game = install(tmp.path(), "_forever_");
        let root = game.parent().unwrap();
        assert_eq!(resolve_game_dir(&s(root), &forever()), s(&game));
        let sep = std::path::MAIN_SEPARATOR;
        assert_eq!(resolve_game_dir(&format!("{}{sep}", s(root)), &forever()), s(&game));
        assert_eq!(resolve_game_dir(&format!("  \"{}\" ", s(root)), &forever()), s(&game));
    }

    #[test]
    fn the_game_folder_itself_is_kept() {
        let tmp = tempfile::tempdir().unwrap();
        let game = install(tmp.path(), "_forever_");
        assert_eq!(resolve_game_dir(&s(&game), &forever()), s(&game));
    }

    /// Battle.net installs Wow-ARM64.exe instead of Wow.exe on Windows on Arm.
    #[cfg(not(target_os = "macos"))]
    #[test]
    fn the_windows_on_arm_executable_counts_as_the_game() {
        let tmp = tempfile::tempdir().unwrap();
        let game = tmp.path().join("World of Warcraft").join("_forever_");
        std::fs::create_dir_all(&game).unwrap();
        std::fs::write(game.join("Wow-ARM64.exe"), b"").unwrap();
        assert_eq!(game_binary(&game, &forever()), game.join("Wow-ARM64.exe"));
        assert_eq!(resolve_game_dir(&s(&tmp.path().join("World of Warcraft")), &forever()), s(&game));
        assert_eq!(resolve_game_dir(&s(&game.join("Wow-ARM64.exe")), &forever()), s(&game));
    }

    #[test]
    fn the_older_classic_beta_layout_resolves_too() {
        let tmp = tempfile::tempdir().unwrap();
        let game = install(tmp.path(), "_classic_beta_");
        assert_eq!(resolve_game_dir(&s(game.parent().unwrap()), &forever()), s(&game));
    }

    #[cfg(not(target_os = "macos"))]
    #[test]
    fn the_exe_itself_resolves_to_its_folder() {
        let tmp = tempfile::tempdir().unwrap();
        let game = install(tmp.path(), "_forever_");
        assert_eq!(resolve_game_dir(&s(&game.join("Wow.exe")), &forever()), s(&game));
    }

    fn field(tag: u8, text: &str) -> Vec<u8> {
        let mut out = vec![tag];
        let mut n = text.len();
        while n >= 0x80 {
            out.push((n as u8 & 0x7f) | 0x80);
            n >>= 7;
        }
        out.push(n as u8);
        out.extend_from_slice(text.as_bytes());
        out
    }

    #[test]
    fn product_db_install_paths_are_read_with_their_length() {
        let long = format!("E:/{}/World of Warcraft", "Jeux".repeat(40));
        let mut db = vec![0x0a, 0x04];
        db.extend_from_slice(b"wowf");
        // the next field's tag ('"') and length right after the path must not end up in it
        db.extend(field(0x22, "D:/Games/World of Warcraft"));
        db.extend(field(0x22, "wowf"));
        db.extend(field(0x1a, "C:/Program Files (x86)/World of Warcraft/"));
        db.extend(field(0x1a, &long));
        db.extend(field(0x1a, "D:/Games/World of Warcraft"));
        db.extend(field(0x1a, "enUS"));
        assert_eq!(
            product_db_paths(&db),
            vec![
                "D:\\Games\\World of Warcraft".to_string(),
                "C:\\Program Files (x86)\\World of Warcraft".to_string(),
                long.replace('/', "\\"),
            ]
        );
        assert!(product_db_paths(b"").is_empty());
        assert!(product_db_paths(b"\x09C:/ab").is_empty(), "a length past the end is not a path");
    }

    #[test]
    fn a_folder_without_the_game_comes_back_as_typed() {
        let tmp = tempfile::tempdir().unwrap();
        assert_eq!(resolve_game_dir(&s(tmp.path()), &forever()), s(tmp.path()));
        assert_eq!(resolve_game_dir("   ", &forever()), "");
    }

    /// A Cataclysm Classic install beside a WoW Forever one, as Battle.net lays them out.
    fn install_cata(root: &Path) -> PathBuf {
        let dir = root.join("World of Warcraft").join("_classic_");
        std::fs::create_dir_all(&dir).unwrap();
        #[cfg(not(target_os = "macos"))]
        std::fs::write(dir.join("WowClassic.exe"), b"").unwrap();
        #[cfg(target_os = "macos")]
        {
            // the named app wins over an .app sorting before it
            std::fs::create_dir_all(dir.join("A Helper.app")).unwrap();
            std::fs::create_dir_all(dir.join("World of Warcraft Classic.app")).unwrap();
        }
        dir
    }

    #[test]
    fn another_game_is_found_in_its_own_folder_and_not_mistaken_for_forever() {
        let tmp = tempfile::tempdir().unwrap();
        let classic = install_cata(tmp.path());
        let root = classic.parent().unwrap();
        assert_eq!(resolve_game_dir(&s(root), &cata()), s(&classic));
        // WoW Forever is not installed there: the folder comes back as typed
        assert_eq!(resolve_game_dir(&s(root), &forever()), s(root));
        let forever_dir = install(tmp.path(), "_forever_");
        assert_eq!(resolve_game_dir(&s(root), &forever()), s(&forever_dir));
        assert_eq!(resolve_game_dir(&s(root), &cata()), s(&classic));
        #[cfg(not(target_os = "macos"))]
        {
            assert_eq!(game_binary(&classic, &cata()), classic.join("WowClassic.exe"));
            assert_eq!(resolve_game_dir(&s(&classic.join("WowClassic.exe")), &cata()), s(&classic));
            // Forever's Wow.exe is not Cataclysm Classic's executable
            assert_eq!(resolve_game_dir(&s(&forever_dir.join("Wow.exe")), &cata()), s(&forever_dir.join("Wow.exe")));
        }
        #[cfg(target_os = "macos")]
        assert_eq!(game_binary(&classic, &cata()), classic.join("World of Warcraft Classic.app"));
    }

    #[test]
    fn version_and_language_come_from_the_games_own_build_info_row() {
        let tmp = tempfile::tempdir().unwrap();
        let classic = install_cata(tmp.path());
        let forever_dir = install(tmp.path(), "_forever_");
        std::fs::write(
            classic.parent().unwrap().join(".build.info"),
            "Branch!STRING:0|Active!DEC:1|Version!STRING:0|Product!STRING:0|Tags!STRING:0\n\
             us|1|1.60.1.70790|wowf|Windows x86_64 US? deDE speech?:Windows x86_64 US? deDE text?\n\
             us|1|4.4.2.60895|wow_classic|Windows x86_64 US? frFR speech?:Windows x86_64 US? frFR text?\n",
        )
        .unwrap();
        assert_eq!(installed_version(&classic, &cata()).as_deref(), Some("4.4.2.60895"));
        assert_eq!(installed_version(&forever_dir, &forever()).as_deref(), Some("1.60.1.70790"));
        assert_eq!(installed_locale(&classic, &cata()).as_deref(), Some("frFR"));
        assert_eq!(installed_locale(&forever_dir, &forever()).as_deref(), Some("deDE"));
    }

    #[test]
    fn a_new_install_plays_forever_and_switching_games_follows_its_portal() {
        let defaults = Settings::default();
        assert_eq!(defaults.game, "forever");
        assert_eq!(defaults.server.portal, "trinity.actual.battle.net");
        // settings saved before games existed read as WoW Forever
        let old: Settings = serde_json::from_str(r#"{"gameDir":"","locale":"enUS"}"#).unwrap();
        assert_eq!(old.game, "forever");
        assert_eq!(old.client(), forever());
        // a game the launcher does not know (not offered, or not fetched yet) is found as WoW Forever
        let mut s = Settings { game: "not-offered".into(), ..Settings::default() };
        assert_eq!(s.client(), forever());
        s.server.portal = String::new();
        s.select_game("forever");
        assert_eq!(s.server.portal, "trinity.actual.battle.net");
    }

    /// settings.json as launcher 1.10.0 wrote it with a test realm added and selected: `server` held the built-in
    /// realm, `realms` every realm, `realm` the selected one.
    const SETTINGS_1_10_0: &str = r#"{
      "server": {"id": "forever", "name": "Forever", "portal": "trinity.actual.battle.net", "address": "203.0.113.7",
                 "bnetPort": 1119, "restPort": 8081, "worldPort": 8085, "publicKey": "AB", "regionGroup": 8,
                 "website": "https://play.example", "caCert": ""},
      "realms": [
        {"id": "forever", "name": "Forever", "portal": "trinity.actual.battle.net", "address": "203.0.113.7",
         "restPort": 8081, "website": "https://play.example", "caCert": ""},
        {"id": "local", "name": "Local", "portal": "trinity.actual.battle.net", "address": "127.0.0.1",
         "restPort": 18081, "website": "http://localhost:8088", "caCert": "-----BEGIN CERTIFICATE-----"}
      ],
      "realm": "local",
      "game": "forever", "gameDir": "", "locale": "enUS", "language": "fr", "gameAccount": "1#2"
    }"#;

    #[test]
    fn settings_from_1_10_0_play_on_the_built_in_server_and_forget_the_added_realms() {
        let tmp = tempfile::tempdir().unwrap();
        let path = tmp.path().join("settings.json");
        std::fs::write(&path, SETTINGS_1_10_0).unwrap();
        let s = read_settings(&path);
        let built_in = Server::default();
        assert_ne!(built_in.address, "203.0.113.7");
        assert_eq!(s.server.address, built_in.address, "neither the saved server nor the selected test realm is used");
        assert_eq!((s.server.rest_port, &s.server.website), (built_in.rest_port, &built_in.website));
        assert_eq!(s.server.portal, "trinity.actual.battle.net");
        // the rest of the player's settings survive
        assert_eq!((s.language.as_str(), s.game_account.as_str()), ("fr", "1#2"));
        // and what is saved next has no realm list left
        let saved = serde_json::to_value(&s).unwrap();
        for gone in ["realms", "realm"] {
            assert!(saved.get(gone).is_none(), "{gone} is still saved");
        }
        assert!(saved["server"].get("caCert").is_none() && saved["server"].get("id").is_none());
    }

    #[test]
    fn the_added_realms_logins_and_ca_copies_are_removed_and_the_one_login_stays() {
        let tmp = tempfile::tempdir().unwrap();
        let dir = tmp.path();
        let keep = ["session.json", "settings.json", "bots.json", "forever_root_ca.crt", "session-notes.txt", TEST_SESSION];
        let stale = ["session-local.json", "session-local-ptr-2.json", "realm-local_ca.crt", "realm_ca.crt"];
        for name in keep.iter().chain(&stale) {
            std::fs::write(dir.join(name), "x").unwrap();
        }
        std::fs::create_dir(dir.join("session-dir.json")).unwrap();
        forget_realm_files(dir);
        for name in keep {
            assert!(dir.join(name).exists(), "{name} was removed");
        }
        for name in stale {
            assert!(!dir.join(name).exists(), "{name} is still there");
        }
        assert!(dir.join("session-dir.json").is_dir(), "only files are removed");
        forget_realm_files(&dir.join("missing"));
    }

    #[test]
    fn the_ltr_login_is_never_the_builds_own_server() {
        // a launcher built for 127.0.0.1 (the LTR's own test launcher) has no second login there
        match Server::test_login() {
            Some(test) => {
                assert_ne!(test.address, Server::default().address);
                assert_eq!((test.portal, test.rest_port), (Server::default().portal, Server::default().rest_port));
            }
            None => assert_eq!(Server::default().address, "127.0.0.1"),
        }
    }

}

//! Settings (game folder, language, Linux runner...), server definition and the saved login session.

use crate::games::{self, Client, Game};
use serde::{Deserialize, Serialize};
use std::path::{Path, PathBuf};

/// Public half of the Ed25519 key built into stock TrinityCore (used by the forever branch too).
pub const STOCK_PUBLIC_KEY: &str = "02596F0D0C061A8B30745988FD72C59E29EC367FB0F341F28E0F08D037BAFC69";
/// Public certificate of the server's private CA (never the key).
pub const CA_PEM: &str = include_str!(concat!(env!("OUT_DIR"), "/forever_root_ca.crt"));

/// The id of the realm this launcher was built for (FOREVER_SERVER_ADDRESS...). It is always in the realm list and
/// cannot be removed; its login is kept in session.json as before realms existed.
pub const BUILTIN_REALM: &str = "forever";

/// A realm: one server (bnetserver, worldserver, website) the launcher can log in to and play on. The launcher
/// knows several (Settings::realms) and plays on one at a time (Settings::server), the way a test realm sits beside
/// the live one: the game reaches the portal through the hosts file and trusts the realm's CA, both of which only
/// one realm can own at once, so switching realms shows the PC checks again.
#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct Server {
    /// Stable id: `forever` for the built-in realm, a slug of the name for the others (also names its session file).
    pub id: String,
    pub name: String,
    /// Host name the client and the certificate use: the chosen game's portal unless the player changed it.
    pub portal: String,
    /// Where that host name really is (IP or DNS name of the server).
    pub address: String,
    pub bnet_port: u16,
    pub rest_port: u16,
    pub world_port: u16,
    pub public_key: String,
    pub region_group: u32,
    pub website: String,
    /// PEM text of this realm's CA certificate (public, never the key), for a realm whose certificates another CA
    /// signed (a local cluster with its own gen-certs.sh run); empty: the CA built into the launcher.
    pub ca_cert: String,
}

impl Server {
    /// The CA certificate this realm's bnetserver certificate chains to.
    pub fn ca_pem(&self) -> &str {
        if self.ca_cert.trim().is_empty() {
            CA_PEM
        } else {
            &self.ca_cert
        }
    }

    /// DER bytes of [`Server::ca_pem`] (empty when it is not a certificate, which every check then reports).
    pub fn ca_der(&self) -> Vec<u8> {
        pem_der(self.ca_pem()).unwrap_or_default()
    }
}

/// DER bytes of the first certificate in `pem`, or None when there is none or it is not base64 of a DER sequence.
pub fn pem_der(pem: &str) -> Option<Vec<u8>> {
    use base64::Engine;
    let body = pem.split("-----BEGIN CERTIFICATE-----").nth(1)?.split("-----END CERTIFICATE-----").next()?;
    let b64: String = body.chars().filter(|c| !c.is_whitespace()).collect();
    let der = base64::engine::general_purpose::STANDARD.decode(b64).ok()?;
    (der.first() == Some(&0x30) && der.len() > 64).then_some(der)
}

/// A realm id made from `name`: lowercase ASCII letters, digits and dashes (it names a file), never empty.
pub fn realm_slug(name: &str) -> String {
    let mut slug = String::new();
    for c in name.trim().chars() {
        if c.is_ascii_alphanumeric() {
            slug.push(c.to_ascii_lowercase());
        } else if !slug.ends_with('-') && !slug.is_empty() {
            slug.push('-');
        }
    }
    let slug = slug.trim_end_matches('-').chars().take(40).collect::<String>();
    if slug.is_empty() { "realm".into() } else { slug }
}

fn valid_realm_id(id: &str) -> bool {
    !id.is_empty() && id.len() <= 40 && id.chars().all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || c == '-')
}

/// A build-time setting (FOREVER_SERVER_ADDRESS...), set by GitHub Actions from the repository variables.
fn built_in(value: Option<&'static str>, default: &str) -> String {
    value.filter(|v| !v.trim().is_empty()).unwrap_or(default).trim().to_string()
}

/// Your server, from the FOREVER_SERVER_NAME / FOREVER_SERVER_ADDRESS / FOREVER_WEBSITE variables at build time.
/// Players can still change them in Settings > Server (advanced).
impl Default for Server {
    fn default() -> Self {
        Self {
            id: BUILTIN_REALM.into(),
            name: built_in(option_env!("FOREVER_SERVER_NAME"), "Forever"),
            portal: games::forever().client.portal,
            address: built_in(option_env!("FOREVER_SERVER_ADDRESS"), "127.0.0.1"),
            bnet_port: 1119,
            rest_port: 8081,
            world_port: 8085,
            public_key: STOCK_PUBLIC_KEY.into(),
            region_group: 8,
            website: built_in(option_env!("FOREVER_WEBSITE"), ""),
            ca_cert: String::new(),
        }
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
    /// The realm Play, the login, the website tabs and the PC checks use: one of `realms`, by its id.
    pub server: Server,
    /// Every realm the launcher knows, the built-in one first (see [`Settings::normalize`]).
    pub realms: Vec<Server>,
    /// The id of the realm in use, as saved. In settings.json `server` is always the built-in realm, so a launcher
    /// from before realms, reading the same file, keeps playing on it and can never write a test realm's address
    /// over it; this field says which realm a realm-aware launcher selects.
    pub realm: String,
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
}

impl Default for Settings {
    fn default() -> Self {
        Self {
            server: Server::default(),
            realms: vec![Server::default()],
            realm: BUILTIN_REALM.into(),
            game: games::DEFAULT_ID.into(),
            game_dir: String::new(),
            locale: String::new(),
            language: String::new(),
            linux: LinuxSettings::default(),
            hide_while_playing: false,
            game_account: String::new(),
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
}

pub const LOCALES: &[&str] = &["frFR", "enUS", "enGB", "deDE", "esES", "esMX", "itIT", "ptBR", "ruRU", "koKR", "zhCN", "zhTW"];

pub fn home() -> PathBuf {
    dirs::home_dir().unwrap_or_else(|| PathBuf::from("."))
}

pub fn config_dir() -> PathBuf {
    dirs::config_dir().unwrap_or_else(home).join("forever-launcher-app")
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
        let mut s: Settings = read_json(&config_dir().join("settings.json")).unwrap_or_default();
        if s.game.is_empty() {
            s.game = games::DEFAULT_ID.into();
        }
        s.from_disk();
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
        write_private(&config_dir().join("settings.json"), &serde_json::to_vec_pretty(&self.on_disk()).unwrap())
    }

    /// Settings as read from settings.json made whole: the realm list normalized and the saved realm selected.
    fn from_disk(&mut self) {
        // the realm in use, read before normalize() sets `realm` to `server` (the built-in realm on disk)
        let chosen = std::mem::take(&mut self.realm);
        self.normalize();
        if !chosen.is_empty() && chosen != self.server.id {
            self.select_realm(&chosen);
        }
    }

    /// What settings.json holds: `server` is the built-in realm whichever realm is in use (see `realm`).
    fn on_disk(&self) -> Settings {
        let mut file = self.clone();
        file.realm = self.server.id.clone();
        file.server = self.builtin_realm();
        file
    }

    /// Makes the realm list whole: every realm has a unique, file-safe id (a new one, sent with an empty id, gets a
    /// slug of its name); the active realm (`server`) is in the list as it is now; the built-in realm is there, first.
    /// It also points the saved login (Session) at the active realm.
    pub fn normalize(&mut self) {
        fn unique(realms: &[Server], base: &str) -> String {
            let mut id = base.to_string();
            let mut n = 2;
            while realms.iter().any(|r| r.id == id) {
                id = format!("{base}-{n}");
                n += 1;
            }
            id
        }
        let mut realms: Vec<Server> = Vec::new();
        for mut r in std::mem::take(&mut self.realms) {
            if !valid_realm_id(&r.id) || realms.iter().any(|x| x.id == r.id) {
                r.id = unique(&realms, &realm_slug(&r.name));
            }
            realms.push(r);
        }
        if !valid_realm_id(&self.server.id) {
            self.server.id = unique(&realms, &realm_slug(&self.server.name));
        }
        match realms.iter_mut().find(|r| r.id == self.server.id) {
            Some(r) => *r = self.server.clone(),
            None => realms.push(self.server.clone()),
        }
        match realms.iter().position(|r| r.id == BUILTIN_REALM) {
            Some(0) => {}
            Some(i) => {
                let builtin = realms.remove(i);
                realms.insert(0, builtin);
            }
            None => realms.insert(0, Server::default()),
        }
        self.realms = realms;
        self.realm = self.server.id.clone();
        set_active_realm(&self.server.id);
    }

    /// The realm the launcher was built for (also the one whose website offers launcher updates).
    pub fn builtin_realm(&self) -> Server {
        self.realms.iter().find(|r| r.id == BUILTIN_REALM).cloned().unwrap_or_default()
    }

    /// Plays on realm `id` from now on; false when there is no such realm.
    pub fn select_realm(&mut self, id: &str) -> bool {
        let Some(realm) = self.realms.iter().find(|r| r.id == id).cloned() else { return false };
        self.server = realm;
        self.normalize();
        true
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

    /// Switches to game `id`: its portal unless the player had set their own, and its game folder.
    pub fn select_game(&mut self, id: &str) {
        let before = self.game_def();
        self.game = id.to_string();
        let after = self.game_def();
        if self.server.portal.is_empty() || self.server.portal == before.client.portal {
            self.server.portal = after.client.portal.clone();
        }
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

/// The realm whose login Session reads and writes: each realm's bnetserver issues its own tokens.
static ACTIVE_REALM: std::sync::Mutex<String> = std::sync::Mutex::new(String::new());

/// The id of the realm the launcher plays on now.
pub fn active_realm() -> String {
    ACTIVE_REALM.lock().unwrap().clone()
}

fn set_active_realm(id: &str) {
    *ACTIVE_REALM.lock().unwrap() = id.to_string();
}

/// session.json for the built-in realm (where it was before realms), session-<id>.json for the others.
fn session_file_for(id: &str) -> PathBuf {
    if id.is_empty() || id == BUILTIN_REALM {
        config_dir().join("session.json")
    } else {
        config_dir().join(format!("session-{id}.json"))
    }
}

fn session_file() -> PathBuf {
    session_file_for(&ACTIVE_REALM.lock().unwrap())
}

impl Session {
    /// The active realm's login.
    pub fn load() -> Option<Self> {
        read_json::<Session>(&session_file()).filter(|s| !s.token.is_empty())
    }

    pub fn save(&self) -> std::io::Result<()> {
        write_private(&session_file(), &serde_json::to_vec(self).unwrap())
    }

    pub fn clear() {
        let _ = std::fs::remove_file(session_file());
    }

    /// Forgets the login of realm `id` (a realm being removed).
    pub fn clear_realm(id: &str) {
        let _ = std::fs::remove_file(session_file_for(id));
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
    fn a_new_install_plays_forever_and_switching_games_follows_the_portal_unless_set_by_hand() {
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
        s.server.portal = "my.portal.example".into();
        s.select_game("forever");
        assert_eq!(s.server.portal, "my.portal.example", "a portal set by hand stays");
        s.server.portal = String::new();
        s.select_game("forever");
        assert_eq!(s.server.portal, "trinity.actual.battle.net");
    }

    fn realm(id: &str, name: &str, address: &str) -> Server {
        Server { id: id.into(), name: name.into(), address: address.into(), ..Server::default() }
    }

    #[test]
    fn settings_from_before_realms_keep_their_server_as_the_built_in_realm() {
        let mut old: Settings = serde_json::from_str(r#"{"server":{"name":"Forever","address":"203.0.113.7","website":"https://play.example"}}"#).unwrap();
        old.normalize();
        assert_eq!(old.server.id, BUILTIN_REALM);
        assert_eq!(old.realms.len(), 1);
        assert_eq!(old.realms[0].address, "203.0.113.7", "the saved address is the built-in realm's");
        assert_eq!(session_file_for(&old.server.id), config_dir().join("session.json"), "its login stays where it was");
    }

    #[test]
    fn a_new_realm_gets_a_unique_file_safe_id_and_the_built_in_one_stays_first() {
        let mut s = Settings::default();
        s.server = realm("", "Local PTR", "127.0.0.1");
        s.normalize();
        assert_eq!(s.server.id, "local-ptr");
        assert_eq!(s.realms.iter().map(|r| r.id.as_str()).collect::<Vec<_>>(), [BUILTIN_REALM, "local-ptr"]);
        // a second realm named like the first, and one named like the built-in realm, do not replace them
        s.server = realm("", "Local PTR!", "127.0.0.2");
        s.normalize();
        s.server = realm("", "Forever", "127.0.0.3");
        s.normalize();
        assert_eq!(s.realms.iter().map(|r| r.id.as_str()).collect::<Vec<_>>(), [BUILTIN_REALM, "local-ptr", "local-ptr-2", "forever-2"]);
        assert_eq!(s.builtin_realm().address, Server::default().address);
        // an id that is not file-safe is replaced, so it can never name a path outside the config folder
        s.server = realm("../../evil", "x", "127.0.0.1");
        s.normalize();
        assert_eq!(s.server.id, "x");
        assert_eq!(session_file_for(&s.server.id), config_dir().join("session-x.json"));
    }

    #[test]
    fn switching_realms_keeps_each_realms_settings() {
        let mut s = Settings::default();
        s.server = realm("", "Local", "127.0.0.1");
        s.normalize();
        assert!(s.select_realm(BUILTIN_REALM));
        assert_eq!(s.server.address, Server::default().address);
        assert!(s.select_realm("local"));
        assert_eq!(s.server.address, "127.0.0.1");
        assert!(!s.select_realm("nope"));
        assert_eq!(s.server.id, "local");
        // the built-in realm cannot be removed: dropping it from the list brings it back
        s.realms.retain(|r| r.id != BUILTIN_REALM);
        s.normalize();
        assert_eq!(s.realms[0].id, BUILTIN_REALM);
    }

    #[test]
    fn a_realm_ca_is_its_own_or_the_built_in_one() {
        let mut r = Server::default();
        assert_eq!(r.ca_pem(), CA_PEM);
        assert!(pem_der(CA_PEM).is_some(), "the built-in CA reads");
        assert!(pem_der("not a certificate").is_none());
        assert!(pem_der("-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----").is_none());
        r.ca_cert = CA_PEM.replace('\n', "\r\n");
        assert_eq!(r.ca_der(), pem_der(CA_PEM).unwrap(), "CRLF line ends read the same");
        assert_eq!(realm_slug("  "), "realm");
        assert_eq!(realm_slug("PTR — Local (kind)"), "ptr-local-kind");
    }

    #[test]
    fn settings_json_keeps_the_built_in_realm_as_server_for_older_launchers() {
        let mut s = Settings::default();
        s.server = realm("", "Local", "127.0.0.1");
        s.normalize();
        let file = s.on_disk();
        assert_eq!(file.server.id, BUILTIN_REALM, "an older launcher reading `server` plays on the built-in realm");
        assert_eq!(file.server.address, Server::default().address);
        assert_eq!(file.realm, "local");
        // read back as a realm-aware launcher does (Settings::load without the game lookup)
        let mut back: Settings = serde_json::from_slice(&serde_json::to_vec(&file).unwrap()).unwrap();
        back.from_disk();
        assert_eq!((back.server.id.as_str(), back.server.address.as_str()), ("local", "127.0.0.1"));
        assert_eq!(back.builtin_realm().address, Server::default().address, "the built-in realm is untouched");
        // what an older launcher writes back (no realms, no realm) reads as the built-in realm, unharmed
        let mut old: Settings = serde_json::from_value(serde_json::json!({"server": serde_json::to_value(&file.server).unwrap()})).unwrap();
        old.normalize();
        assert_eq!(old.server.id, BUILTIN_REALM);
        assert_eq!(old.server.address, Server::default().address);
    }
}

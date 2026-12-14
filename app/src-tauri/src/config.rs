//! Settings (game folder, language, Linux runner...), server definition and the saved login session.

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
    /// Host name the client and the certificate use.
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
/// Players can still change them in Settings > Server (advanced).
impl Default for Server {
    fn default() -> Self {
        Self {
            name: built_in(option_env!("FOREVER_SERVER_NAME"), "Forever"),
            portal: "trinity.actual.battle.net".into(),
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

#[derive(Clone, Debug, Default, Serialize, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct Settings {
    pub server: Server,
    /// The game folder: `_forever_` (Wow.exe) since client 70790, `_classic_beta_` (WowB.exe) before; on macOS the
    /// folder holding the game .app.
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
        s.game_dir = resolve_game_dir(&s.game_dir);
        // An empty folder, or a saved one where the game is not (moved, or a wrong pick before this fix): look again,
        // and keep what was saved when nothing is found, so the settings still show it.
        if s.game_dir.is_empty() || !game_binary(Path::new(&s.game_dir)).exists() {
            if let Some(found) = detect_game_dir() {
                s.game_dir = found;
            }
        }
        if s.locale.is_empty() {
            s.locale = installed_locale(Path::new(&s.game_dir)).unwrap_or_else(|| "enUS".into());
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

    /// Wow.exe / WowB.exe (Windows, Linux/Wine) or the game .app (macOS).
    pub fn exe(&self) -> PathBuf {
        game_binary(Path::new(&self.game_dir))
    }

    pub fn game_found(&self) -> bool {
        !self.game_dir.is_empty() && self.exe().exists()
    }
}

impl Session {
    pub fn load() -> Option<Self> {
        read_json::<Session>(&config_dir().join("session.json")).filter(|s| !s.token.is_empty())
    }

    pub fn save(&self) -> std::io::Result<()> {
        write_private(&config_dir().join("session.json"), &serde_json::to_vec(self).unwrap())
    }

    pub fn clear() {
        let _ = std::fs::remove_file(config_dir().join("session.json"));
    }
}

/// Battle.net products of the Forever client: `wowf` since 1.60.1.70790 (`_forever_`), `wow_classic_beta` before.
const PRODUCTS: [&str; 2] = ["wowf", "wow_classic_beta"];

/// Game executables (Windows, Linux/Wine), newest layout first.
pub const CLIENT_EXES: [&str; 2] = ["Wow.exe", "WowB.exe"];

/// Game folders under "World of Warcraft", newest layout first.
const GAME_DIRS: [&str; 2] = ["_forever_", "_classic_beta_"];

fn is_forever_row(line: &str) -> bool {
    line.split('|').any(|f| PRODUCTS.contains(&f))
}

/// Language the client was installed with, from the Tags column of .build.info next to the game folder.
pub fn installed_locale(game_dir: &Path) -> Option<String> {
    let info = std::fs::read_to_string(game_dir.parent()?.join(".build.info")).ok()?;
    let line = info.lines().find(|l| is_forever_row(l))?;
    LOCALES.iter().find(|l| line.contains(&format!("{l} text"))).map(|l| l.to_string())
}

/// Full client version (e.g. 1.60.1.70450), from the Version column of .build.info next to the game folder.
pub fn installed_version(game_dir: &Path) -> Option<String> {
    let info = std::fs::read_to_string(game_dir.parent()?.join(".build.info")).ok()?;
    let mut lines = info.lines();
    let header: Vec<&str> = lines.next()?.split('|').map(|c| c.split('!').next().unwrap_or("")).collect();
    let version = header.iter().position(|c| *c == "Version")?;
    let product = header.iter().position(|c| *c == "Product")?;
    lines
        .map(|l| l.split('|').collect::<Vec<_>>())
        .find(|row| row.get(product).is_some_and(|p| PRODUCTS.contains(p)))
        .and_then(|row| row.get(version).map(|v| v.to_string()))
        .filter(|v| !v.is_empty())
}

#[cfg(not(target_os = "macos"))]
fn game_binary(dir: &Path) -> PathBuf {
    CLIENT_EXES
        .iter()
        .map(|exe| dir.join(exe))
        .find(|p| p.exists())
        .unwrap_or_else(|| dir.join(CLIENT_EXES[0]))
}

/// Re-signed copy of the game app that the launcher starts on macOS (see macos.rs), next to the original.
#[cfg(target_os = "macos")]
pub const MAC_COPY_NAME: &str = "World of Warcraft Forever.app";

/// The first .app in the folder (the Classic beta app name is not fixed), other than the launcher's copy.
#[cfg(target_os = "macos")]
fn game_binary(dir: &Path) -> PathBuf {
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

/// The game folder for what the player typed or picked: the `_forever_` folder itself, the "World of Warcraft"
/// folder above it (the install location Battle.net shows), or Wow.exe / WowB.exe. Quotes and spaces around a pasted
/// path are dropped. A path where no game is found comes back as typed, so the settings still show it.
pub fn resolve_game_dir(input: &str) -> String {
    let typed = input.trim().trim_matches('"').trim();
    if typed.is_empty() {
        return String::new();
    }
    let path = Path::new(typed);
    let is_exe = path
        .file_name()
        .map(|n| n.to_string_lossy().to_ascii_lowercase())
        .is_some_and(|n| CLIENT_EXES.iter().any(|e| e.to_ascii_lowercase() == n));
    if is_exe && path.is_file() {
        if let Some(parent) = path.parent() {
            return parent.to_string_lossy().into_owned();
        }
    }
    // The game folders below come first: on macOS the "World of Warcraft" folder holds other apps than the game.
    for d in GAME_DIRS {
        let child = path.join(d);
        if game_binary(&child).exists() {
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

fn detect_game_dir() -> Option<String> {
    let mut candidates: Vec<PathBuf> = Vec::new();
    #[cfg(windows)]
    {
        // Where Battle.net itself installed the game, which can be any folder the player chose.
        let program_data = std::env::var_os("ProgramData").map(PathBuf::from).unwrap_or_else(|| PathBuf::from("C:\\ProgramData"));
        if let Ok(db) = std::fs::read(program_data.join("Battle.net").join("Agent").join("product.db")) {
            for root in product_db_paths(&db) {
                let root = PathBuf::from(root);
                for d in GAME_DIRS {
                    candidates.push(root.join(d));
                }
                candidates.push(root);
            }
        }
        // Battle.net's usual places, on every drive.
        for letter in 'C'..='Z' {
            let drive = format!("{letter}:\\");
            for base in ["Program Files (x86)", "Program Files", "", "Games", "Battle.net"] {
                for d in GAME_DIRS {
                    candidates.push(Path::new(&drive).join(base).join("World of Warcraft").join(d));
                }
            }
        }
    }
    #[cfg(target_os = "macos")]
    for root in ["/Applications/World of Warcraft", &home().join("Applications/World of Warcraft").to_string_lossy()] {
        for d in GAME_DIRS {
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
                            if CLIENT_EXES.iter().any(|e| lower.ends_with(&format!("/{}", e.to_ascii_lowercase()))) {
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
            for d in GAME_DIRS {
                candidates.push(home().join(base).join(d));
            }
        }
    }
    candidates.into_iter().find(|p| game_binary(p).exists()).map(|p| p.to_string_lossy().into_owned())
}

#[cfg(test)]
mod tests {
    use super::*;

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
        assert_eq!(resolve_game_dir(&s(root)), s(&game));
        let sep = std::path::MAIN_SEPARATOR;
        assert_eq!(resolve_game_dir(&format!("{}{sep}", s(root))), s(&game));
        assert_eq!(resolve_game_dir(&format!("  \"{}\" ", s(root))), s(&game));
    }

    #[test]
    fn the_game_folder_itself_is_kept() {
        let tmp = tempfile::tempdir().unwrap();
        let game = install(tmp.path(), "_forever_");
        assert_eq!(resolve_game_dir(&s(&game)), s(&game));
    }

    #[test]
    fn the_older_classic_beta_layout_resolves_too() {
        let tmp = tempfile::tempdir().unwrap();
        let game = install(tmp.path(), "_classic_beta_");
        assert_eq!(resolve_game_dir(&s(game.parent().unwrap())), s(&game));
    }

    #[cfg(not(target_os = "macos"))]
    #[test]
    fn the_exe_itself_resolves_to_its_folder() {
        let tmp = tempfile::tempdir().unwrap();
        let game = install(tmp.path(), "_forever_");
        assert_eq!(resolve_game_dir(&s(&game.join("Wow.exe"))), s(&game));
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
        assert_eq!(resolve_game_dir(&s(tmp.path())), s(tmp.path()));
        assert_eq!(resolve_game_dir("   "), "");
    }
}

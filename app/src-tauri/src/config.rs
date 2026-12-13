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

/// The settings file's format. Since 2 the file keeps only the server fields a player changed; the rest come from
/// the running build every time, so a new launcher that moves the server (or its website) reaches players who
/// saved their settings with an older one.
pub const SETTINGS_VERSION: u32 = 2;

#[derive(Clone, Debug, Default, Serialize, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct Settings {
    /// [`SETTINGS_VERSION`] of the file; 0 for a file written before it existed.
    pub version: u32,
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
    /// Settings from the file's JSON. A file from before [`SETTINGS_VERSION`] 2 saved every server field as the
    /// build that wrote it had them, so none of them is known to be the player's choice: they are replaced by this
    /// build's, except a website this build has none for.
    pub fn from_file(value: serde_json::Value) -> Self {
        Self::from_file_with(value, Server::default())
    }

    fn from_file_with(value: serde_json::Value, built_in: Server) -> Self {
        let mut s: Settings = serde_json::from_value(value).unwrap_or_default();
        if s.version < SETTINGS_VERSION {
            let saved_website = std::mem::take(&mut s.server.website);
            s.server = built_in;
            if s.server.website.is_empty() {
                s.server.website = saved_website;
            }
        }
        s.version = SETTINGS_VERSION;
        s
    }

    /// The file's JSON: the server fields equal to this build's are left out, so they follow the build.
    pub fn to_file(&self) -> serde_json::Value {
        let mut value = serde_json::to_value(Settings { version: SETTINGS_VERSION, ..self.clone() }).unwrap();
        let built_in = serde_json::to_value(Server::default()).unwrap();
        if let (Some(server), Some(built_in)) = (value.get_mut("server").and_then(|s| s.as_object_mut()), built_in.as_object()) {
            server.retain(|k, v| built_in.get(k) != Some(v));
        }
        value
    }

    pub fn load() -> Self {
        let mut s = read_json::<serde_json::Value>(&config_dir().join("settings.json")).map(Self::from_file).unwrap_or_default();
        if s.game_dir.is_empty() {
            s.game_dir = detect_game_dir().unwrap_or_default();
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
        write_private(&config_dir().join("settings.json"), &serde_json::to_vec_pretty(&self.to_file()).unwrap())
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

fn detect_game_dir() -> Option<String> {
    let mut candidates: Vec<PathBuf> = Vec::new();
    #[cfg(windows)]
    for root in ["C:\\Program Files (x86)", "C:\\Program Files", "D:\\", "D:\\Games", "E:\\", "E:\\Games"] {
        for d in GAME_DIRS {
            candidates.push(Path::new(root).join("World of Warcraft").join(d));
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
    use serde_json::json;

    fn built_in(website: &str) -> Server {
        Server { website: website.into(), address: "play.example.test".into(), ..Server::default() }
    }

    #[test]
    fn unchanged_server_fields_are_not_written() {
        let file = Settings::default().to_file();
        assert_eq!(file["version"], SETTINGS_VERSION);
        assert_eq!(file["server"], json!({}));
    }

    #[test]
    fn a_players_own_server_fields_survive() {
        let mut s = Settings::default();
        s.server.address = "10.0.0.5".into();
        let file = s.to_file();
        assert_eq!(file["server"], json!({"address": "10.0.0.5"}));
        let back = Settings::from_file(file);
        assert_eq!(back.server.address, "10.0.0.5");
        assert_eq!(back.server.website, Server::default().website);
        assert_eq!(back.server.bnet_port, 1119);
    }

    #[test]
    fn an_old_file_takes_this_builds_server() {
        // written by a launcher built for the server's previous address and website
        let old = json!({"server": {"name": "Forever", "address": "203.0.113.9", "website": "http://old.example.test",
                                    "bnetPort": 1119}, "gameDir": "/games/_forever_", "locale": "frFR"});
        let s = Settings::from_file_with(old.clone(), built_in("http://new.example.test"));
        assert_eq!(s.server.address, "play.example.test");
        assert_eq!(s.server.website, "http://new.example.test");
        assert_eq!((s.game_dir.as_str(), s.locale.as_str()), ("/games/_forever_", "frFR"));
        assert_eq!(s.version, SETTINGS_VERSION);
        // a build with no website of its own keeps the one the player had
        assert_eq!(Settings::from_file_with(old, built_in("")).server.website, "http://old.example.test");
    }

    #[test]
    fn a_current_file_is_not_migrated() {
        let file = json!({"version": SETTINGS_VERSION, "server": {"address": "10.0.0.5"}});
        assert_eq!(Settings::from_file_with(file, built_in("http://new.example.test")).server.address, "10.0.0.5");
    }
}

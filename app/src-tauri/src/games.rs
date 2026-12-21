//! The games the server offers (WoW Forever, later a Cataclysm Classic realm...) and how the launcher finds each
//! one's client: the Battle.net product rows of .build.info, the game folders, the executables, the macOS app and the
//! portal. The list is the website's `/api/games` (`web/internal/games`), with only its enabled games kept; the
//! built-in WoW Forever definition is used whenever the website has none, cannot be reached or sends nothing usable.
//! The last list fetched is kept in `games.json` beside the settings, so the next start knows the player's game
//! before the website answers.

use serde::{Deserialize, Serialize};
use std::sync::RwLock;
use std::time::Duration;

/// The game a fresh install plays, and the one used when the chosen game is no longer offered.
pub const DEFAULT_ID: &str = "forever";

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Client {
    /// Battle.net products in the Product column of .build.info, newest layout first.
    pub products: Vec<String>,
    /// Game folders under "World of Warcraft", newest layout first.
    pub game_dirs: Vec<String>,
    /// Game executables (Windows, Linux/Wine), newest layout first.
    pub exes: Vec<String>,
    /// macOS: the game's .app in its folder; without it, the first .app there.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub mac_app: Option<String>,
    /// The client build the server expects, when it is pinned.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub build: Option<u32>,
    /// Host name the client and the server's certificate use.
    pub portal: String,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Game {
    pub id: String,
    pub name: String,
    #[serde(default)]
    pub flavor: String,
    #[serde(default)]
    pub enabled: bool,
    #[serde(default)]
    pub realms: Vec<String>,
    pub client: Client,
}

fn strings(list: &[&str]) -> Vec<String> {
    list.iter().map(|s| s.to_string()).collect()
}

/// WoW Forever (client 1.60.1): `wowf` / `_forever_` / Wow.exe (Wow-ARM64.exe on Windows on Arm) since 70790, `wow_classic_beta` / `_classic_beta_` /
/// WowB.exe before. The same entry as the website's built-in list.
pub fn forever() -> Game {
    Game {
        id: DEFAULT_ID.into(),
        name: "WoW Forever".into(),
        flavor: "forever".into(),
        enabled: true,
        realms: strings(&["forever"]),
        client: Client {
            products: strings(&["wowf", "wow_classic_beta"]),
            game_dirs: strings(&["_forever_", "_classic_beta_"]),
            exes: strings(&["Wow.exe", "Wow-ARM64.exe", "WowB.exe"]),
            mac_app: None,
            build: None,
            portal: "trinity.actual.battle.net".into(),
        },
    }
}

/// A file or folder name the launcher joins to a path: no separators, no parent reference.
fn plain_name(name: &str) -> bool {
    !name.trim().is_empty() && !name.contains(['/', '\\']) && name != "." && name != ".."
}

impl Game {
    fn usable(&self) -> bool {
        let c = &self.client;
        let filled = |list: &[String]| !list.is_empty() && list.iter().all(|s| !s.trim().is_empty());
        !self.id.trim().is_empty()
            && !self.name.trim().is_empty()
            && filled(&c.products)
            && filled(&c.game_dirs)
            && filled(&c.exes)
            && !c.portal.trim().is_empty()
            && c.game_dirs.iter().chain(&c.exes).chain(&c.mac_app).all(|n| plain_name(n))
    }
}

/// The enabled, usable games of a `/api/games` answer, one per id; the built-in list when that leaves none.
/// Entries are read one by one, so one the launcher cannot read does not lose the others.
pub fn enabled(answer: &serde_json::Value) -> Vec<Game> {
    let mut games: Vec<Game> = Vec::new();
    for entry in answer.as_array().into_iter().flatten() {
        let Ok(game) = serde_json::from_value::<Game>(entry.clone()) else { continue };
        if game.enabled && game.usable() && !games.iter().any(|g| g.id == game.id) {
            games.push(game);
        }
    }
    if games.is_empty() {
        vec![forever()]
    } else {
        games
    }
}

/// The games this launcher knows; empty until a list is loaded, which reads as the built-in one.
static KNOWN: RwLock<Vec<Game>> = RwLock::new(Vec::new());

pub fn known() -> Vec<Game> {
    let list = KNOWN.read().unwrap().clone();
    if list.is_empty() {
        vec![forever()]
    } else {
        list
    }
}

fn set_known(list: Vec<Game>) {
    *KNOWN.write().unwrap() = list;
}

/// The game `id` among the known ones; the default game, else the first known, when it is not offered (any more).
pub fn get(id: &str) -> Game {
    let list = known();
    list.iter()
        .find(|g| g.id == id)
        .or_else(|| list.iter().find(|g| g.id == DEFAULT_ID))
        .or_else(|| list.first())
        .cloned()
        .unwrap_or_else(forever)
}

/// Every known game's executables (the patcher looks for any of them among the running processes).
pub fn known_exes() -> Vec<String> {
    let mut exes: Vec<String> = Vec::new();
    for game in known() {
        for exe in game.client.exes {
            if !exes.iter().any(|e| e.eq_ignore_ascii_case(&exe)) {
                exes.push(exe);
            }
        }
    }
    exes
}

fn cache_path() -> std::path::PathBuf {
    crate::config::config_dir().join("games.json")
}

/// At start: the list fetched last time, so the chosen game is known before the website answers.
pub fn load_cache() {
    if let Some(answer) = std::fs::read(cache_path()).ok().and_then(|b| serde_json::from_slice(&b).ok()) {
        set_known(enabled(&answer));
    }
}

/// The website's games (enabled ones only), remembered for the next start. Without a website, or when it cannot be
/// reached or answers with something else than a list, the built-in list; nothing is remembered then, so a website
/// that is down for a moment does not lose a list it served before.
pub async fn fetch(website: &str) -> Vec<Game> {
    let base = website.trim_end_matches('/');
    let answer: Option<serde_json::Value> = async {
        if base.is_empty() {
            return None;
        }
        let client = reqwest::Client::builder().timeout(Duration::from_secs(6)).build().ok()?;
        let res = client.get(format!("{base}/api/games")).send().await.ok()?;
        if !res.status().is_success() {
            return None;
        }
        res.json::<serde_json::Value>().await.ok().filter(|v| v.is_array())
    }
    .await;
    let Some(answer) = answer else {
        return vec![forever()];
    };
    let list = enabled(&answer);
    if let Ok(bytes) = serde_json::to_vec(&list) {
        let _ = std::fs::create_dir_all(crate::config::config_dir());
        let _ = std::fs::write(cache_path(), bytes);
    }
    set_known(list.clone());
    list
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    /// The deploy repository's `website/games.json`.
    fn deploy_file(cata_enabled: bool) -> serde_json::Value {
        json!([
            {"id":"forever","name":"WoW Forever","flavor":"forever","enabled":true,"realms":["forever"],
             "client":{"products":["wowf","wow_classic_beta"],"gameDirs":["_forever_","_classic_beta_"],"exes":["Wow.exe","Wow-ARM64.exe","WowB.exe"],"portal":"trinity.actual.battle.net"}},
            {"id":"cata-classic","name":"Cataclysm Classic","flavor":"cata-classic","enabled":cata_enabled,"realms":["classic"],
             "client":{"products":["wow_classic"],"gameDirs":["_classic_"],"exes":["WowClassic.exe"],"macApp":"World of Warcraft Classic.app","build":60895,"portal":"trinity.actual.battle.net"}}
        ])
    }

    #[test]
    fn the_built_in_game_is_the_deploy_files_forever_entry() {
        assert_eq!(serde_json::to_value(forever()).unwrap(), deploy_file(false)[0]);
    }

    #[test]
    fn only_enabled_games_are_kept() {
        assert_eq!(enabled(&deploy_file(false)), vec![forever()]);
        let both = enabled(&deploy_file(true));
        assert_eq!(both.iter().map(|g| g.id.as_str()).collect::<Vec<_>>(), ["forever", "cata-classic"]);
        let cata = &both[1].client;
        assert_eq!(cata.mac_app.as_deref(), Some("World of Warcraft Classic.app"));
        assert_eq!(cata.build, Some(60895));
        assert_eq!(cata.exes, ["WowClassic.exe"]);
    }

    #[test]
    fn no_usable_game_falls_back_to_the_built_in_one() {
        assert_eq!(enabled(&json!([])), vec![forever()]);
        assert_eq!(enabled(&json!({"games": []})), vec![forever()]);
        assert_eq!(enabled(&json!(null)), vec![forever()]);
        let mut only_cata = deploy_file(true);
        only_cata.as_array_mut().unwrap().remove(0);
        only_cata[0]["enabled"] = json!(false);
        assert_eq!(enabled(&only_cata), vec![forever()]);
    }

    #[test]
    fn a_broken_entry_is_dropped_and_the_others_kept() {
        let cata = deploy_file(true)[1].clone();
        let broken = |path: &[&str], value: serde_json::Value| {
            let mut e = cata.clone();
            let mut at = &mut e;
            for p in &path[..path.len() - 1] {
                at = &mut at[*p];
            }
            at[path[path.len() - 1]] = value;
            e
        };
        let bad = [
            json!("cata"),
            json!({"id": "x"}),
            broken(&["id"], json!("")),
            broken(&["enabled"], json!("yes")),
            broken(&["client", "products"], json!([])),
            broken(&["client", "gameDirs"], json!(["../elsewhere"])),
            broken(&["client", "exes"], json!(["bin\\Wow.exe"])),
            broken(&["client", "macApp"], json!("..")),
            broken(&["client", "portal"], json!(" ")),
            broken(&["client", "build"], json!(-1)),
        ];
        let mut answer: Vec<serde_json::Value> = bad.to_vec();
        answer.push(cata.clone());
        let games = enabled(&json!(answer));
        assert_eq!(games.len(), 1);
        assert_eq!(games[0].id, "cata-classic");
    }

    #[test]
    fn a_repeated_id_keeps_the_first() {
        let mut list = deploy_file(false);
        let mut twin = list[0].clone();
        twin["name"] = json!("Twin");
        list.as_array_mut().unwrap().push(twin);
        assert_eq!(enabled(&list), vec![forever()]);
    }

    // KNOWN is global: one test sets it and puts the built-in list back, so the others never see another list.
    #[test]
    fn get_falls_back_to_the_default_game_and_exes_cover_every_known_game() {
        assert_eq!(get("cata-classic"), forever(), "a game the launcher does not know is the default one");
        assert_eq!(known_exes(), ["Wow.exe", "Wow-ARM64.exe", "WowB.exe"]);
        set_known(enabled(&deploy_file(true)));
        assert_eq!(get("cata-classic").name, "Cataclysm Classic");
        assert_eq!(get("gone").id, DEFAULT_ID);
        assert_eq!(known_exes(), ["Wow.exe", "Wow-ARM64.exe", "WowB.exe", "WowClassic.exe"]);
        let mut only_cata = deploy_file(true);
        only_cata.as_array_mut().unwrap().remove(0);
        set_known(enabled(&only_cata));
        assert_eq!(get("forever").id, "cata-classic", "without the default game, the first known one");
        set_known(Vec::new());
        assert_eq!(known(), vec![forever()]);
    }
}

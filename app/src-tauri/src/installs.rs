//! A realm's own install of the game: a second game folder beside the one Battle.net installed, made from it, so a test
//! realm has its own addons, settings and key bindings. The game data (`Data`, some 50 GB) is the same for both: the
//! client finds it in the folder above. Nothing is downloaded; Battle.net updates its own folder, and the copy is
//! refreshed from it when that has changed.
//!
//! Only a folder carrying `MARK` is ever changed or removed here: never the original, nor one made by someone else.

use crate::config::{self, Settings};
use crate::i18n::{t, tf};
use serde::{Deserialize, Serialize};
use std::fs;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::UNIX_EPOCH;

/// The file that says a folder is one of these installs, of which realm, and what it was made from.
const MARK: &str = ".launcher-install.json";
/// The player's own: copied only on request when installing, and never touched by an update.
const PLAYERS: &[&str] = &["WTF", "Interface"];
/// Made by the game as it runs, or by this launcher (macOS: the re-signed app, made again in each folder).
const LEFT_OUT: &[&str] = &["Cache", "Errors", "Logs", "Screenshots", "World of Warcraft Forever.app", ".forever-copy.tmp", MARK];

#[derive(Serialize, Deserialize)]
struct Mark {
    realm: u32,
    /// `stamp` of the original when the copy was last made; empty while it is being made.
    stamp: String,
}

fn mark(dir: &Path) -> Option<Mark> {
    serde_json::from_slice(&fs::read(dir.join(MARK)).ok()?).ok()
}

fn write_mark(dir: &Path, realm: u32, stamp: &str) -> Result<(), String> {
    let text = serde_json::to_vec(&Mark { realm, stamp: stamp.into() }).unwrap();
    fs::write(dir.join(MARK), text).map_err(|e| at(dir, e))
}

fn at(path: &Path, e: impl std::fmt::Display) -> String {
    format!("{} : {e}", path.display())
}

/// Where what the launcher keeps about a game folder goes: "" for Battle.net's, "-<folder>" for a realm's own.
pub fn suffix(dir: &Path) -> String {
    match (dir.join(MARK).exists(), dir.file_name()) {
        (true, Some(name)) => format!("-{}", name.to_string_lossy().trim_matches('_')),
        _ => String::new(),
    }
}

/// How a realm is played.
#[derive(Clone, Copy, Debug, PartialEq, Serialize)]
#[serde(rename_all = "camelCase")]
pub enum Status {
    Ready,
    /// Not installed yet (or its folder is gone).
    Missing,
    /// Battle.net updated the game since the copy was made.
    Update,
}

/// The original's build, as the copy remembers it: its version, and the size and date of its program, which change last.
fn stamp(settings: &Settings) -> String {
    let dir = Path::new(&settings.game_dir);
    let version = config::installed_version(dir, &settings.client()).unwrap_or_default();
    let exe = settings.exe();
    #[cfg(target_os = "macos")]
    let exe = fs::read_dir(exe.join("Contents/MacOS")).ok().and_then(|d| d.flatten().map(|e| e.path()).max_by_key(|p| p.metadata().map_or(0, |m| m.len()))).unwrap_or(exe);
    let (len, date) = fs::metadata(&exe)
        .map(|m| (m.len(), m.modified().ok().and_then(|t| t.duration_since(UNIX_EPOCH).ok()).map_or(0, |d| d.as_secs())))
        .unwrap_or_default();
    format!("{version}|{len}|{date}")
}

/// The realm's own folder, when it has one and it is still beside the game. With nothing recorded for the realm (another
/// launcher, or a test build with settings of its own, made it), a folder beside the game marked for that realm is it.
fn own_dir(settings: &Settings, realm: u32) -> Option<PathBuf> {
    let root = Path::new(&settings.game_dir).parent()?;
    let ours = |dir: &Path| dir.parent() == Some(root) && mark(dir).is_some_and(|m| m.realm == realm);
    match settings.installs.get(&realm) {
        Some(d) if d.is_empty() => None,
        Some(d) => Some(PathBuf::from(d)).filter(|dir| ours(dir)),
        None => entries(root).ok()?.into_iter().map(|(_, dir)| dir).find(|dir| dir.is_dir() && ours(dir)),
    }
}

/// `first`: the login's first realm, which plays from Battle.net's folder and needs no install.
pub fn status(settings: &Settings, realm: u32, first: u32) -> Status {
    if realm == first {
        return Status::Ready;
    }
    match settings.installs.get(&realm) {
        Some(d) if d.is_empty() => Status::Ready,
        _ => match own_dir(settings, realm) {
            Some(dir) if mark(&dir).is_some_and(|m| m.stamp == stamp(settings)) => Status::Ready,
            Some(_) => Status::Update,
            None => Status::Missing,
        },
    }
}

/// The settings to play `realm` with: the same, in the realm's own folder when it has one.
pub fn settings_for(settings: &Settings, realm: u32) -> Settings {
    let mut s = settings.clone();
    if let Some(dir) = own_dir(settings, realm) {
        s.game_dir = dir.to_string_lossy().into_owned();
    }
    s
}

/// The folder `realm` would get: `_forever_ltr_` beside `_forever_`.
fn destination(settings: &Settings, realm: u32, name: &str) -> Result<PathBuf, String> {
    if let Some(dir) = own_dir(settings, realm) {
        return Ok(dir);
    }
    let base = Path::new(&settings.game_dir);
    let (Some(root), Some(folder)) = (base.parent(), base.file_name()) else { return Err(t("game_not_found").into()) };
    let folder = folder.to_string_lossy().trim_matches('_').to_string();
    let slug: String = name.to_lowercase().chars().filter(char::is_ascii_alphanumeric).take(24).collect();
    let free = |dir: &PathBuf| fs::symlink_metadata(dir).is_err() || mark(dir).is_some_and(|m| m.realm == realm);
    [format!("_{folder}_{slug}_"), format!("_{folder}_{slug}{realm}_")]
        .iter()
        .filter(|_| !slug.is_empty())
        .chain([&format!("_{folder}_{realm}_")])
        .map(|n| root.join(n))
        .find(free)
        .ok_or_else(|| tf("install_exists", &[&root.display()]))
}

fn entries(dir: &Path) -> Result<Vec<(String, PathBuf)>, String> {
    let mut list: Vec<_> = fs::read_dir(dir).map_err(|e| at(dir, e))?.flatten().map(|e| (e.file_name().to_string_lossy().into_owned(), e.path())).collect();
    list.sort();
    Ok(list)
}

/// What is copied from the original: the game itself, or the player's own addons and settings.
fn parts(base: &Path, players: bool) -> Result<Vec<(String, PathBuf)>, String> {
    Ok(entries(base)?.into_iter().filter(|(n, _)| !LEFT_OUT.contains(&n.as_str()) && PLAYERS.contains(&n.as_str()) == players).collect())
}

fn size(path: &Path) -> u64 {
    match fs::symlink_metadata(path) {
        Ok(m) if m.is_dir() => fs::read_dir(path).map_or(0, |d| d.flatten().map(|e| size(&e.path())).sum()),
        Ok(m) => m.len(),
        Err(_) => 0,
    }
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Info {
    /// The folder the realm would get (or has).
    dir: String,
    game_bytes: u64,
    /// The player's addons and settings, copied on request.
    players_bytes: u64,
}

pub fn info(settings: &Settings, realm: u32, name: &str) -> Result<Info, String> {
    let base = Path::new(&settings.game_dir);
    let sum = |players| parts(base, players).map(|p| p.iter().map(|(_, p)| size(p)).sum());
    Ok(Info { dir: destination(settings, realm, name)?.to_string_lossy().into_owned(), game_bytes: sum(false)?, players_bytes: sum(true)? })
}

/// Copies a file or a folder. A link stays a link (an addon's, to where it is developed). `fs::copy` makes a clone where the file
/// system can (APFS, Btrfs), which takes no space until one of the two changes.
fn copy(from: &Path, to: &Path, stop: &AtomicBool, done: &mut impl FnMut(u64)) -> Result<(), String> {
    if stop.load(Ordering::SeqCst) {
        return Err(t("install_stopped").into());
    }
    let kind = fs::symlink_metadata(from).map_err(|e| at(from, e))?;
    #[cfg(unix)]
    if kind.is_symlink() {
        let target = fs::read_link(from).map_err(|e| at(from, e))?;
        return std::os::unix::fs::symlink(target, to).map_err(|e| at(to, e));
    }
    if kind.is_dir() || (kind.is_symlink() && from.is_dir()) {
        fs::create_dir(to).map_err(|e| at(to, e))?;
        for (name, path) in entries(from)? {
            copy(&path, &to.join(name), stop, done)?;
        }
        return Ok(());
    }
    done(fs::copy(from, to).map_err(|e| at(from, e))?);
    Ok(())
}

fn remove(path: &Path) -> Result<(), String> {
    match fs::symlink_metadata(path) {
        Ok(m) if m.is_dir() => fs::remove_dir_all(path).map_err(|e| at(path, e)),
        Ok(_) => fs::remove_file(path).map_err(|e| at(path, e)),
        Err(_) => Ok(()),
    }
}

/// Makes the realm's folder, or brings it up to date (then the player's files in it stay). The copy is made aside and put in
/// place at the end, so one that stops half way leaves what was there. Returns the folder.
pub fn install(settings: &Settings, realm: u32, name: &str, players: bool, stop: &AtomicBool, mut progress: impl FnMut(u64, u64)) -> Result<PathBuf, String> {
    if !settings.game_found() {
        return Err(t("game_not_found").into());
    }
    let base = Path::new(&settings.game_dir);
    let dir = destination(settings, realm, name)?;
    let existed = dir.exists();
    let mut list = parts(base, false)?;
    if players && !existed {
        list.extend(parts(base, true)?);
    }
    let total = list.iter().map(|(_, p)| size(p)).sum::<u64>();
    let made_from = stamp(settings);

    let aside = dir.with_file_name(format!("{}.new", dir.file_name().unwrap_or_default().to_string_lossy()));
    if fs::symlink_metadata(&aside).is_ok() {
        if mark(&aside).is_none() {
            return Err(tf("install_exists", &[&aside.display()]));
        }
        remove(&aside)?;
    }
    fs::create_dir(&aside).map_err(|e| at(&aside, e))?;
    write_mark(&aside, realm, "")?;
    let mut copied = 0;
    let made = list.iter().try_for_each(|(n, path)| {
        copy(path, &aside.join(n), stop, &mut |bytes| {
            copied += bytes;
            progress(copied, total);
        })
    });
    if let Err(e) = made {
        let _ = remove(&aside);
        return Err(e);
    }
    if existed {
        write_mark(&dir, realm, "")?; // out of date until every part is in place
        for (n, _) in &list {
            remove(&dir.join(n))?;
            fs::rename(aside.join(n), dir.join(n)).map_err(|e| at(&dir.join(n), e))?;
        }
        remove(&aside)?;
    } else {
        fs::rename(&aside, &dir).map_err(|e| at(&dir, e))?;
    }
    write_mark(&dir, realm, &made_from)?;
    Ok(dir)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn write(path: PathBuf, text: &str) {
        fs::create_dir_all(path.parent().unwrap()).unwrap();
        fs::write(path, text).unwrap();
    }

    /// A "World of Warcraft" folder with the game in `_forever_`, as Battle.net leaves it.
    fn game(root: &Path, version: &str) -> Settings {
        let base = root.join("_forever_");
        write(root.join(".build.info"), &format!("Version!STRING:0|Product!STRING:0\n{version}|wowf\n"));
        for exe in ["Wow.exe", "World of Warcraft.app/Contents/MacOS/World of Warcraft"] {
            write(base.join(exe), version);
        }
        write(base.join(".flavor.info"), "wowf");
        write(base.join("WTF/Config.wtf"), "mine");
        write(base.join("Interface/AddOns/Mine/Mine.toc"), "mine");
        write(base.join("Logs/Client.log"), "log");
        write(base.join("World of Warcraft Forever.app/x"), "re-signed");
        Settings { game_dir: base.to_string_lossy().into_owned(), ..Settings::default() }
    }

    fn go(s: &mut Settings, players: bool) -> Result<PathBuf, String> {
        let dir = install(s, 74, "LTR", players, &AtomicBool::new(false), |_, _| {})?;
        s.installs.insert(74, dir.to_string_lossy().into_owned());
        Ok(dir)
    }

    #[test]
    fn a_realm_gets_its_own_folder_and_the_original_is_left_alone() {
        let tmp = tempfile::tempdir().unwrap();
        let mut s = game(tmp.path(), "1.60.1.1");
        assert_eq!(status(&s, 70, 70), Status::Ready, "the first realm plays from Battle.net's folder");
        assert_eq!(status(&s, 74, 70), Status::Missing);
        assert_eq!(settings_for(&s, 74).game_dir, s.game_dir);
        let dir = go(&mut s, false).unwrap();
        assert_eq!(dir, tmp.path().join("_forever_ltr_"));
        assert_eq!(status(&s, 74, 70), Status::Ready);
        assert_eq!(settings_for(&s, 74).game_dir, dir.to_string_lossy());
        assert_eq!(settings_for(&s, 70).game_dir, s.game_dir);
        assert!(settings_for(&s, 74).game_found() && dir.join(".flavor.info").exists());
        for absent in ["WTF", "Interface", "Logs", "World of Warcraft Forever.app"] {
            assert!(!dir.join(absent).exists(), "{absent} was copied");
            assert!(Path::new(&s.game_dir).join(absent).exists());
        }
        assert!(!tmp.path().join("_forever_ltr_.new").exists());
        assert_eq!((suffix(&dir).as_str(), suffix(Path::new(&s.game_dir)).as_str()), ("-forever_ltr", ""));
    }

    #[test]
    fn a_folder_another_launcher_made_for_the_realm_is_used() {
        let tmp = tempfile::tempdir().unwrap();
        let mut s = game(tmp.path(), "1.60.1.1");
        let dir = go(&mut s, false).unwrap();
        let fresh = Settings { game_dir: s.game_dir.clone(), ..Settings::default() };
        assert_eq!(status(&fresh, 74, 70), Status::Ready, "nothing recorded, but the folder is marked for realm 74");
        assert_eq!(settings_for(&fresh, 74).game_dir, dir.to_string_lossy());
        assert_eq!(status(&fresh, 75, 70), Status::Missing, "another realm's folder is not this one's");
        let mut shared = fresh.clone();
        shared.installs.insert(74, String::new());
        assert_eq!(settings_for(&shared, 74).game_dir, s.game_dir, "a realm set to share the first folder keeps sharing it");
    }

    #[test]
    fn the_players_addons_and_settings_are_copied_on_request() {
        let tmp = tempfile::tempdir().unwrap();
        let mut s = game(tmp.path(), "1.60.1.1");
        #[cfg(unix)]
        std::os::unix::fs::symlink("/nowhere", Path::new(&s.game_dir).join("Interface/AddOns/Linked")).unwrap();
        let dir = go(&mut s, true).unwrap();
        assert_eq!(fs::read_to_string(dir.join("WTF/Config.wtf")).unwrap(), "mine");
        assert!(dir.join("Interface/AddOns/Mine/Mine.toc").exists());
        #[cfg(unix)]
        assert_eq!(fs::read_link(dir.join("Interface/AddOns/Linked")).unwrap(), Path::new("/nowhere"));
    }

    #[test]
    fn a_game_update_refreshes_the_copy_and_keeps_its_settings() {
        let tmp = tempfile::tempdir().unwrap();
        let mut s = game(tmp.path(), "1.60.1.1");
        let dir = go(&mut s, true).unwrap();
        write(dir.join("WTF/Config.wtf"), "the realm's");
        game(tmp.path(), "1.60.1.22");
        assert_eq!(status(&s, 74, 70), Status::Update);
        assert_eq!(go(&mut s, true).unwrap(), dir);
        assert_eq!(status(&s, 74, 70), Status::Ready);
        assert_eq!(fs::read_to_string(dir.join("Wow.exe")).unwrap(), "1.60.1.22");
        assert_eq!(fs::read_to_string(dir.join("WTF/Config.wtf")).unwrap(), "the realm's");
    }

    #[test]
    fn a_stopped_copy_leaves_nothing_and_a_stopped_update_leaves_the_copy() {
        let tmp = tempfile::tempdir().unwrap();
        let mut s = game(tmp.path(), "1.60.1.1");
        let stopped = AtomicBool::new(true);
        assert!(install(&s, 74, "LTR", true, &stopped, |_, _| {}).is_err());
        let names: Vec<String> = entries(tmp.path()).unwrap().into_iter().map(|(n, _)| n).collect();
        assert_eq!(names, [".build.info", "_forever_"]);
        let dir = go(&mut s, true).unwrap();
        game(tmp.path(), "1.60.1.22");
        assert!(install(&s, 74, "LTR", true, &stopped, |_, _| {}).is_err());
        assert_eq!(fs::read_to_string(dir.join("Wow.exe")).unwrap(), "1.60.1.1");
        assert_eq!(status(&s, 74, 70), Status::Update);
    }

    #[test]
    fn a_folder_it_did_not_make_is_never_used() {
        let tmp = tempfile::tempdir().unwrap();
        let mut s = game(tmp.path(), "1.60.1.1");
        write(tmp.path().join("_forever_ltr_/theirs"), "theirs");
        s.installs.insert(74, tmp.path().join("_forever_ltr_").to_string_lossy().into_owned());
        assert_eq!(status(&s, 74, 70), Status::Missing);
        assert_eq!(go(&mut s, false).unwrap(), tmp.path().join("_forever_ltr74_"));
        assert_eq!(fs::read_to_string(tmp.path().join("_forever_ltr_/theirs")).unwrap(), "theirs");
        // and "the same as the first realm" needs no folder
        s.installs.insert(74, String::new());
        assert_eq!((status(&s, 74, 70), settings_for(&s, 74).game_dir), (Status::Ready, s.game_dir.clone()));
    }
}

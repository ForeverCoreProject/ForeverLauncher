//! The Addons tab: browse the server's addon catalog, install, update and remove addons in the game's
//! `Interface/AddOns` folder.
//!
//! The catalog is the website's `/api/addons` (as the news are `/api/news`): addons the server ships itself
//! (Overseer, Passport, ForeverBinds...) that public addon sites won't host. Each entry names the zip, its
//! SHA-256 and the top-level folders it installs.
//!
//! Safety rules, all enforced here rather than trusted from the catalog:
//! - the download must match the catalog's SHA-256 and stay under [`MAX_DOWNLOAD`];
//! - every path in the zip must be relative, without `..`, not a symlink, and inside one of the entry's
//!   declared folders; the archive is refused otherwise (and capped in size and file count);
//! - the new copy is unpacked beside AddOns first and swapped in folder by folder, the old one restored on failure;
//! - a folder that is a symlink (a developer's linked checkout) is never replaced or removed.

use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use std::collections::BTreeMap;
use std::fs;
use std::io::Read;
use std::path::{Component, Path, PathBuf};
use std::time::Duration;

/// Largest zip the launcher will download.
pub const MAX_DOWNLOAD: u64 = 160 * 1024 * 1024; // Questie, GW2 UI and Musician are 85-100 MB
/// Largest total unpacked size and file count accepted from one zip (a zip bomb stops here).
const MAX_UNPACKED: u64 = 512 * 1024 * 1024;
const MAX_FILES: usize = 20_000;

/// One addon of the catalog.
#[derive(Clone, Debug, Serialize, Deserialize, PartialEq)]
#[serde(rename_all = "camelCase")]
pub struct CatalogEntry {
    pub id: String,
    pub name: String,
    #[serde(default)]
    pub author: String,
    #[serde(default)]
    pub summary: String,
    #[serde(default)]
    pub description: String,
    pub version: String,
    /// Empty only for an entry that isn't installable (CurseForge: the author allows no outside downloads).
    #[serde(default)]
    pub download: String,
    /// The zip's SHA-256 (the server's own addons) ...
    #[serde(default)]
    pub sha256: String,
    /// ... or its SHA-1 (CurseForge publishes SHA-1 and MD5). One of the two is required.
    #[serde(default)]
    pub sha1: String,
    #[serde(default)]
    pub size: u64,
    #[serde(default)]
    pub icon: String,
    #[serde(default)]
    pub homepage: String,
    #[serde(default)]
    pub tags: Vec<String>,
    /// Top-level folders the zip installs into AddOns (usually one, named like the addon).
    pub folders: Vec<String>,
    /// Shown first on Discover.
    #[serde(default)]
    pub featured: bool,
    /// Release notes for the detail page (plain text: blank lines, "# " headings, "- " bullets).
    #[serde(default)]
    pub changelog: String,
    /// When the zip was published (YYYY-MM-DD).
    #[serde(default)]
    pub updated: String,
    /// "server" (the server's own catalog) or "curseforge".
    #[serde(default)]
    pub source: String,
    /// False when the launcher may only link to the addon (no download allowed).
    #[serde(default = "yes")]
    pub installable: bool,
    #[serde(default)]
    pub downloads: u64,
    /// Preview images for the detail page's Gallery (README images, CurseForge screenshots, meta.json).
    #[serde(default)]
    pub screenshots: Vec<Screenshot>,
    /// The GitHub repository ("owner/name") the addon is released from, for a GitHub-sourced entry: the launcher
    /// asks it for the latest release itself (`addon_releases`), so a new release shows without waiting for the website.
    #[serde(default)]
    pub repo: String,
    /// With `repo`: the name prefix of this addon's zip, when the repository releases several addons at once.
    #[serde(default)]
    pub asset: String,
    /// The website pins this entry to one release (`"tag"` in its `sources.json`): the entry's version is the one
    /// offered, and the launcher does not look past it for a newer release. A website that predates pins never sends
    /// it, so its entries follow the latest release as before.
    #[serde(default)]
    pub pinned: bool,
}

/// One preview image: the full-size `url`, an optional smaller `thumb`, and a caption.
#[derive(Clone, Debug, Serialize, Deserialize, PartialEq, Default)]
#[serde(rename_all = "camelCase")]
pub struct Screenshot {
    pub url: String,
    #[serde(default)]
    pub thumb: String,
    #[serde(default)]
    pub title: String,
}

/// Most screenshots kept per addon.
const MAX_SCREENSHOTS: usize = 8;

fn yes() -> bool {
    true
}

/// An addon folder found in AddOns.
#[derive(Clone, Debug, Serialize, PartialEq)]
#[serde(rename_all = "camelCase")]
pub struct Installed {
    pub folder: String,
    pub title: String,
    pub version: String,
    pub notes: String,
    pub author: String,
    /// The folder is a symlink (a linked development checkout): shown, never replaced or removed.
    pub linked: bool,
}

/// What a `.toc` file says about its addon.
#[derive(Debug, Default, PartialEq)]
pub struct Toc {
    pub title: String,
    pub version: String,
    pub notes: String,
    pub author: String,
}

/// The AddOns folder of a game folder (`_forever_`).
pub fn addons_dir(game_dir: &Path) -> PathBuf {
    game_dir.join("Interface").join("AddOns")
}

/// Remove WoW color codes (`|cffRRGGBB`, `|r`) from a TOC title.
fn strip_colors(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    let mut chars = s.chars().peekable();
    while let Some(c) = chars.next() {
        if c == '|' {
            match chars.peek() {
                Some('c') | Some('C') => {
                    chars.next();
                    for _ in 0..8 {
                        chars.next();
                    }
                    continue;
                }
                Some('r') | Some('R') => {
                    chars.next();
                    continue;
                }
                _ => {}
            }
        }
        out.push(c);
    }
    out.trim().to_string()
}

pub fn parse_toc(text: &str) -> Toc {
    let mut toc = Toc::default();
    for line in text.lines() {
        let Some(rest) = line.trim_start_matches('\u{feff}').strip_prefix("##") else { continue };
        let Some((key, value)) = rest.split_once(':') else { continue };
        let value = value.trim();
        match key.trim().to_ascii_lowercase().as_str() {
            "title" => toc.title = strip_colors(value),
            "version" => toc.version = value.to_string(),
            "notes" => toc.notes = strip_colors(value),
            "author" => toc.author = value.to_string(),
            _ => {}
        }
    }
    toc
}

/// A folder name the catalog may name: a plain name, no separators, no `..`, nothing hidden.
pub fn safe_folder_name(s: &str) -> bool {
    !s.is_empty()
        && s.len() <= 64
        && !s.starts_with('.')
        && s.chars().all(|c| c.is_ascii_alphanumeric() || matches!(c, '_' | '-' | '!' | '.' | ' '))
        && s != ".."
}

/// The `.toc` that describes `folder`: `<folder>.toc` first, else any `.toc` in it (flavor-suffixed names).
fn find_toc(folder: &Path, name: &str) -> Option<PathBuf> {
    let exact = folder.join(format!("{name}.toc"));
    if exact.is_file() {
        return Some(exact);
    }
    let mut tocs: Vec<PathBuf> = fs::read_dir(folder)
        .ok()?
        .filter_map(|e| e.ok().map(|e| e.path()))
        .filter(|p| p.extension().is_some_and(|x| x.eq_ignore_ascii_case("toc")))
        .collect();
    tocs.sort();
    tocs.into_iter().next()
}

/// Every addon in AddOns, sorted by folder name.
pub fn scan_installed(dir: &Path) -> Vec<Installed> {
    let Ok(entries) = fs::read_dir(dir) else { return Vec::new() };
    let mut out = Vec::new();
    for entry in entries.flatten() {
        let path = entry.path();
        let name = entry.file_name().to_string_lossy().to_string();
        if name.starts_with('.') || !path.is_dir() {
            continue;
        }
        let linked = fs::symlink_metadata(&path).map(|m| m.file_type().is_symlink()).unwrap_or(false);
        let Some(toc_path) = find_toc(&path, &name) else { continue };
        let toc = fs::read_to_string(&toc_path).map(|t| parse_toc(&t)).unwrap_or_default();
        out.push(Installed {
            title: if toc.title.is_empty() { name.clone() } else { toc.title },
            folder: name,
            version: toc.version,
            notes: toc.notes,
            author: toc.author,
            linked,
        });
    }
    out.sort_by(|a, b| a.folder.to_lowercase().cmp(&b.folder.to_lowercase()));
    out
}

/// Check a catalog entry's own fields (the server is trusted to list addons, not to name paths).
pub fn validate_entry(e: &CatalogEntry) -> Result<(), String> {
    if !safe_folder_name(&e.id) {
        return Err(format!("bad addon id {:?}", e.id));
    }
    if e.folders.is_empty() || !e.folders.iter().all(|f| safe_folder_name(f)) {
        return Err(format!("{}: bad folder list", e.id));
    }
    let hex = |s: &str, n: usize| s.len() == n && s.chars().all(|c| c.is_ascii_hexdigit());
    if !(hex(&e.sha256, 64) || hex(&e.sha1, 40)) {
        return Err(format!("{}: no valid checksum", e.id));
    }
    if e.installable && !(e.download.starts_with("https://") || e.download.starts_with("http://")) {
        return Err(format!("{}: bad download URL", e.id));
    }
    Ok(())
}

/// The catalog of `website`. Entries that fail validation are dropped; relative URLs are made absolute.
pub async fn fetch_catalog(website: &str) -> Result<Vec<CatalogEntry>, String> {
    let base = website.trim_end_matches('/');
    if base.is_empty() {
        return Err("no website set for this server".into());
    }
    let client = reqwest::Client::builder().timeout(Duration::from_secs(10)).build().map_err(|e| e.to_string())?;
    let res = client.get(format!("{base}/api/addons")).send().await.map_err(|e| e.to_string())?;
    if !res.status().is_success() {
        return Err(format!("the website answered {}", res.status().as_u16()));
    }
    let raw: Vec<CatalogEntry> = res.json().await.map_err(|_| "the addon list could not be read".to_string())?;
    Ok(absolutize(base, raw))
}

/// GET `<website><path>` with query `params`, as JSON. The website keeps the CurseForge key; the launcher never sees it.
async fn get_json<T: serde::de::DeserializeOwned>(website: &str, path: &str, params: &[(&str, &str)]) -> Result<T, String> {
    let base = website.trim_end_matches('/');
    if base.is_empty() {
        return Err("no website set for this server".into());
    }
    let client = reqwest::Client::builder().timeout(Duration::from_secs(20)).build().map_err(|e| e.to_string())?;
    let res = client.get(format!("{base}{path}")).query(params).send().await.map_err(|e| e.to_string())?;
    let status = res.status();
    if !status.is_success() {
        let msg = res.json::<serde_json::Value>().await.ok().and_then(|v| v["error"].as_str().map(String::from));
        return Err(msg.unwrap_or_else(|| format!("the website answered {}", status.as_u16())));
    }
    res.json().await.map_err(|_| "the website's answer could not be read".to_string())
}

/// Whether the website has CurseForge set up.
pub async fn curseforge_enabled(website: &str) -> bool {
    get_json::<serde_json::Value>(website, "/api/curseforge/status", &[]).await.map(|v| v["enabled"] == true).unwrap_or(false)
}

pub async fn curseforge_search(website: &str, query: &str, sort: &str) -> Result<Vec<CatalogEntry>, String> {
    let raw = get_json(website, "/api/curseforge/search", &[("q", query), ("sort", sort)]).await?;
    Ok(absolutize(website.trim_end_matches('/'), raw))
}

pub async fn curseforge_featured(website: &str) -> Result<Vec<CatalogEntry>, String> {
    let raw = get_json(website, "/api/curseforge/featured", &[]).await?;
    Ok(absolutize(website.trim_end_matches('/'), raw))
}

/// `cf-<modId>` -> the mod id; None for any other id.
pub fn curseforge_id(id: &str) -> Option<u64> {
    id.strip_prefix("cf-").and_then(|n| n.parse().ok())
}

/// One CurseForge addon, with its description and changelog, fresh from the website.
pub async fn curseforge_mod(website: &str, id: &str) -> Result<CatalogEntry, String> {
    let mod_id = curseforge_id(id).ok_or("not a CurseForge addon")?;
    let raw: CatalogEntry = get_json(website, &format!("/api/curseforge/mod/{mod_id}"), &[]).await?;
    absolutize(website.trim_end_matches('/'), vec![raw]).into_iter().next().ok_or_else(|| "the website sent an unusable addon".to_string())
}

fn absolutize(base: &str, raw: Vec<CatalogEntry>) -> Vec<CatalogEntry> {
    raw.into_iter()
        .map(|mut e| {
            for link in [&mut e.download, &mut e.icon, &mut e.homepage] {
                if link.starts_with('/') {
                    *link = format!("{base}{link}");
                }
            }
            e.screenshots = screenshots(base, std::mem::take(&mut e.screenshots));
            e
        })
        .filter(|e| validate_entry(e).is_ok())
        .collect()
}

/// The screenshots worth showing: https images, or images on the server's own website (its relative links made
/// absolute); anything else (another plain-http host, a data: or file: URL) is dropped, and at most MAX_SCREENSHOTS.
fn screenshots(base: &str, raw: Vec<Screenshot>) -> Vec<Screenshot> {
    let fix = |link: &str| -> Option<String> {
        let link = link.trim();
        let abs = if link.starts_with('/') && !link.starts_with("//") { format!("{base}{link}") } else { link.to_string() };
        let ok = abs.starts_with("https://") || (!base.is_empty() && abs.starts_with(&format!("{base}/")));
        (ok && abs.len() <= 1000).then_some(abs)
    };
    raw.into_iter()
        .filter_map(|s| {
            let url = fix(&s.url)?;
            let thumb = if s.thumb.is_empty() { String::new() } else { fix(&s.thumb).unwrap_or_default() };
            Some(Screenshot { url, thumb, title: s.title.chars().take(120).collect() })
        })
        .take(MAX_SCREENSHOTS)
        .collect()
}

/// Check a download against the entry's checksum: SHA-256 when it has one, else SHA-1.
pub fn verify_hash(bytes: &[u8], e: &CatalogEntry) -> Result<(), String> {
    if !e.sha256.is_empty() {
        return verify_sha256(bytes, &e.sha256);
    }
    use sha1::Digest as _;
    let got = hex::encode(sha1::Sha1::digest(bytes));
    if !e.sha1.is_empty() && got.eq_ignore_ascii_case(&e.sha1) {
        Ok(())
    } else {
        Err("the download doesn't match the catalog's checksum".into())
    }
}

pub fn verify_sha256(bytes: &[u8], expected: &str) -> Result<(), String> {
    let got = hex::encode(Sha256::digest(bytes));
    if got.eq_ignore_ascii_case(expected) {
        Ok(())
    } else {
        Err("the download doesn't match the catalog's checksum".into())
    }
}

/// Download an addon's zip, capped at [`MAX_DOWNLOAD`], and check its SHA-256.
pub async fn download(entry: &CatalogEntry) -> Result<Vec<u8>, String> {
    if !entry.installable {
        return Err("this addon can only be downloaded from its own page".into());
    }
    let client = reqwest::Client::builder().timeout(Duration::from_secs(120)).build().map_err(|e| e.to_string())?;
    let mut res = client.get(&entry.download).send().await.map_err(|e| e.to_string())?;
    if !res.status().is_success() {
        return Err(format!("the download answered {}", res.status().as_u16()));
    }
    let mut bytes = Vec::new();
    while let Some(chunk) = res.chunk().await.map_err(|e| e.to_string())? {
        bytes.extend_from_slice(&chunk);
        if bytes.len() as u64 > MAX_DOWNLOAD {
            return Err("the download is too large".into());
        }
    }
    verify_hash(&bytes, entry)?;
    Ok(bytes)
}

fn is_linked(path: &Path) -> bool {
    fs::symlink_metadata(path).map(|m| m.file_type().is_symlink()).unwrap_or(false)
}

/// Unpack `zip` into a staging folder beside `dir`, then swap the entry's folders into `dir`.
pub fn install_zip(zip: &[u8], entry: &CatalogEntry, dir: &Path) -> Result<(), String> {
    validate_entry(entry)?;
    if !entry.installable {
        return Err("this addon can only be downloaded from its own page".into());
    }
    fs::create_dir_all(dir).map_err(|e| e.to_string())?;
    for f in &entry.folders {
        if is_linked(&dir.join(f)) {
            return Err(format!("{f} is a linked development folder; it was left as it is"));
        }
    }
    let parent = dir.parent().ok_or("the AddOns folder has no parent")?;
    let staging = parent.join(format!(".forever-addon-{}-{}", entry.id, std::process::id()));
    let _ = fs::remove_dir_all(&staging);
    fs::create_dir_all(&staging).map_err(|e| e.to_string())?;
    let result = unpack(zip, entry, &staging).and_then(|_| swap_in(entry, &staging, dir));
    let _ = fs::remove_dir_all(&staging);
    result
}

fn unpack(zip: &[u8], entry: &CatalogEntry, staging: &Path) -> Result<(), String> {
    let mut archive = zip::ZipArchive::new(std::io::Cursor::new(zip)).map_err(|_| "the download isn't a valid zip".to_string())?;
    if archive.len() > MAX_FILES {
        return Err("the zip has too many files".into());
    }
    let mut total: u64 = 0;
    for i in 0..archive.len() {
        let mut file = archive.by_index(i).map_err(|e| e.to_string())?;
        if file.is_symlink() {
            return Err(format!("the zip contains a link ({}); refused", file.name()));
        }
        let rel = file
            .enclosed_name()
            .filter(|p| p.components().all(|c| matches!(c, Component::Normal(_))))
            .ok_or_else(|| format!("the zip contains an unsafe path ({}); refused", file.name()))?;
        let top = rel.components().next().map(|c| c.as_os_str().to_string_lossy().to_string()).unwrap_or_default();
        if !entry.folders.contains(&top) {
            return Err(format!("the zip contains {top}, which the catalog doesn't list; refused"));
        }
        let out = staging.join(&rel);
        if file.is_dir() {
            fs::create_dir_all(&out).map_err(|e| e.to_string())?;
            continue;
        }
        total += file.size();
        if total > MAX_UNPACKED {
            return Err("the zip unpacks too large".into());
        }
        if let Some(p) = out.parent() {
            fs::create_dir_all(p).map_err(|e| e.to_string())?;
        }
        let mut data = Vec::with_capacity(file.size().min(16 * 1024 * 1024) as usize);
        file.by_ref().take(MAX_UNPACKED).read_to_end(&mut data).map_err(|e| e.to_string())?;
        fs::write(&out, data).map_err(|e| e.to_string())?;
    }
    for f in &entry.folders {
        if !staging.join(f).is_dir() {
            return Err(format!("the zip doesn't contain {f}"));
        }
    }
    Ok(())
}

/// Move each staged folder into place. An existing copy is moved aside first and put back if anything fails.
fn swap_in(entry: &CatalogEntry, staging: &Path, dir: &Path) -> Result<(), String> {
    let mut moved: Vec<(PathBuf, Option<PathBuf>)> = Vec::new(); // (target, backup)
    let rollback = |moved: &Vec<(PathBuf, Option<PathBuf>)>| {
        for (target, backup) in moved.iter().rev() {
            let _ = fs::remove_dir_all(target);
            if let Some(b) = backup {
                let _ = fs::rename(b, target);
            }
        }
    };
    for f in &entry.folders {
        let target = dir.join(f);
        let backup = if target.exists() {
            let b = dir.join(format!(".{f}.old-{}", std::process::id()));
            let _ = fs::remove_dir_all(&b);
            if let Err(e) = fs::rename(&target, &b) {
                rollback(&moved);
                return Err(format!("{f} couldn't be replaced (is the game running?): {e}"));
            }
            Some(b)
        } else {
            None
        };
        if let Err(e) = fs::rename(staging.join(f), &target) {
            if let Some(b) = &backup {
                let _ = fs::rename(b, &target);
            }
            rollback(&moved);
            return Err(format!("{f} couldn't be installed: {e}"));
        }
        moved.push((target, backup));
    }
    for (_, backup) in moved {
        if let Some(b) = backup {
            let _ = fs::remove_dir_all(b);
        }
    }
    Ok(())
}

/// Remove an addon's folders. Linked development folders are refused.
pub fn remove(entry: &CatalogEntry, dir: &Path) -> Result<(), String> {
    validate_entry(entry)?;
    for f in &entry.folders {
        if is_linked(&dir.join(f)) {
            return Err(format!("{f} is a linked development folder; remove the link yourself"));
        }
    }
    for f in &entry.folders {
        let p = dir.join(f);
        if p.exists() {
            fs::remove_dir_all(&p).map_err(|e| format!("{f} couldn't be removed: {e}"))?;
        }
    }
    Ok(())
}

/// Versions of what the launcher installed, kept in the launcher's config folder (`addons.json`).
#[derive(Default, Serialize, Deserialize)]
pub struct Manifest {
    pub installed: BTreeMap<String, String>,
}

impl Manifest {
    /// One per game folder: a realm's own install (installs.rs) has its own addons.
    fn path(game_dir: &Path) -> PathBuf {
        crate::config::config_dir().join(format!("addons{}.json", crate::installs::suffix(game_dir)))
    }
    pub fn exists(game_dir: &Path) -> bool {
        Self::path(game_dir).exists()
    }
    pub fn load(game_dir: &Path) -> Self {
        fs::read_to_string(Self::path(game_dir)).ok().and_then(|t| serde_json::from_str(&t).ok()).unwrap_or_default()
    }
    pub fn save(&self, game_dir: &Path) -> std::io::Result<()> {
        fs::create_dir_all(crate::config::config_dir())?;
        fs::write(Self::path(game_dir), serde_json::to_string_pretty(self).unwrap_or_default())
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Write;

    fn entry(folders: &[&str]) -> CatalogEntry {
        CatalogEntry {
            id: "Overseer".into(),
            name: "Overseer".into(),
            author: String::new(),
            summary: String::new(),
            description: String::new(),
            version: "1.0.0".into(),
            download: "https://example.test/Overseer.zip".into(),
            sha256: "0".repeat(64),
            sha1: String::new(),
            size: 0,
            icon: String::new(),
            homepage: String::new(),
            tags: vec![],
            folders: folders.iter().map(|s| s.to_string()).collect(),
            featured: false,
            changelog: String::new(),
            updated: String::new(),
            source: String::new(),
            installable: true,
            downloads: 0,
            screenshots: Vec::new(),
            repo: String::new(),
            asset: String::new(),
            pinned: false,
        }
    }

    /// A zip of (path, contents); a path ending in '/' is a directory.
    fn make_zip(files: &[(&str, &str)]) -> Vec<u8> {
        let mut buf = std::io::Cursor::new(Vec::new());
        {
            let mut z = zip::ZipWriter::new(&mut buf);
            let opts = zip::write::SimpleFileOptions::default().compression_method(zip::CompressionMethod::Stored);
            for (path, body) in files {
                if path.ends_with('/') {
                    z.add_directory(*path, opts).unwrap();
                } else {
                    z.start_file(*path, opts).unwrap();
                    z.write_all(body.as_bytes()).unwrap();
                }
            }
            z.finish().unwrap();
        }
        buf.into_inner()
    }

    #[test]
    fn toc_fields_and_colors() {
        let toc = parse_toc("\u{feff}## Interface: 16001\n## Title: |cffFFD700Overseer|r |cff888888GM Tools|r\n## Version: 0.0.0-dev\n## Notes: Hi\n## Author: blairham\nCore.lua\n");
        assert_eq!(toc.title, "Overseer GM Tools");
        assert_eq!(toc.version, "0.0.0-dev");
        assert_eq!(toc.notes, "Hi");
        assert_eq!(toc.author, "blairham");
    }

    #[test]
    fn folder_names() {
        for ok in ["Overseer", "!BugGrabber", "Bagnon_Config", "LFG - How It Should Be", "Prat-3.0"] {
            assert!(safe_folder_name(ok), "{ok}");
        }
        for bad in ["", "..", ".hidden", "a/b", "a\\b", "C:", "x\0"] {
            assert!(!safe_folder_name(bad), "{bad:?}");
        }
    }

    #[test]
    fn screenshots_https_or_the_servers_own_and_at_most_eight() {
        let shot = |url: &str, thumb: &str| Screenshot { url: url.into(), thumb: thumb.into(), title: "t".into() };
        let base = "http://forever.test";
        let got = screenshots(base, vec![
            shot("/addons/a.png", "/addons/a-small.png"),
            shot("https://i.imgur.com/b.png", "http://elsewhere.test/t.png"),
            shot("http://elsewhere.test/c.png", ""),
            shot("//evil.test/d.png", ""),
            shot("data:image/png;base64,AAAA", ""),
            shot("file:///etc/passwd", ""),
        ]);
        assert_eq!(got.iter().map(|s| s.url.as_str()).collect::<Vec<_>>(), ["http://forever.test/addons/a.png", "https://i.imgur.com/b.png"]);
        assert_eq!(got[0].thumb, "http://forever.test/addons/a-small.png");
        assert_eq!(got[1].thumb, "", "a thumbnail on another plain-http host is dropped, the image kept");
        let many = (0..20).map(|i| shot(&format!("https://i.imgur.com/{i}.png"), "")).collect();
        assert_eq!(screenshots(base, many).len(), MAX_SCREENSHOTS);
    }

    #[test]
    fn catalog_validation_and_relative_links() {
        let mut e = entry(&["Overseer"]);
        e.download = "/addons/Overseer.zip".into();
        e.icon = "/addons/overseer.png".into();
        let mut bad = entry(&["../evil"]);
        bad.id = "Evil".into();
        let out = absolutize("https://forever.test", vec![e, bad]);
        assert_eq!(out.len(), 1, "an entry naming an unsafe folder is dropped");
        assert_eq!(out[0].download, "https://forever.test/addons/Overseer.zip");
        assert_eq!(out[0].icon, "https://forever.test/addons/overseer.png");
    }

    #[test]
    fn checksum() {
        let body = b"hello";
        let sum = hex::encode(Sha256::digest(body));
        assert!(verify_sha256(body, &sum).is_ok());
        assert!(verify_sha256(body, &sum.to_uppercase()).is_ok());
        assert!(verify_sha256(b"hellO", &sum).is_err());
    }

    #[test]
    fn sha1_entries_and_link_only_entries() {
        let body = b"curseforge zip";
        let mut e = entry(&["Bagnon"]);
        e.sha256 = String::new();
        e.sha1 = hex::encode({ use sha1::Digest as _; sha1::Sha1::digest(body) });
        assert!(validate_entry(&e).is_ok(), "a SHA-1 alone is a valid checksum");
        assert!(verify_hash(body, &e).is_ok());
        assert!(verify_hash(b"other", &e).is_err());
        e.sha1 = "abc".into();
        assert!(validate_entry(&e).is_err(), "no valid checksum at all is refused");
        // Link only: no download allowed, valid to list, refused to install.
        let mut link = entry(&["Bagnon"]);
        link.installable = false;
        link.download = String::new();
        assert!(validate_entry(&link).is_ok());
        let tmp = tempfile::tempdir().unwrap();
        let err = install_zip(&make_zip(&[("Bagnon/Bagnon.toc", "x")]), &link, &tmp.path().join("AddOns")).unwrap_err();
        assert!(err.contains("own page"), "{err}");
        // Missing fields from an older catalog default sensibly.
        let old: CatalogEntry = serde_json::from_str(r#"{"id":"X","name":"X","version":"1","download":"https://a.test/x.zip","sha256":"0000000000000000000000000000000000000000000000000000000000000000","folders":["X"]}"#).unwrap();
        assert!(old.installable && old.sha1.is_empty());
    }

    #[test]
    fn curseforge_ids() {
        assert_eq!(curseforge_id("cf-1592"), Some(1592));
        assert_eq!(curseforge_id("Overseer"), None);
        assert_eq!(curseforge_id("cf-../x"), None);
    }

    #[test]
    fn install_update_remove() {
        let tmp = tempfile::tempdir().unwrap();
        let dir = tmp.path().join("Interface").join("AddOns");
        let e = entry(&["Overseer"]);
        install_zip(&make_zip(&[("Overseer/", ""), ("Overseer/Overseer.toc", "## Version: 1\n"), ("Overseer/Core/Init.lua", "-- v1")]), &e, &dir).unwrap();
        assert_eq!(fs::read_to_string(dir.join("Overseer/Core/Init.lua")).unwrap(), "-- v1");
        let found = scan_installed(&dir);
        assert_eq!(found.len(), 1);
        assert_eq!(found[0].version, "1");
        assert!(!found[0].linked);
        // An update replaces the folder whole: a file the new version no longer has is gone.
        fs::write(dir.join("Overseer/Stale.lua"), "old").unwrap();
        install_zip(&make_zip(&[("Overseer/Overseer.toc", "## Version: 2\n"), ("Overseer/Core/Init.lua", "-- v2")]), &e, &dir).unwrap();
        assert_eq!(fs::read_to_string(dir.join("Overseer/Core/Init.lua")).unwrap(), "-- v2");
        assert!(!dir.join("Overseer/Stale.lua").exists());
        assert_eq!(scan_installed(&dir)[0].version, "2");
        // Nothing is left beside AddOns or inside it.
        let leftovers: Vec<_> = fs::read_dir(tmp.path().join("Interface")).unwrap().flatten().map(|e| e.file_name()).collect();
        assert_eq!(leftovers.len(), 1, "{leftovers:?}");
        let hidden: Vec<_> = fs::read_dir(&dir).unwrap().flatten().filter(|e| e.file_name().to_string_lossy().starts_with('.')).collect();
        assert!(hidden.is_empty());
        remove(&e, &dir).unwrap();
        assert!(!dir.join("Overseer").exists());
    }

    #[test]
    fn unsafe_zips_are_refused_and_change_nothing() {
        let tmp = tempfile::tempdir().unwrap();
        let dir = tmp.path().join("Interface").join("AddOns");
        let e = entry(&["Overseer"]);
        install_zip(&make_zip(&[("Overseer/Overseer.toc", "## Version: 1\n")]), &e, &dir).unwrap();
        for (bad, why) in [
            (make_zip(&[("Overseer/Overseer.toc", "x"), ("../escape.lua", "x")]), "unsafe path"),
            (make_zip(&[("Overseer/Overseer.toc", "x"), ("Extra/Extra.toc", "x")]), "doesn't list"),
            (make_zip(&[("Other/Other.toc", "x")]), "doesn't list"),
            (b"not a zip".to_vec(), "valid zip"),
        ] {
            let err = install_zip(&bad, &e, &dir).unwrap_err();
            assert!(err.contains(why), "{err}");
            assert_eq!(fs::read_to_string(dir.join("Overseer/Overseer.toc")).unwrap(), "## Version: 1\n", "the installed copy is untouched");
            assert!(!tmp.path().join("escape.lua").exists() && !dir.join("Extra").exists());
        }
        let missing = install_zip(&make_zip(&[("Overseer/", "")]), &entry(&["Overseer", "Overseer_Extra"]), &dir).unwrap_err();
        assert!(missing.contains("doesn't contain Overseer_Extra"), "{missing}");
    }

    /// The real thing: every zip listed in a catalog.json built by the website (`python -m app.addons DIR`),
    /// installed and removed in a temporary AddOns folder. Run with
    /// `ADDONS_CATALOG_DIR=/path/to/dir cargo test --lib real_catalog -- --ignored`.
    #[test]
    #[ignore]
    fn real_catalog() {
        let dir = PathBuf::from(std::env::var("ADDONS_CATALOG_DIR").expect("ADDONS_CATALOG_DIR"));
        let raw: Vec<CatalogEntry> = serde_json::from_str(&fs::read_to_string(dir.join("catalog.json")).unwrap()).unwrap();
        let entries = absolutize("https://forever.test", raw.clone());
        assert_eq!(entries.len(), raw.len(), "every entry the website builds passes the launcher's checks");
        let tmp = tempfile::tempdir().unwrap();
        let addons = tmp.path().join("Interface").join("AddOns");
        for e in &entries {
            let zip = fs::read(dir.join(e.download.rsplit('/').next().unwrap())).unwrap();
            verify_sha256(&zip, &e.sha256).unwrap();
            install_zip(&zip, e, &addons).unwrap_or_else(|err| panic!("{}: {err}", e.id));
            let found = scan_installed(&addons);
            let here = found.iter().find(|a| a.folder == e.folders[0]).expect("installed");
            assert_eq!(here.version, e.version, "{}: the installed TOC's version is the catalog's", e.id);
            println!("installed {} v{} ({} folders)", e.id, e.version, e.folders.len());
        }
        for e in &entries {
            remove(e, &addons).unwrap();
        }
        assert!(scan_installed(&addons).is_empty());
    }

    /// End to end against a running website: the launcher's own fetch of `/api/addons`, the real downloads (from the
    /// server or GitHub), the checksum and the install, into a throwaway AddOns folder. Picks the server's own addons
    /// plus the biggest and the most-foldered community ones. Run with
    /// `ADDONS_WEBSITE=http://localhost:8088 cargo test --lib live_website -- --ignored --nocapture`.
    #[test]
    #[ignore]
    fn live_website() {
        let site = std::env::var("ADDONS_WEBSITE").expect("ADDONS_WEBSITE");
        let rt = tokio::runtime::Builder::new_current_thread().enable_all().build().unwrap();
        let catalog = rt.block_on(fetch_catalog(&site)).unwrap();
        assert!(catalog.len() > 10, "the catalog has {} entries", catalog.len());
        let mut picks: Vec<&CatalogEntry> = catalog.iter().filter(|e| e.source.is_empty() || e.source == "server").collect();
        let community: Vec<&CatalogEntry> = catalog.iter().filter(|e| e.source == "github" || e.source == "wowup").collect();
        if let Some(big) = community.iter().max_by_key(|e| e.size) { picks.push(big); }
        if let Some(wide) = community.iter().max_by_key(|e| e.folders.len()) { picks.push(wide); }
        picks.extend(community.iter().filter(|e| e.source == "github").take(1));
        let tmp = tempfile::tempdir().unwrap();
        let dir = tmp.path().join("Interface").join("AddOns");
        for e in &picks {
            let t = std::time::Instant::now();
            let zip = rt.block_on(download(e)).unwrap_or_else(|err| panic!("{}: download: {err}", e.id));
            install_zip(&zip, e, &dir).unwrap_or_else(|err| panic!("{}: install: {err}", e.id));
            for f in &e.folders {
                assert!(dir.join(f).is_dir(), "{}: folder {f} installed", e.id);
            }
            println!("installed {:<14} {:<8} {:>9} bytes {:>2} folders in {:?}", e.id, e.source, zip.len(), e.folders.len(), t.elapsed());
        }
        let found = scan_installed(&dir);
        for e in &picks {
            remove(e, &dir).unwrap();
        }
        assert!(scan_installed(&dir).is_empty());
        println!("{} addons found installed before removal", found.len());
    }

    #[cfg(unix)]
    #[test]
    fn linked_folders_are_never_touched() {
        let tmp = tempfile::tempdir().unwrap();
        let dir = tmp.path().join("Interface").join("AddOns");
        fs::create_dir_all(&dir).unwrap();
        let checkout = tmp.path().join("checkout");
        fs::create_dir_all(&checkout).unwrap();
        fs::write(checkout.join("Overseer.toc"), "## Version: dev\n").unwrap();
        std::os::unix::fs::symlink(&checkout, dir.join("Overseer")).unwrap();
        let found = scan_installed(&dir);
        assert!(found[0].linked);
        assert_eq!(found[0].version, "dev");
        let e = entry(&["Overseer"]);
        assert!(install_zip(&make_zip(&[("Overseer/Overseer.toc", "x")]), &e, &dir).unwrap_err().contains("linked"));
        assert!(remove(&e, &dir).unwrap_err().contains("linked"));
        assert_eq!(fs::read_to_string(checkout.join("Overseer.toc")).unwrap(), "## Version: dev\n");
    }
}

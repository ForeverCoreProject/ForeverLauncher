//! Installed addons check their own GitHub repository for a new release.
//!
//! The website's catalog reads each GitHub-sourced addon's latest release only every few hours. An entry that names
//! its `repo` is therefore asked again here, straight from GitHub: when the latest release's zip differs from the
//! catalog's (by GitHub's published SHA-256 `digest`), the entry takes that release's version, download, checksum,
//! size, date and notes. The install path is unchanged: the download is still checked against the SHA-256, and the
//! zip still has to stay inside the entry's folders.
//!
//! GitHub's unauthenticated API allows 60 requests an hour per address, so a repository's answer is kept for
//! [`FRESH`] and then re-asked with its ETag (a `304 Not Modified` costs nothing against the limit). Any failure
//! leaves the catalog's entry as it was.
//!
//! The website stays the authority on which release is offered: an entry it pins (`"pinned": true`, from a
//! `"tag"` in its `sources.json`) is never asked about, so the pinned release is both what the Addons tab shows as
//! available and what Install fetches, even when the repository has published something newer. An installed copy
//! of any other version (older, or newer than the pin) is offered the pinned one. Without the website there is no
//! catalog at all, so nothing here runs.

use crate::addons::CatalogEntry;
use serde::Deserialize;
use std::collections::HashMap;
use std::sync::{Mutex, OnceLock};
use std::time::{Duration, Instant};

const API: &str = "https://api.github.com";
/// How long one answer from a repository is reused before asking again.
const FRESH: Duration = Duration::from_secs(10 * 60);
/// The interface number of the WoW Forever client, as release.json marks its zip.
const FOREVER_INTERFACE: u64 = 16001;

#[derive(Clone, Debug, Deserialize, PartialEq)]
pub struct Release {
    pub tag_name: String,
    #[serde(default)]
    pub published_at: String,
    #[serde(default)]
    pub body: Option<String>,
    #[serde(default)]
    pub assets: Vec<Asset>,
}

#[derive(Clone, Debug, Deserialize, PartialEq)]
pub struct Asset {
    pub name: String,
    #[serde(default)]
    pub size: u64,
    /// "sha256:<hex>"; GitHub publishes it for every asset uploaded since mid 2025.
    #[serde(default)]
    pub digest: Option<String>,
    pub browser_download_url: String,
}

/// The BigWigs packager's release.json: which zip is for which game flavor.
#[derive(Debug, Deserialize)]
pub struct PackagerJson {
    #[serde(default)]
    pub releases: Vec<PackagerRelease>,
}

#[derive(Debug, Deserialize)]
pub struct PackagerRelease {
    #[serde(default)]
    pub filename: String,
    #[serde(default)]
    pub nolib: bool,
    #[serde(default)]
    pub metadata: Vec<PackagerFlavor>,
}

#[derive(Debug, Deserialize)]
pub struct PackagerFlavor {
    #[serde(default)]
    pub flavor: String,
    #[serde(default)]
    pub interface: u64,
}

/// The zip of `release` that is this entry's: the one named with its `asset` prefix; else the one release.json marks
/// for WoW Forever; else the only zip (never a "nolib" one). None when it can't be told.
pub fn pick_asset<'a>(entry: &CatalogEntry, release: &'a Release, packager: Option<&PackagerJson>) -> Option<&'a Asset> {
    let zips = || release.assets.iter().filter(|a| a.name.to_lowercase().ends_with(".zip"));
    if !entry.asset.is_empty() {
        return zips().find(|a| a.name.starts_with(&entry.asset));
    }
    if let Some(p) = packager {
        let name = p.releases.iter().find(|r| {
            !r.nolib && r.metadata.iter().any(|m| m.flavor == "forever" || m.interface == FOREVER_INTERFACE)
        })?;
        return zips().find(|a| a.name == name.filename);
    }
    let mut candidates = zips().filter(|a| !a.name.to_lowercase().contains("nolib"));
    let only = candidates.next()?;
    candidates.next().is_none().then_some(only)
}

fn github_download(url: &str, repo: &str) -> bool {
    url.starts_with(&format!("https://github.com/{repo}/releases/download/"))
}

/// The entry as `release` (with its chosen `asset`) describes it, or None when the release is the catalog's already,
/// or can't be trusted: no published SHA-256, or a download outside the repository's own releases.
pub fn apply(entry: &CatalogEntry, release: &Release, asset: &Asset) -> Option<CatalogEntry> {
    let sha = asset.digest.as_deref()?.strip_prefix("sha256:")?;
    if sha.len() != 64 || !sha.chars().all(|c| c.is_ascii_hexdigit()) || !github_download(&asset.browser_download_url, &entry.repo) {
        return None;
    }
    if sha.eq_ignore_ascii_case(&entry.sha256) {
        return None;
    }
    let mut e = entry.clone();
    e.version = release.tag_name.trim_start_matches('v').to_string();
    e.download = asset.browser_download_url.clone();
    e.sha256 = sha.to_lowercase();
    e.sha1.clear();
    e.size = asset.size;
    e.updated = release.published_at.chars().take(10).collect();
    if let Some(body) = release.body.as_deref().filter(|b| !b.trim().is_empty()) {
        e.changelog = body.chars().take(8000).collect();
    }
    Some(e)
}

struct Cached {
    at: Instant,
    etag: String,
    release: Option<Release>,
    packager: Option<PackagerJsonCache>,
}

/// release.json is fetched from the release's download URL (not the API), so it doesn't count against the limit.
#[derive(Clone)]
struct PackagerJsonCache(String);

fn cache() -> &'static Mutex<HashMap<String, Cached>> {
    static CACHE: OnceLock<Mutex<HashMap<String, Cached>>> = OnceLock::new();
    CACHE.get_or_init(|| Mutex::new(HashMap::new()))
}

fn client() -> Result<reqwest::Client, String> {
    reqwest::Client::builder()
        .timeout(Duration::from_secs(10))
        .user_agent("forever-launcher")
        .build()
        .map_err(|e| e.to_string())
}

/// The latest release of `repo` and its release.json (when it has one), from the cache while it is fresh.
async fn latest(repo: &str) -> Option<(Release, Option<String>)> {
    let etag = {
        let c = cache().lock().unwrap();
        match c.get(repo) {
            Some(hit) if hit.at.elapsed() < FRESH => {
                return hit.release.clone().map(|r| (r, hit.packager.clone().map(|p| p.0)));
            }
            Some(hit) => hit.etag.clone(),
            None => String::new(),
        }
    };
    let client = client().ok()?;
    let mut req = client.get(format!("{API}/repos/{repo}/releases/latest")).header("Accept", "application/vnd.github+json");
    if !etag.is_empty() {
        req = req.header("If-None-Match", &etag);
    }
    let res = req.send().await.ok()?;
    if res.status() == reqwest::StatusCode::NOT_MODIFIED {
        let mut c = cache().lock().unwrap();
        let hit = c.get_mut(repo)?;
        hit.at = Instant::now();
        return hit.release.clone().map(|r| (r, hit.packager.clone().map(|p| p.0)));
    }
    if !res.status().is_success() {
        return None;
    }
    let etag = res.headers().get("etag").and_then(|v| v.to_str().ok()).unwrap_or_default().to_string();
    let release: Release = res.json().await.ok()?;
    let mut packager = None;
    if let Some(a) = release.assets.iter().find(|a| a.name == "release.json") {
        if github_download(&a.browser_download_url, repo) {
            if let Ok(r) = client.get(&a.browser_download_url).send().await {
                packager = r.text().await.ok();
            }
        }
    }
    cache().lock().unwrap().insert(
        repo.to_string(),
        Cached { at: Instant::now(), etag, release: Some(release.clone()), packager: packager.clone().map(PackagerJsonCache) },
    );
    Some((release, packager))
}

/// Whether `entry` follows its repository's latest release: a GitHub-sourced, installable entry the website has not
/// pinned. A pinned entry keeps the release the website chose.
pub fn follows_latest(entry: &CatalogEntry) -> bool {
    !entry.repo.is_empty() && entry.installable && !entry.pinned
}

/// `entry` brought up to its repository's latest release, or unchanged when it has no `repo`, the website pins it,
/// GitHub can't be reached, or the catalog already has that release.
pub async fn refresh(entry: CatalogEntry) -> CatalogEntry {
    if !follows_latest(&entry) {
        return entry;
    }
    let Some((release, packager)) = latest(&entry.repo).await else { return entry };
    let packager: Option<PackagerJson> = packager.and_then(|t| serde_json::from_str(&t).ok());
    let Some(asset) = pick_asset(&entry, &release, packager.as_ref()) else { return entry };
    apply(&entry, &release, asset).unwrap_or(entry)
}

/// Every entry of `entries` whose folder is installed (in `installed_folders`) is refreshed from its repository,
/// all at once; the rest are returned as they are.
pub async fn refresh_installed(entries: Vec<CatalogEntry>, installed_folders: &[String]) -> Vec<CatalogEntry> {
    let mut set = tokio::task::JoinSet::new();
    let mut out: Vec<Option<CatalogEntry>> = Vec::with_capacity(entries.len());
    for (i, e) in entries.into_iter().enumerate() {
        let installed = follows_latest(&e) && e.folders.iter().any(|f| installed_folders.iter().any(|h| h.eq_ignore_ascii_case(f)));
        if installed {
            out.push(None);
            set.spawn(async move { (i, refresh(e).await) });
        } else {
            out.push(Some(e));
        }
    }
    while let Some(Ok((i, e))) = set.join_next().await {
        out[i] = Some(e);
    }
    out.into_iter().flatten().collect()
}

#[cfg(test)]
mod tests {
    use super::*;

    fn entry(repo: &str, asset: &str) -> CatalogEntry {
        serde_json::from_value(serde_json::json!({
            "id": "Overseer", "name": "Overseer", "version": "0.0.0",
            "download": format!("https://github.com/{repo}/releases/download/v0.0.0/Overseer-0.0.0.zip"),
            "sha256": "a".repeat(64), "folders": ["Overseer"], "repo": repo, "asset": asset,
        }))
        .unwrap()
    }

    fn asset(repo: &str, name: &str, sha: Option<&str>) -> Asset {
        Asset {
            name: name.into(),
            size: 1234,
            digest: sha.map(|s| format!("sha256:{s}")),
            browser_download_url: format!("https://github.com/{repo}/releases/download/v0.1.0/{name}"),
        }
    }

    fn release(assets: Vec<Asset>) -> Release {
        Release { tag_name: "v0.1.0".into(), published_at: "2026-12-14T10:00:00Z".into(), body: Some("## 0.1.0\n- bots".into()), assets }
    }

    #[test]
    fn a_new_release_replaces_the_catalogs() {
        let e = entry("blairham/Overseer", "");
        let r = release(vec![asset("blairham/Overseer", "Overseer-0.1.0.zip", Some(&"b".repeat(64)))]);
        let a = pick_asset(&e, &r, None).unwrap();
        let n = apply(&e, &r, a).unwrap();
        assert_eq!((n.version.as_str(), n.sha256.as_str(), n.size, n.updated.as_str()), ("0.1.0", "b".repeat(64).as_str(), 1234, "2026-12-14"));
        assert!(n.download.ends_with("/v0.1.0/Overseer-0.1.0.zip"));
        assert_eq!(n.changelog, "## 0.1.0\n- bots");
    }

    #[test]
    fn the_same_release_changes_nothing() {
        let e = entry("blairham/Overseer", "");
        let r = release(vec![asset("blairham/Overseer", "Overseer-0.0.0.zip", Some(&"a".repeat(64)))]);
        assert_eq!(apply(&e, &r, pick_asset(&e, &r, None).unwrap()), None);
    }

    #[test]
    fn untrusted_assets_are_ignored() {
        let e = entry("blairham/Overseer", "");
        let no_digest = release(vec![asset("blairham/Overseer", "Overseer-0.1.0.zip", None)]);
        assert_eq!(apply(&e, &no_digest, &no_digest.assets[0]), None, "no published SHA-256");
        let elsewhere = release(vec![asset("someone/Else", "Overseer-0.1.0.zip", Some(&"b".repeat(64)))]);
        assert_eq!(apply(&e, &elsewhere, &elsewhere.assets[0]), None, "a download outside the repository's releases");
    }

    #[test]
    fn the_asset_prefix_picks_one_addon_of_a_pack() {
        let repo = "blairham/ForeverAddons";
        let e = entry(repo, "ForeverBots-");
        let r = release(vec![
            asset(repo, "ForeverBotsPanel-0.1.0.zip", Some(&"c".repeat(64))),
            asset(repo, "ForeverBots-0.1.0.zip", Some(&"d".repeat(64))),
        ]);
        assert_eq!(pick_asset(&e, &r, None).unwrap().name, "ForeverBots-0.1.0.zip");
    }

    #[test]
    fn release_json_picks_the_forever_zip() {
        let repo = "funkydude/BugSack";
        let e = entry(repo, "");
        let r = release(vec![asset(repo, "BugSack-classic.zip", Some(&"c".repeat(64))), asset(repo, "BugSack-forever.zip", Some(&"d".repeat(64)))]);
        let p: PackagerJson = serde_json::from_str(
            r#"{"releases":[{"filename":"BugSack-classic.zip","metadata":[{"flavor":"classic","interface":11509}]},
                            {"filename":"BugSack-forever.zip","metadata":[{"flavor":"forever","interface":16001}]}]}"#,
        )
        .unwrap();
        assert_eq!(pick_asset(&e, &r, Some(&p)).unwrap().name, "BugSack-forever.zip");
        assert_eq!(pick_asset(&e, &r, None), None, "two zips and no release.json: can't tell which");
    }

    #[test]
    fn a_pinned_entry_keeps_the_websites_release() {
        let mut e = entry("blairham/Overseer", "");
        e.pinned = true;
        assert!(!follows_latest(&e), "the website's pin is the release offered");
        let unpinned = entry("blairham/Overseer", "");
        assert!(follows_latest(&unpinned), "an unpinned GitHub entry still asks its repository");
        let server_own = entry("", "");
        assert!(!follows_latest(&server_own), "the server's own addons have no repository to ask");
    }

    #[tokio::test]
    async fn a_pinned_entry_is_never_replaced() {
        // No network is touched: a pinned entry returns before GitHub is asked, installed or not.
        let mut e = entry("blairham/Overseer", "");
        e.pinned = true;
        assert_eq!(refresh(e.clone()).await, e);
        assert_eq!(refresh_installed(vec![e.clone()], &["overseer".into()]).await, vec![e]);
    }

    #[test]
    fn a_website_without_pins_leaves_entries_on_the_latest_release() {
        // An older website sends no "pinned": the entry follows the repository's latest release, as before pins.
        let e: CatalogEntry = serde_json::from_value(serde_json::json!({
            "id": "Overseer", "name": "Overseer", "version": "0.0.0", "sha256": "a".repeat(64),
            "download": "https://github.com/blairham/Overseer/releases/download/v0.0.0/Overseer-0.0.0.zip",
            "folders": ["Overseer"], "repo": "blairham/Overseer",
        }))
        .unwrap();
        assert!(!e.pinned);
        assert!(follows_latest(&e));
        let pinned: CatalogEntry = serde_json::from_value(serde_json::json!({
            "id": "Overseer", "name": "Overseer", "version": "0.0.0", "sha256": "a".repeat(64),
            "download": "https://github.com/blairham/Overseer/releases/download/v0.0.0/Overseer-0.0.0.zip",
            "folders": ["Overseer"], "repo": "blairham/Overseer", "pinned": true,
        }))
        .unwrap();
        assert!(!follows_latest(&pinned), "the website's \"pinned\" is read");
    }

    #[tokio::test]
    async fn an_unreachable_website_gives_no_catalog_to_pin() {
        // Nothing listens on the discard port: the catalog fails as it always has, and no pin is invented.
        assert!(crate::addons::fetch_catalog("http://127.0.0.1:9").await.is_err());
    }

    /// Against real GitHub: `cargo test --lib github_live -- --ignored --nocapture`.
    #[tokio::test]
    #[ignore]
    async fn github_live() {
        for (repo, prefix, folder) in [("ForeverCoreProject/ForeverGMPanel", "", "ForeverGMPanel"), ("ForeverCoreProject/ForeverBotsAddon", "", "ForeverBots")] {
            let mut e = entry(repo, prefix);
            e.id = folder.into();
            e.folders = vec![folder.into()];
            let n = refresh(e.clone()).await;
            assert_ne!(n.sha256, e.sha256, "{repo}: the latest release was read");
            assert!(n.download.starts_with(&format!("https://github.com/{repo}/releases/download/")), "{}", n.download);
            println!("{repo} {prefix}: {} {} {}", n.version, n.download, n.sha256);
            let again = refresh_installed(vec![e.clone()], &[folder.to_lowercase()]).await;
            assert_eq!(again[0].sha256, n.sha256, "{repo}: installed entries are refreshed (from the cache)");
            let skipped = refresh_installed(vec![e.clone()], &[]).await;
            assert_eq!(skipped[0], e, "{repo}: an addon that isn't installed is left as the catalog has it");
        }
    }
}

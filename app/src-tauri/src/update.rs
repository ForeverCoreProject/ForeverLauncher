//! Self-update, as Battle.net's: asks the server's website whether a newer launcher is out
//! (`/api/launcher/update/...`), downloads it in the background and checks it against the server operator's signing
//! key, then waits for the player's "Restart and update" to install it and restart into it.
//!
//! Every server builds its own launcher, so the signing key is the operator's: `FOREVER_UPDATER_PUBKEY` at build time
//! (the public half of `tauri signer generate`). A launcher built without it never updates itself; the website still
//! offers new versions for download.

use serde::Serialize;
use std::sync::Mutex;
use std::time::Duration;
use tauri::{AppHandle, Manager, Url};
use tauri_plugin_updater::{Update, UpdaterExt};

const PUBKEY: Option<&str> = option_env!("FOREVER_UPDATER_PUBKEY");

/// The operator's public key, when this build has one.
pub fn pubkey() -> Option<&'static str> {
    PUBKEY.map(str::trim).filter(|k| !k.is_empty())
}

/// The update found by the last check, and once downloaded (and its signature checked) its bytes, kept for `install`.
#[derive(Default)]
pub struct Pending(pub Mutex<Slot>);

#[derive(Default)]
pub struct Slot {
    found: Option<Update>,
    ready: Option<(Update, Vec<u8>)>,
    downloading: bool,
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Available {
    pub version: String,
    pub notes: Option<String>,
    /// Downloaded and verified: "Restart and update" installs it at once.
    pub ready: bool,
}

impl Available {
    fn of(update: &Update, ready: bool) -> Self {
        Available { version: update.version.clone(), notes: update.body.clone(), ready }
    }
}

/// The updater's names for this system, as launcher.yml writes them in latest.json: linux, windows, darwin.
fn target() -> &'static str {
    match std::env::consts::OS {
        "macos" => "darwin",
        os => os,
    }
}

/// `<website>/api/launcher/update/<target>/<arch>/<version>`, or None without a website.
pub fn endpoint(website: &str, version: &str) -> Option<Url> {
    let base = website.trim().trim_end_matches('/');
    if base.is_empty() {
        return None;
    }
    Url::parse(&format!("{base}/api/launcher/update/{}/{}/{version}", target(), std::env::consts::ARCH)).ok()
}

/// Whether a download already made is still the one to install: the website offers the same version.
fn still_offered(ready: Option<&str>, offered: Option<&str>) -> bool {
    matches!((ready, offered), (Some(r), Some(o)) if r == o)
}

/// Asks the website for a newer version. Ok(None) when there is none, or when this build cannot update itself.
/// A download already made is kept while the website still offers that version, and dropped otherwise.
pub async fn check(app: &AppHandle, website: &str) -> Result<Option<Available>, String> {
    let Some(key) = pubkey() else { return Ok(None) };
    let version = app.package_info().version.to_string();
    let Some(url) = endpoint(website, &version) else { return Ok(None) };
    let updater = app
        .updater_builder()
        .endpoints(vec![url])
        .map_err(|e| e.to_string())?
        .pubkey(key)
        .timeout(Duration::from_secs(30))
        .build()
        .map_err(|e| e.to_string())?;
    let update = updater.check().await.map_err(|e| e.to_string())?;
    let state = app.state::<Pending>();
    let mut slot = state.0.lock().unwrap();
    let ready_version = slot.ready.as_ref().map(|(u, _)| u.version.as_str());
    let keep = still_offered(ready_version, update.as_ref().map(|u| u.version.as_str()));
    if !keep {
        slot.ready = None;
    }
    let found = update.as_ref().map(|u| Available::of(u, keep));
    slot.found = update;
    Ok(found)
}

/// Downloads the update found by the last check and checks its signature, without installing it: the bytes wait for
/// `install`. Several calls while one is downloading, or once it is ready, do nothing more.
pub async fn download(app: &AppHandle) -> Result<Option<Available>, String> {
    let update = {
        let state = app.state::<Pending>();
        let mut slot = state.0.lock().unwrap();
        let Some(update) = slot.found.clone() else { return Ok(None) };
        if let Some((ready, _)) = &slot.ready {
            if ready.version == update.version {
                return Ok(Some(Available::of(ready, true)));
            }
        }
        if slot.downloading {
            return Ok(Some(Available::of(&update, false)));
        }
        slot.downloading = true;
        update
    };
    let bytes = update.download(|_, _| {}, || {}).await;
    let state = app.state::<Pending>();
    let mut slot = state.0.lock().unwrap();
    slot.downloading = false;
    let bytes = bytes.map_err(|e| e.to_string())?;
    // a check in the meantime may have found another version: this download is then not the one to keep
    if !still_offered(Some(&update.version), slot.found.as_ref().map(|u| u.version.as_str())) {
        return Ok(None);
    }
    let available = Available::of(&update, true);
    slot.ready = Some((update, bytes));
    Ok(Some(available))
}

/// Installs the downloaded update, then restarts the launcher. On Windows the installer closes the launcher itself
/// and starts the new one.
pub fn install(app: AppHandle) -> Result<(), String> {
    let ready = app.state::<Pending>().0.lock().unwrap().ready.take();
    let (update, bytes) = ready.ok_or_else(|| crate::i18n::t("update_none").to_string())?;
    update.install(bytes).map_err(|e| e.to_string())?;
    app.restart()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn endpoint_names_the_target_arch_and_version() {
        let url = endpoint(" https://play.example.com/ ", "1.2.3").unwrap();
        let path = url.path().to_string();
        assert!(path.starts_with("/api/launcher/update/"), "{path}");
        assert!(path.ends_with(&format!("/{}/1.2.3", std::env::consts::ARCH)), "{path}");
        assert!(!path.contains("macos"), "the updater calls macOS darwin: {path}");
    }

    #[test]
    fn no_website_no_endpoint() {
        assert!(endpoint("", "1.0.0").is_none());
        assert!(endpoint("  /", "1.0.0").is_none());
    }

    #[test]
    fn a_download_is_kept_only_while_its_version_is_offered() {
        assert!(still_offered(Some("1.14.0"), Some("1.14.0")));
        assert!(!still_offered(Some("1.14.0"), Some("1.15.0")), "a newer release replaces the download");
        assert!(!still_offered(Some("1.14.0"), None), "a release taken back drops the download");
        assert!(!still_offered(None, Some("1.14.0")), "nothing downloaded yet");
    }
}

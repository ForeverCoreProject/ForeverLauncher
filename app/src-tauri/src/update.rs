//! Self-update: asks the server's website whether a newer launcher is out (`/api/launcher/update/...`), and on the
//! player's request downloads it, checks it against the server operator's signing key and restarts into it.
//!
//! Every server builds its own launcher, so the signing key is the operator's: `FOREVER_UPDATER_PUBKEY` at build time
//! (the public half of `tauri signer generate`). A launcher built without it never updates itself; the website still
//! offers new versions for download.

use serde::Serialize;
use std::sync::Mutex;
use std::time::Duration;
use tauri::{AppHandle, Emitter, Manager, Url};
use tauri_plugin_updater::{Update, UpdaterExt};

const PUBKEY: Option<&str> = option_env!("FOREVER_UPDATER_PUBKEY");

/// The operator's public key, when this build has one.
pub fn pubkey() -> Option<&'static str> {
    PUBKEY.map(str::trim).filter(|k| !k.is_empty())
}

/// The update found by the last check, kept for `install`.
#[derive(Default)]
pub struct Pending(pub Mutex<Option<Update>>);

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Available {
    pub version: String,
    pub notes: Option<String>,
}

#[derive(Clone, Serialize)]
#[serde(rename_all = "camelCase")]
struct Progress {
    downloaded: u64,
    total: Option<u64>,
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

/// Asks the website for a newer version. Ok(None) when there is none, or when this build cannot update itself.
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
    let found = update.as_ref().map(|u| Available { version: u.version.clone(), notes: u.body.clone() });
    *app.state::<Pending>().0.lock().unwrap() = update;
    Ok(found)
}

/// Downloads and installs the update found by the last check, then restarts the launcher. On Windows the installer
/// closes the launcher itself and starts the new one.
pub async fn install(app: AppHandle) -> Result<(), String> {
    let update = app.state::<Pending>().0.lock().unwrap().take().ok_or_else(|| crate::i18n::t("update_none").to_string())?;
    let emitter = app.clone();
    let mut downloaded = 0u64;
    update
        .download_and_install(
            move |chunk, total| {
                downloaded += chunk as u64;
                let _ = emitter.emit("update", Progress { downloaded, total });
            },
            || {},
        )
        .await
        .map_err(|e| e.to_string())?;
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
}

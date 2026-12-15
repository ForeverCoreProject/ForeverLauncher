//! Bot chat: a local Ollama that serves the model alias `forevercore-bots`, which the server's bot bridge calls
//! when the server runs on this computer (from a colima VM: http://host.lima.internal:11434/v1, which reaches
//! 127.0.0.1 on this Mac). A server in the cloud uses its own `bot-chat` Ollama instead (the Bots tab's Server mode).
//!
//! Ollama always listens on 127.0.0.1:11434 only. One that is already listening (the Ollama app, a service, the
//! copy WoW Forever Launcher started) is used as it is; otherwise the launcher starts `ollama serve` itself,
//! with a pid file, so "Turn off" and quitting the launcher stop only that one.
//! Models live in Ollama's default folder (~/.ollama/models), so models other tools already downloaded are reused.
//!
//! The tiers and models are Karrz1's list for WoW Forever Launcher's AI BOTS tab (bot_bridge_models.txt).

use crate::config::{config_dir, home};
use crate::i18n::{t, tf};
use serde::{Deserialize, Serialize};
use serde_json::json;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::Duration;
use tauri::{AppHandle, Emitter};

pub type Result<T> = std::result::Result<T, String>;

/// The model name the bot bridge asks for.
pub const ALIAS: &str = "forevercore-bots";
/// Loopback only: a local VM's pods reach it through the host address (host.lima.internal); never 0.0.0.0.
pub const HOST: &str = "127.0.0.1:11434";
const BASE: &str = "http://127.0.0.1:11434";
const GIB: u64 = 1 << 30;

// ------------------------------------------------------------------------------------------------ models

#[derive(Clone, Copy, Debug, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Model {
    pub name: &'static str,
    /// Download size in GB.
    pub size_gb: f32,
    /// Graphics memory it needs in GB (0: runs on any PC).
    pub card_gb: u32,
    /// Answers at once (Ollama's OLLAMA_NUM_PARALLEL when the launcher starts it).
    pub workers: u32,
    /// The tier it is the suggested model of, if any.
    pub tier: Option<&'static str>,
    /// Key of a short note the UI translates ("" for none).
    pub note: &'static str,
    /// Too slow for the server's CPU (Server mode warns before downloading it there).
    pub server_slow: bool,
}

pub const TIERS: [&str; 4] = ["cpu", "low", "med", "high"];

const fn m(name: &'static str, size_gb: f32, card_gb: u32, workers: u32, tier: Option<&'static str>, note: &'static str) -> Model {
    Model { name, size_gb, card_gb, workers, tier, note, server_slow: size_gb > SERVER_SLOW_GB }
}

/// Server mode: the model suggested for the cluster's Ollama, which runs on the server's CPU.
pub const SERVER_MODEL: &str = "llama3.2:3b";
/// Above this download size (GB), a model answers too slowly on the server's CPU for chat.
pub const SERVER_SLOW_GB: f32 = 4.0;

/// An installed model of `bytes` (Ollama's sizes are decimal GB) is too slow on the server's CPU.
pub fn server_slow(bytes: u64) -> bool {
    bytes as f64 / 1e9 > SERVER_SLOW_GB as f64
}

/// The Bots tab's mode: "server" (the bots' model in the server's cluster, through the website) or "local" (an
/// Ollama on this computer). A mode chosen in the tab is kept; else Server when the website says it runs in the
/// cluster, This Mac / This PC otherwise (or when the website could not be asked: `in_cluster` None).
pub fn resolve_mode(saved: &str, in_cluster: Option<bool>) -> &'static str {
    match saved {
        "server" => "server",
        "local" => "local",
        _ if in_cluster == Some(true) => "server",
        _ => "local",
    }
}

/// Karrz1's list (bot_bridge_models.txt, test of 2026-11-12): one model per tier, then the extras.
pub const CATALOG: &[Model] = &[
    m("llama3.2:1b", 1.3, 0, 1, Some("cpu"), ""),
    m("lfm3:1.7b", 1.7, 4, 2, Some("low"), ""),
    m("llama3.1:8b", 4.9, 8, 2, Some("med"), ""),
    m("gemma4:12b", 7.7, 16, 4, Some("high"), ""),
    m("qwen2.5:14b", 9.0, 16, 4, None, "noteOlderRu"),
    m("llama3.2:3b", 2.0, 4, 2, None, "noteOlderEn"),
    m("qwen3.5:0.8b", 1.0, 0, 1, None, "noteQwen"),
    m("qwen3.5:2b", 2.7, 4, 2, None, "noteQwen"),
    m("qwen3.5:4b", 3.4, 8, 2, None, "noteQwen"),
    m("qwen3.5:9b", 6.6, 16, 4, None, "noteQwen"),
    m("gemma4:e2b", 4.6, 8, 2, None, "noteGoogle"),
    m("gemma4:e4b", 6.6, 12, 2, None, "noteGoogle"),
    m("lfm2.5:8b", 5.2, 8, 2, None, "noteFast"),
];

/// `name` or `name:latest` (Ollama's default tag), lower case.
fn full_name(name: &str) -> String {
    let n = name.trim().to_ascii_lowercase();
    if n.contains(':') { n } else { format!("{n}:latest") }
}

pub fn same_model(a: &str, b: &str) -> bool {
    full_name(a) == full_name(b)
}

pub fn catalog_model(name: &str) -> Option<&'static Model> {
    CATALOG.iter().find(|m| same_model(m.name, name))
}

/// The tier for that much graphics memory. Rounded to whole GB first: a "16 GB" card reports 16376 MiB.
pub fn tier_for(graphics_bytes: u64) -> &'static str {
    let gb = (graphics_bytes + GIB / 2) / GIB;
    match gb {
        16.. => "high",
        8.. => "med",
        4.. => "low",
        _ => "cpu",
    }
}

/// Apple Silicon: how much of the unified memory the GPU may use (macOS's default working set limit: about 3/4
/// above 36 GB, 2/3 below). 128 GB gives 96 GB, as WoW Forever Launcher shows.
pub fn unified_graphics(memory_bytes: u64) -> u64 {
    if memory_bytes > 36 * GIB { memory_bytes / 4 * 3 } else { memory_bytes / 3 * 2 }
}

/// A model name Ollama accepts (and nothing a shell or URL could misread).
pub fn valid_model(name: &str) -> bool {
    !name.is_empty()
        && name.len() < 200
        && !name.starts_with(['-', '.', '/'])
        && name.chars().all(|c| c.is_ascii_alphanumeric() || "._-:/".contains(c))
}

// ------------------------------------------------------------------------------------------------ hardware

#[derive(Clone, Debug, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Hardware {
    /// Graphics memory the models can use (0: no graphics card found).
    pub graphics_bytes: u64,
    pub memory_bytes: u64,
    /// Apple Silicon: the graphics memory is part of the main memory.
    pub unified: bool,
    pub suggested: &'static str,
}

// each is used on some systems only (all of them in the tests)
#[cfg_attr(not(target_os = "linux"), allow(dead_code))]
/// nvidia-smi --query-gpu=memory.total --format=csv,noheader,nounits: MiB per card; the biggest one.
pub fn parse_nvidia_smi(out: &str) -> u64 {
    out.lines().filter_map(|l| l.trim().parse::<u64>().ok()).max().unwrap_or(0) * (1 << 20)
}

#[cfg_attr(not(windows), allow(dead_code))]
/// `reg query ...\{4d36e968-...} /s /v HardwareInformation.qwMemorySize`: the biggest card. This 64-bit value is
/// what the driver reports; WMI's AdapterRAM is 32-bit and stops at 4 GB.
pub fn parse_reg_qwords(out: &str) -> u64 {
    out.lines()
        .filter(|l| l.contains("qwMemorySize") && l.contains("REG_QWORD"))
        .filter_map(|l| l.split_whitespace().last())
        .filter_map(|v| u64::from_str_radix(v.trim_start_matches("0x").trim_start_matches("0X"), 16).ok())
        .max()
        .unwrap_or(0)
}

fn command_output(program: &str, args: &[&str]) -> Option<String> {
    let mut cmd = Command::new(program);
    cmd.args(args).stdin(Stdio::null()).stderr(Stdio::null());
    hide_window(&mut cmd);
    let out = cmd.output().ok()?;
    out.status.success().then(|| String::from_utf8_lossy(&out.stdout).into_owned())
}

#[cfg(not(target_os = "macos"))]
fn nvidia_memory() -> u64 {
    command_output("nvidia-smi", &["--query-gpu=memory.total", "--format=csv,noheader,nounits"])
        .map(|o| parse_nvidia_smi(&o))
        .unwrap_or(0)
}

#[cfg(target_os = "macos")]
pub fn hardware() -> Hardware {
    let sysctl = |name: &str| command_output("sysctl", &["-n", name]).map(|s| s.trim().to_string());
    let memory = sysctl("hw.memsize").and_then(|s| s.parse().ok()).unwrap_or(0);
    // 1 on Apple Silicon, also when the launcher runs under Rosetta
    let unified = sysctl("hw.optional.arm64").as_deref() == Some("1");
    let graphics = if unified { unified_graphics(memory) } else { 0 };
    Hardware { graphics_bytes: graphics, memory_bytes: memory, unified, suggested: tier_for(graphics) }
}

#[cfg(target_os = "linux")]
pub fn hardware() -> Hardware {
    let memory = std::fs::read_to_string("/proc/meminfo")
        .ok()
        .and_then(|m| {
            m.lines()
                .find_map(|l| l.strip_prefix("MemTotal:"))
                .and_then(|v| v.trim().trim_end_matches("kB").trim().parse::<u64>().ok())
        })
        .unwrap_or(0)
        * 1024;
    let graphics = nvidia_memory();
    Hardware { graphics_bytes: graphics, memory_bytes: memory, unified: false, suggested: tier_for(graphics) }
}

#[cfg(windows)]
pub fn hardware() -> Hardware {
    let memory = command_output(
        "powershell",
        &["-NoProfile", "-NonInteractive", "-Command", "(Get-CimInstance Win32_ComputerSystem).TotalPhysicalMemory"],
    )
    .and_then(|s| s.trim().parse().ok())
    .unwrap_or(0);
    let class = r"HKLM\SYSTEM\CurrentControlSet\Control\Class\{4d36e968-e325-11ce-bfc1-08002be10318}";
    let registry = command_output("reg", &["query", class, "/s", "/v", "HardwareInformation.qwMemorySize"])
        .map(|o| parse_reg_qwords(&o))
        .unwrap_or(0);
    let graphics = registry.max(nvidia_memory());
    Hardware { graphics_bytes: graphics, memory_bytes: memory, unified: false, suggested: tier_for(graphics) }
}

// ------------------------------------------------------------------------------------------------ processes

/// Windows: no console window for the helper programs, and `ollama serve` in its own process group.
#[cfg(windows)]
fn hide_window(cmd: &mut Command) {
    use std::os::windows::process::CommandExt;
    const CREATE_NO_WINDOW: u32 = 0x0800_0000;
    cmd.creation_flags(CREATE_NO_WINDOW);
}

#[cfg(not(windows))]
fn hide_window(_: &mut Command) {}

fn data_dir() -> PathBuf {
    dirs::data_local_dir().unwrap_or_else(home).join("forever-launcher-app").join("bots")
}

fn pid_file() -> PathBuf {
    data_dir().join("ollama-serve.pid")
}

fn exe_name() -> &'static str {
    if cfg!(windows) { "ollama.exe" } else { "ollama" }
}

/// Is that process an Ollama? (so that a stale pid file never stops another program)
fn is_ollama(pid: u32) -> bool {
    #[cfg(windows)]
    let out = command_output("tasklist", &["/FI", &format!("PID eq {pid}"), "/FO", "CSV", "/NH"]);
    #[cfg(not(windows))]
    let out = command_output("ps", &["-p", &pid.to_string(), "-o", "comm="]);
    out.is_some_and(|o| o.to_ascii_lowercase().contains("ollama"))
}

/// The Ollama this launcher started, if it still runs.
fn managed_pid() -> Option<u32> {
    let pid = std::fs::read_to_string(pid_file()).ok()?.trim().parse().ok()?;
    is_ollama(pid).then_some(pid)
}

fn kill(pid: u32) {
    #[cfg(windows)]
    let _ = command_output("taskkill", &["/PID", &pid.to_string(), "/T", "/F"]);
    #[cfg(not(windows))]
    let _ = command_output("kill", &[&pid.to_string()]);
}

/// Places an Ollama may already be installed, the launcher's own download first.
fn candidates() -> Vec<PathBuf> {
    let exe = exe_name();
    let own = data_dir().join("ollama");
    let mut c = vec![own.join("bin").join(exe), own.join(exe)];
    if let Some(paths) = std::env::var_os("PATH") {
        c.extend(std::env::split_paths(&paths).map(|d| d.join(exe)));
    }
    #[cfg(target_os = "macos")]
    {
        // apps opened from the Finder get a short PATH
        c.push("/opt/homebrew/bin/ollama".into());
        c.push("/usr/local/bin/ollama".into());
        c.push("/Applications/Ollama.app/Contents/Resources/ollama".into());
        c.push(home().join("Applications/Ollama.app/Contents/Resources/ollama"));
    }
    #[cfg(target_os = "linux")]
    {
        c.push("/usr/local/bin/ollama".into());
        c.push("/usr/bin/ollama".into());
    }
    #[cfg(windows)]
    if let Some(local) = dirs::data_local_dir() {
        c.push(local.join("Programs").join("Ollama").join(exe));
    }
    // the copy WoW Forever Launcher (Karrz1) downloads
    c.push(home().join(".local/share/forever-launcher/ai-bots/ollama/bin").join(exe));
    if let Some(local) = dirs::data_local_dir() {
        let karrz = local.join("forever-launcher").join("ai-bots").join("ollama");
        c.push(karrz.join("bin").join(exe));
        c.push(karrz.join(exe));
    }
    c
}

pub fn find_binary() -> Option<PathBuf> {
    candidates().into_iter().find(|p| p.is_file())
}

/// `ollama serve` on 127.0.0.1:11434 in its own process group; its pid is kept to stop it (Turn off, launcher exit).
fn start_serve(binary: &Path, workers: u32) -> Result<()> {
    let dir = data_dir();
    std::fs::create_dir_all(&dir).map_err(|e| e.to_string())?;
    let log = std::fs::File::create(dir.join("ollama-serve.log")).map_err(|e| e.to_string())?;
    let err = log.try_clone().map_err(|e| e.to_string())?;
    let mut cmd = Command::new(binary);
    cmd.arg("serve")
        .env("OLLAMA_HOST", HOST)
        .env("OLLAMA_NUM_PARALLEL", workers.max(1).to_string())
        .stdin(Stdio::null())
        .stdout(log)
        .stderr(err);
    #[cfg(target_os = "linux")]
    crate::system::clean_env(&mut cmd);
    #[cfg(unix)]
    {
        use std::os::unix::process::CommandExt;
        // its own process group: closing the launcher does not take it down
        cmd.process_group(0);
    }
    #[cfg(windows)]
    {
        use std::os::windows::process::CommandExt;
        const CREATE_NEW_PROCESS_GROUP: u32 = 0x0000_0200;
        const CREATE_NO_WINDOW: u32 = 0x0800_0000;
        cmd.creation_flags(CREATE_NEW_PROCESS_GROUP | CREATE_NO_WINDOW);
    }
    let mut child = cmd.spawn().map_err(|e| tf("command_failed", &[&binary.display(), &e]))?;
    std::fs::write(pid_file(), child.id().to_string()).map_err(|e| e.to_string())?;
    // reaped here if it exits while the launcher runs
    std::thread::spawn(move || {
        let _ = child.wait();
    });
    Ok(())
}

// ------------------------------------------------------------------------------------------------ Ollama API

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Installed {
    pub name: String,
    #[serde(default)]
    pub size: u64,
    #[serde(default)]
    pub digest: String,
}

/// /api/tags: {"models": [{"name": "qwen2.5:14b", "size": 8988124069, "digest": "…", …}]}
pub fn parse_tags(body: &str) -> Result<Vec<Installed>> {
    #[derive(Deserialize)]
    struct Tags {
        #[serde(default)]
        models: Vec<Installed>,
    }
    serde_json::from_str::<Tags>(body).map(|t| t.models).map_err(|e| e.to_string())
}

pub fn is_alias(name: &str) -> bool {
    same_model(name, ALIAS)
}

/// The model the alias points at: an alias made by /api/copy has the same manifest, so the same digest.
pub fn alias_target(installed: &[Installed]) -> Option<String> {
    let alias = installed.iter().find(|m| is_alias(&m.name))?;
    let mut same: Vec<&Installed> =
        installed.iter().filter(|m| !is_alias(&m.name) && !m.digest.is_empty() && m.digest == alias.digest).collect();
    // a catalog name first if several names share it
    same.sort_by_key(|m| catalog_model(&m.name).is_none());
    Some(same.first().map(|m| m.name.clone()).unwrap_or_else(|| ALIAS.to_string()))
}

pub fn is_installed(installed: &[Installed], name: &str) -> bool {
    installed.iter().any(|m| same_model(&m.name, name))
}

/// Progress of /api/pull, from its stream of JSON lines.
#[derive(Default)]
pub struct PullProgress {
    layers: Vec<(String, u64, u64)>,
    pub done: bool,
}

impl PullProgress {
    /// One line of the stream: Err for {"error": …}.
    pub fn feed(&mut self, line: &str) -> Result<()> {
        let line = line.trim();
        if line.is_empty() {
            return Ok(());
        }
        let v: serde_json::Value = serde_json::from_str(line).map_err(|e| e.to_string())?;
        if let Some(e) = v.get("error").and_then(|e| e.as_str()) {
            return Err(e.to_string());
        }
        if v.get("status").and_then(|s| s.as_str()) == Some("success") {
            self.done = true;
        }
        if let (Some(digest), Some(total)) = (v.get("digest").and_then(|d| d.as_str()), v.get("total").and_then(|t| t.as_u64())) {
            let completed = v.get("completed").and_then(|c| c.as_u64()).unwrap_or(0);
            match self.layers.iter_mut().find(|l| l.0 == digest) {
                Some(l) => {
                    l.1 = total;
                    l.2 = completed.max(l.2);
                }
                None => self.layers.push((digest.to_string(), total, completed)),
            }
        }
        Ok(())
    }

    /// (downloaded, total) bytes over the layers seen so far.
    pub fn bytes(&self) -> (u64, u64) {
        self.layers.iter().fold((0, 0), |(c, t), l| (c + l.2.min(l.1), t + l.1))
    }

    pub fn percent(&self) -> Option<f64> {
        let (c, t) = self.bytes();
        if self.done { Some(100.0) } else if t > 0 { Some(c as f64 * 100.0 / t as f64) } else { None }
    }
}

fn client() -> reqwest::Client {
    let builder = reqwest::Client::builder().connect_timeout(Duration::from_secs(5));
    #[cfg(not(windows))]
    let builder = builder.use_rustls_tls();
    builder.build().unwrap_or_default()
}

fn api_error(e: impl std::fmt::Display) -> String {
    tf("bots_ollama_error", &[&e])
}

/// Ollama's version if one answers on 127.0.0.1:11434.
pub async fn version(c: &reqwest::Client) -> Option<String> {
    let r = c.get(format!("{BASE}/api/version")).timeout(Duration::from_secs(2)).send().await.ok()?;
    let v: serde_json::Value = r.json().await.ok()?;
    Some(v.get("version")?.as_str()?.to_string())
}

pub async fn tags(c: &reqwest::Client) -> Result<Vec<Installed>> {
    let r = c.get(format!("{BASE}/api/tags")).timeout(Duration::from_secs(10)).send().await.map_err(api_error)?;
    parse_tags(&r.text().await.map_err(api_error)?)
}

async fn check(r: reqwest::Response) -> Result<reqwest::Response> {
    if r.status().is_success() {
        return Ok(r);
    }
    let status = r.status();
    let body = r.text().await.unwrap_or_default();
    let msg = serde_json::from_str::<serde_json::Value>(&body)
        .ok()
        .and_then(|v| v.get("error").and_then(|e| e.as_str()).map(String::from))
        .unwrap_or_else(|| format!("HTTP {status}"));
    Err(api_error(msg))
}

async fn pull(c: &reqwest::Client, model: &str, mut progress: impl FnMut(&PullProgress)) -> Result<()> {
    let r = c.post(format!("{BASE}/api/pull")).json(&json!({ "model": model, "stream": true })).send().await.map_err(api_error)?;
    let mut r = check(r).await?;
    let mut state = PullProgress::default();
    let mut buf: Vec<u8> = Vec::new();
    while let Some(chunk) = r.chunk().await.map_err(api_error)? {
        buf.extend_from_slice(&chunk);
        while let Some(i) = buf.iter().position(|&b| b == b'\n') {
            let line: Vec<u8> = buf.drain(..=i).collect();
            state.feed(&String::from_utf8_lossy(&line)).map_err(api_error)?;
            progress(&state);
        }
    }
    state.feed(&String::from_utf8_lossy(&buf)).map_err(api_error)?;
    if !state.done {
        return Err(api_error(t("bots_pull_incomplete")));
    }
    Ok(())
}

async fn copy(c: &reqwest::Client, source: &str, destination: &str) -> Result<()> {
    let r = c
        .post(format!("{BASE}/api/copy"))
        .json(&json!({ "source": source, "destination": destination }))
        .timeout(Duration::from_secs(60))
        .send()
        .await
        .map_err(api_error)?;
    check(r).await.map(|_| ())
}

async fn delete(c: &reqwest::Client, model: &str) -> Result<()> {
    let r = c
        .delete(format!("{BASE}/api/delete"))
        .json(&json!({ "model": model }))
        .timeout(Duration::from_secs(60))
        .send()
        .await
        .map_err(api_error)?;
    check(r).await.map(|_| ())
}

/// Loads the model once (an empty prompt only loads it), so the first whisper does not wait for it.
async fn warm(c: &reqwest::Client) -> Result<()> {
    let r = c
        .post(format!("{BASE}/api/generate"))
        .json(&json!({ "model": ALIAS, "prompt": "", "stream": false }))
        .timeout(Duration::from_secs(600))
        .send()
        .await
        .map_err(api_error)?;
    check(r).await.map(|_| ())
}

// ------------------------------------------------------------------------------------------------ Ollama download

/// The official release archive for this system, and whether it unpacks into bin/ (macOS: the files are at its root).
pub fn asset_for(os: &str, arch: &str) -> Option<(&'static str, bool)> {
    match (os, arch) {
        ("macos", _) => Some(("ollama-darwin.tgz", true)),
        ("linux", "x86_64") => Some(("ollama-linux-amd64.tar.zst", false)),
        ("linux", "aarch64") => Some(("ollama-linux-arm64.tar.zst", false)),
        ("windows", "x86_64") => Some(("ollama-windows-amd64.zip", false)),
        ("windows", "aarch64") => Some(("ollama-windows-arm64.zip", false)),
        _ => None,
    }
}

/// sha256sum.txt of the release: "<hex>  ./<asset>".
pub fn parse_sha256sums(text: &str, asset: &str) -> Option<String> {
    text.lines().find_map(|l| {
        let mut parts = l.split_whitespace();
        let hash = parts.next()?;
        let file = parts.next()?.trim_start_matches('*').trim_start_matches("./");
        (file == asset && hash.len() == 64).then(|| hash.to_ascii_lowercase())
    })
}

const RELEASES: &str = "https://github.com/ollama/ollama/releases/latest/download";

async fn download_ollama(report: impl Fn(&'static str, String, Option<f64>)) -> Result<PathBuf> {
    use sha2::{Digest, Sha256};
    use std::io::Write;

    let (asset, into_bin) = asset_for(std::env::consts::OS, std::env::consts::ARCH).ok_or_else(|| t("bots_no_build").to_string())?;
    let c = client();
    let net = |e: reqwest::Error| tf("network_error", &[&e]);
    let sums = c.get(format!("{RELEASES}/sha256sum.txt")).send().await.map_err(net)?.text().await.map_err(net)?;
    let expected = parse_sha256sums(&sums, asset).ok_or_else(|| t("bots_checksum").to_string())?;

    let dir = data_dir();
    let downloads = dir.join("downloads");
    std::fs::create_dir_all(&downloads).map_err(|e| e.to_string())?;
    let archive = downloads.join(asset);
    let part = downloads.join(format!("{asset}.part"));
    let mut r = c.get(format!("{RELEASES}/{asset}")).send().await.map_err(net)?;
    if !r.status().is_success() {
        return Err(tf("server_error", &[&r.status().as_u16()]));
    }
    let total = r.content_length().unwrap_or(0);
    let mut file = std::fs::File::create(&part).map_err(|e| e.to_string())?;
    let mut hasher = Sha256::new();
    let (mut done, mut shown) = (0u64, -1i64);
    while let Some(chunk) = r.chunk().await.map_err(net)? {
        file.write_all(&chunk).map_err(|e| e.to_string())?;
        hasher.update(&chunk);
        done += chunk.len() as u64;
        let pct = if total > 0 { (done * 100 / total) as i64 } else { -1 };
        if pct != shown {
            shown = pct;
            report("progress", tf("bots_download", &[&mb(done), &mb(total)]), (total > 0).then_some(pct as f64));
        }
    }
    drop(file);
    if hex::encode(hasher.finalize()) != expected {
        let _ = std::fs::remove_file(&part);
        return Err(t("bots_checksum").into());
    }
    std::fs::rename(&part, &archive).map_err(|e| e.to_string())?;

    report("step", t("bots_unpacking").into(), None);
    let target = dir.join("ollama");
    let tmp = dir.join("ollama.tmp");
    let _ = std::fs::remove_dir_all(&tmp);
    let unpack_to = if into_bin { tmp.join("bin") } else { tmp.clone() };
    std::fs::create_dir_all(&unpack_to).map_err(|e| e.to_string())?;
    let (a, u) = (archive.clone(), unpack_to.clone());
    // the system tar: bsdtar on macOS and Windows 10+ (also reads .zip), GNU tar + zstd on Linux
    let out = tokio::task::spawn_blocking(move || {
        let mut cmd = Command::new("tar");
        cmd.arg("-xf").arg(&a).arg("-C").arg(&u).stdin(Stdio::null());
        hide_window(&mut cmd);
        cmd.output()
    })
    .await
    .map_err(|e| e.to_string())?
    .map_err(|e| tf("bots_unpack_failed", &[&e]))?;
    if !out.status.success() {
        return Err(tf("bots_unpack_failed", &[&String::from_utf8_lossy(&out.stderr).trim()]));
    }
    let _ = std::fs::remove_dir_all(&target);
    std::fs::rename(&tmp, &target).map_err(|e| e.to_string())?;
    let _ = std::fs::remove_file(&archive);
    let exe = exe_name();
    [target.join("bin").join(exe), target.join(exe)]
        .into_iter()
        .find(|p| p.is_file())
        .ok_or_else(|| tf("bots_unpack_failed", &[&exe]))
}

fn mb(bytes: u64) -> String {
    format!("{:.0} MB", bytes as f64 / 1_048_576.0)
}

fn gb(bytes: u64) -> String {
    format!("{:.1} GB", bytes as f64 / GIB as f64)
}

// ------------------------------------------------------------------------------------------------ state

/// What the tab chose, kept in the launcher's config folder (bots.json).
#[derive(Clone, Debug, Default, Serialize, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct BotsSettings {
    pub on: bool,
    pub tier: String,
    pub model: String,
    /// Models this tab downloaded: the only ones "Remove models" deletes.
    pub pulled: Vec<String>,
    /// The built-in realm's mode: "server" or "local" once chosen in the tab; "" follows the website (see
    /// resolve_mode).
    pub mode: String,
    /// The other realms' modes, by realm id: each realm's Server mode manages that realm's own cluster, so a test
    /// realm chosen in the tab never changes what the live realm's bots use.
    pub modes: std::collections::BTreeMap<String, String>,
}

impl BotsSettings {
    fn path() -> PathBuf {
        config_dir().join("bots.json")
    }

    /// The mode chosen for the active realm ("" when none was).
    pub fn realm_mode(&self) -> String {
        match crate::config::active_realm().as_str() {
            "" | crate::config::BUILTIN_REALM => self.mode.clone(),
            id => self.modes.get(id).cloned().unwrap_or_default(),
        }
    }

    fn set_realm_mode(&mut self, mode: String) {
        match crate::config::active_realm().as_str() {
            "" | crate::config::BUILTIN_REALM => self.mode = mode,
            id => {
                self.modes.insert(id.to_string(), mode);
            }
        }
    }

    pub fn load() -> Self {
        std::fs::read(Self::path()).ok().and_then(|d| serde_json::from_slice(&d).ok()).unwrap_or_default()
    }

    fn save(&self) -> Result<()> {
        std::fs::create_dir_all(config_dir()).map_err(|e| e.to_string())?;
        std::fs::write(Self::path(), serde_json::to_vec_pretty(self).unwrap()).map_err(|e| e.to_string())
    }
}

#[derive(Clone, Debug, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Status {
    /// An Ollama answers on 127.0.0.1:11434.
    pub running: bool,
    pub version: Option<String>,
    /// It is the one this launcher started.
    pub managed: bool,
    /// Ollama runs and the alias exists: the bots can chat.
    pub on: bool,
    /// The model the alias points at.
    pub model: Option<String>,
    /// The tier of that model (the one chosen in the tab, or the catalog's).
    pub tier: Option<String>,
    pub installed: Vec<Installed>,
    /// Where Ollama was found (None: it would be downloaded).
    pub binary: Option<String>,
    pub settings: BotsSettings,
}

pub async fn status() -> Status {
    let c = client();
    let version = version(&c).await;
    let installed = if version.is_some() { tags(&c).await.unwrap_or_default() } else { Vec::new() };
    let model = alias_target(&installed);
    let settings = BotsSettings::load();
    let tier = model.as_deref().and_then(|m| {
        if same_model(m, &settings.model) && !settings.tier.is_empty() {
            Some(settings.tier.clone())
        } else {
            catalog_model(m).and_then(|c| c.tier).map(String::from)
        }
    });
    let (managed, binary) = tokio::task::spawn_blocking(|| (managed_pid().is_some(), find_binary()))
        .await
        .unwrap_or((false, None));
    Status {
        running: version.is_some(),
        on: version.is_some() && model.is_some(),
        version,
        managed,
        model,
        tier,
        installed: installed.into_iter().filter(|m| !is_alias(&m.name)).collect(),
        binary: binary.map(|b| b.display().to_string()),
        settings,
    }
}

#[derive(Clone, Serialize)]
#[serde(rename_all = "camelCase")]
struct BotsEvent {
    kind: &'static str,
    message: String,
    percent: Option<f64>,
}

fn emit(app: &AppHandle, kind: &'static str, message: impl Into<String>, percent: Option<f64>) {
    let _ = app.emit("bots", BotsEvent { kind, message: message.into(), percent });
}

static BUSY: AtomicBool = AtomicBool::new(false);

struct Busy;

impl Busy {
    fn take() -> Result<Self> {
        if BUSY.swap(true, Ordering::SeqCst) {
            return Err(t("bots_busy").into());
        }
        Ok(Busy)
    }
}

impl Drop for Busy {
    fn drop(&mut self) {
        BUSY.store(false, Ordering::SeqCst);
    }
}

async fn wait_until(c: &reqwest::Client, up: bool, seconds: u64) -> bool {
    for _ in 0..seconds * 2 {
        if version(c).await.is_some() == up {
            return true;
        }
        tokio::time::sleep(Duration::from_millis(500)).await;
    }
    false
}

/// An Ollama on 127.0.0.1:11434: the one already running, else one started here (downloaded first if allowed).
async fn ensure_running(app: Option<&AppHandle>, c: &reqwest::Client, workers: u32) -> Result<bool> {
    if version(c).await.is_some() {
        return Ok(true);
    }
    let binary = match tokio::task::spawn_blocking(find_binary).await.map_err(|e| e.to_string())? {
        Some(b) => b,
        None => match app {
            Some(app) => {
                emit(app, "step", t("bots_download_start"), None);
                download_ollama(|kind, message, percent| emit(app, kind, message, percent)).await?
            }
            None => return Ok(false),
        },
    };
    if let Some(app) = app {
        emit(app, "step", t("bots_starting"), None);
    }
    start_serve(&binary, workers)?;
    if !wait_until(c, true, 30).await {
        return Err(tf("bots_not_started", &[&data_dir().join("ollama-serve.log").display()]));
    }
    Ok(true)
}

// ------------------------------------------------------------------------------------------------ commands

#[tauri::command]
pub async fn bots_hardware() -> Result<Hardware> {
    tokio::task::spawn_blocking(hardware).await.map_err(|e| e.to_string())
}

#[tauri::command]
pub fn bots_catalog() -> &'static [Model] {
    CATALOG
}

/// Remembers the mode chosen in the tab ("server" or "local").
#[tauri::command]
pub fn bots_set_mode(mode: String) -> Result<()> {
    if !["server", "local"].contains(&mode.as_str()) {
        return Err(t("admin_invalid").into());
    }
    let mut settings = BotsSettings::load();
    settings.set_realm_mode(mode);
    settings.save()
}

#[tauri::command]
pub async fn bots_status() -> Status {
    status().await
}

/// "Check and turn on": Ollama (found, else downloaded), started on 127.0.0.1:11434, the model pulled if missing,
/// the alias pointed at it, the model loaded once.
#[tauri::command]
pub async fn bots_enable(app: AppHandle, tier: String, model: String) -> Result<Status> {
    let _busy = Busy::take()?;
    let model = model.trim().to_string();
    if !valid_model(&model) || is_alias(&model) {
        return Err(t("bots_bad_model").into());
    }
    let tier = if TIERS.contains(&tier.as_str()) { tier } else { String::new() };
    let workers = catalog_model(&model).map(|m| m.workers).unwrap_or(2);
    let c = client();
    emit(&app, "step", t("bots_finding"), None);
    ensure_running(Some(&app), &c, workers).await?;

    let mut settings = BotsSettings::load();
    if !is_installed(&tags(&c).await?, &model) {
        emit(&app, "progress", tf("bots_pulling", &[&model]), Some(0.0));
        pull(&c, &model, |p| {
            let (done, total) = p.bytes();
            let text = if total > 0 { tf("bots_pulling_bytes", &[&model, &gb(done), &gb(total)]) } else { tf("bots_pulling", &[&model]) };
            emit(&app, "progress", text, p.percent());
        })
        .await?;
        if !settings.pulled.iter().any(|p| same_model(p, &model)) {
            settings.pulled.push(model.clone());
        }
        settings.save()?;
    }

    emit(&app, "step", tf("bots_alias", &[&model]), None);
    if alias_target(&tags(&c).await?).is_some() {
        delete(&c, ALIAS).await?;
    }
    copy(&c, &model, ALIAS).await?;
    emit(&app, "step", tf("bots_warming", &[&model]), None);
    warm(&c).await?;

    settings.on = true;
    settings.tier = tier;
    settings.model = model.clone();
    settings.save()?;
    emit(&app, "done", tf("bots_ready", &[&model]), None);
    Ok(status().await)
}

/// "Turn off": the alias goes (the bridge then falls back to the bots' usual lines, even with an Ollama this
/// launcher does not own), and the Ollama this launcher started stops. Models stay.
#[tauri::command]
pub async fn bots_disable() -> Result<Status> {
    let _busy = Busy::take()?;
    let c = client();
    if version(&c).await.is_some() && alias_target(&tags(&c).await?).is_some() {
        delete(&c, ALIAS).await?;
    }
    stop_managed(&c).await;
    let mut settings = BotsSettings::load();
    settings.on = false;
    settings.save()?;
    Ok(status().await)
}

/// At launcher exit: stops the Ollama this launcher started (never one it found running), so quitting the launcher
/// leaves nothing behind. Bot chat is on again at the next start (bots_resume), since the saved choice is kept.
pub fn stop_on_exit() {
    if let Some(pid) = managed_pid() {
        kill(pid);
    }
    let _ = std::fs::remove_file(pid_file());
}

async fn stop_managed(c: &reqwest::Client) {
    if let Ok(Some(pid)) = tokio::task::spawn_blocking(managed_pid).await {
        let _ = tokio::task::spawn_blocking(move || kill(pid)).await;
        wait_until(c, false, 10).await;
    }
    let _ = std::fs::remove_file(pid_file());
}

/// "Remove models": deletes the alias and the models this tab downloaded (never models that were on the PC
/// before), then turns bot chat off.
#[tauri::command]
pub async fn bots_remove(app: AppHandle) -> Result<Status> {
    let _busy = Busy::take()?;
    let c = client();
    let mut settings = BotsSettings::load();
    if ensure_running(None, &c, 1).await? {
        let installed = tags(&c).await?;
        if alias_target(&installed).is_some() {
            delete(&c, ALIAS).await?;
        }
        for model in settings.pulled.clone() {
            if is_installed(&installed, &model) {
                emit(&app, "step", tf("bots_removing", &[&model]), None);
                delete(&c, &model).await?;
            }
            settings.pulled.retain(|p| !same_model(p, &model));
            settings.save()?;
        }
    }
    stop_managed(&c).await;
    settings.on = false;
    settings.save()?;
    Ok(status().await)
}

/// At launch: bot chat was left on, so Ollama is started again (never downloaded here) and the alias put back.
#[tauri::command]
pub async fn bots_resume() -> Status {
    let settings = BotsSettings::load();
    if settings.on && valid_model(&settings.model) {
        if let Ok(_busy) = Busy::take() {
            let c = client();
            let workers = catalog_model(&settings.model).map(|m| m.workers).unwrap_or(2);
            if let Ok(true) = ensure_running(None, &c, workers).await {
                if let Ok(installed) = tags(&c).await {
                    if alias_target(&installed).is_none() && is_installed(&installed, &settings.model) {
                        let _ = copy(&c, &settings.model, ALIAS).await;
                    }
                }
            }
        }
    }
    status().await
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn mode_follows_the_choice_then_the_website() {
        assert_eq!(resolve_mode("", Some(true)), "server");
        assert_eq!(resolve_mode("", Some(false)), "local");
        assert_eq!(resolve_mode("", None), "local");
        assert_eq!(resolve_mode("local", Some(true)), "local");
        assert_eq!(resolve_mode("server", Some(false)), "server");
        assert_eq!(resolve_mode("server", None), "server");
        assert_eq!(resolve_mode("other", Some(true)), "server");
        // an old bots.json has no mode
        let s: BotsSettings = serde_json::from_str(r#"{"on":true,"tier":"cpu","model":"llama3.2:1b","pulled":[]}"#).unwrap();
        assert_eq!(s.mode, "");
    }

    #[test]
    fn models_over_4_gb_are_too_slow_on_the_server() {
        let slow = |name| catalog_model(name).unwrap().server_slow;
        assert!(!slow(SERVER_MODEL));
        assert!(!slow("llama3.2:1b"));
        assert!(!slow("qwen3.5:4b"));
        assert!(slow("llama3.1:8b"));
        assert!(slow("gemma4:e2b"));
        assert!(slow("qwen2.5:14b"));
        assert!(!server_slow(2_019_393_189));
        assert!(!server_slow(4_000_000_000));
        assert!(server_slow(4_920_753_328));
        assert!(server_slow(9_000_000_000));
        // the UI reads camelCase
        assert_eq!(serde_json::to_value(catalog_model("llama3.1:8b").unwrap()).unwrap()["serverSlow"], true);
    }

    #[test]
    fn tier_follows_graphics_memory() {
        assert_eq!(tier_for(0), "cpu");
        assert_eq!(tier_for(2 * GIB), "cpu");
        assert_eq!(tier_for(4 * GIB), "low");
        assert_eq!(tier_for(6 * GIB), "low");
        assert_eq!(tier_for(8 * GIB), "med");
        assert_eq!(tier_for(12 * GIB), "med");
        // a 16 GB card as nvidia-smi reports it
        assert_eq!(tier_for(16376 << 20), "high");
        assert_eq!(tier_for(96 * GIB), "high");
    }

    #[test]
    fn apple_unified_memory_share() {
        assert_eq!(unified_graphics(128 * GIB), 96 * GIB);
        assert_eq!(tier_for(unified_graphics(128 * GIB)), "high");
        assert_eq!(tier_for(unified_graphics(24 * GIB)), "high");
        assert_eq!(tier_for(unified_graphics(16 * GIB)), "med");
        assert_eq!(tier_for(unified_graphics(8 * GIB)), "low");
    }

    #[test]
    fn every_tier_has_one_model() {
        for tier in TIERS {
            assert_eq!(CATALOG.iter().filter(|m| m.tier == Some(tier)).count(), 1, "{tier}");
        }
        let tier_model = |tier| CATALOG.iter().find(|m| m.tier == Some(tier)).unwrap();
        assert_eq!(tier_model("high").name, "gemma4:12b");
        assert_eq!(tier_model("cpu").card_gb, 0);
        assert!(CATALOG.iter().all(|m| valid_model(m.name)));
    }

    #[test]
    fn graphics_memory_from_tools() {
        assert_eq!(parse_nvidia_smi("8192\n24576\n"), 24576 << 20);
        assert_eq!(parse_nvidia_smi("[N/A]\n"), 0);
        let reg = "\r\nHKEY_LOCAL_MACHINE\\SYSTEM\\...\\0000\r\n    HardwareInformation.qwMemorySize    REG_QWORD    0x200000000\r\n\r\n\
                   HKEY_LOCAL_MACHINE\\SYSTEM\\...\\0001\r\n    HardwareInformation.qwMemorySize    REG_QWORD    0x400000000\r\n\r\nEnd of search: 2 match(es) found.\r\n";
        assert_eq!(parse_reg_qwords(reg), 16 * GIB);
        assert_eq!(parse_reg_qwords("ERROR: The system was unable to find the specified registry key or value."), 0);
    }

    const TAGS: &str = r#"{"models":[
        {"name":"forevercore-bots:latest","model":"forevercore-bots:latest","size":8988124069,"digest":"7cdf5a0187d5c58cc5d369b255592f7841d1c4696d45a8c8a9489440385b22f6"},
        {"name":"qwen2.5:14b","model":"qwen2.5:14b","size":8988124069,"digest":"7cdf5a0187d5c58cc5d369b255592f7841d1c4696d45a8c8a9489440385b22f6","details":{"family":"qwen2"}},
        {"name":"llama3.2:1b","model":"llama3.2:1b","size":1321098329,"digest":"baf6a787fdffd633537aa2eb51cfd54cb93ff08e28040095462bb63daf552878"}]}"#;

    #[test]
    fn alias_points_at_the_model_with_its_digest() {
        let installed = parse_tags(TAGS).unwrap();
        assert_eq!(installed.len(), 3);
        assert_eq!(alias_target(&installed).as_deref(), Some("qwen2.5:14b"));
        assert!(is_installed(&installed, "llama3.2:1b"));
        assert!(!is_installed(&installed, "gemma4:12b"));
        // no alias
        assert_eq!(alias_target(&installed[1..]), None);
        // an alias whose model was removed still counts as the alias
        assert_eq!(alias_target(&installed[..1]).as_deref(), Some(ALIAS));
        assert_eq!(parse_tags("{}").unwrap(), Vec::new());
        assert!(parse_tags("not json").is_err());
    }

    #[test]
    fn names_compare_with_the_default_tag() {
        assert!(same_model("forevercore-bots", "forevercore-bots:latest"));
        assert!(same_model("Llama3.2:1B", "llama3.2:1b"));
        assert!(!same_model("llama3.2:1b", "llama3.2:3b"));
        assert!(valid_model("hf.co/org/model:Q4_K_M"));
        assert!(!valid_model("--help"));
        assert!(!valid_model("a b"));
        assert!(!valid_model(""));
    }

    #[test]
    fn pull_stream_progress() {
        let mut p = PullProgress::default();
        p.feed(r#"{"status":"pulling manifest"}"#).unwrap();
        assert_eq!(p.percent(), None);
        p.feed(r#"{"status":"pulling aaa","digest":"sha256:aaa","total":800}"#).unwrap();
        p.feed(r#"{"status":"pulling aaa","digest":"sha256:aaa","total":800,"completed":400}"#).unwrap();
        p.feed(r#"{"status":"pulling bbb","digest":"sha256:bbb","total":200,"completed":200}"#).unwrap();
        assert_eq!(p.bytes(), (600, 1000));
        assert_eq!(p.percent(), Some(60.0));
        p.feed("").unwrap();
        p.feed(r#"{"status":"verifying sha256 digest"}"#).unwrap();
        assert!(!p.done);
        p.feed(r#"{"status":"success"}"#).unwrap();
        assert!(p.done);
        assert_eq!(p.percent(), Some(100.0));
        assert_eq!(p.feed(r#"{"error":"pull model manifest: file does not exist"}"#).unwrap_err(), "pull model manifest: file does not exist");
    }

    #[test]
    fn every_message_key_exists() {
        let source = include_str!("bots.rs");
        let mut keys = 0;
        for call in ["t(\"", "tf(\""] {
            for (i, _) in source.match_indices(call) {
                // a call of t / tf, not the end of another name (output("nvidia-smi"...)
                let before = source[..i].chars().last().unwrap_or(' ');
                if before.is_alphanumeric() || before == '_' {
                    continue;
                }
                let key = source[i + call.len()..].split('"').next().unwrap();
                keys += 1;
                assert!(!crate::i18n::t(key).is_empty(), "missing message {key}");
            }
        }
        assert!(keys > 15, "found only {keys} keys: the scan is broken");
    }

    #[test]
    fn release_assets_and_checksums() {
        assert_eq!(asset_for("macos", "aarch64"), Some(("ollama-darwin.tgz", true)));
        assert_eq!(asset_for("linux", "x86_64"), Some(("ollama-linux-amd64.tar.zst", false)));
        assert_eq!(asset_for("windows", "aarch64"), Some(("ollama-windows-arm64.zip", false)));
        assert_eq!(asset_for("freebsd", "x86_64"), None);
        let sums = "540e14f8a23d49aa0af3fdcd558e920834482b0c8dfcb8d61ae6356a923dd988  ./OllamaSetup.exe\n\
                    8c07d3b7cdc20d8d5a5e129b44f2001e1bd55a06623c448ddcfa91673103f0a8  ./ollama-windows-amd64.zip\n";
        assert_eq!(
            parse_sha256sums(sums, "ollama-windows-amd64.zip").as_deref(),
            Some("8c07d3b7cdc20d8d5a5e129b44f2001e1bd55a06623c448ddcfa91673103f0a8")
        );
        assert_eq!(parse_sha256sums(sums, "ollama-darwin.tgz"), None);
    }
}

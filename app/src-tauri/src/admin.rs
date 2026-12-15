//! Server tab: the website's admin API (`<website>/api/admin/...`), for server administrators only (a game account
//! at security 3, see `api::LauncherLogin::is_admin`). Calls carry the launcher token of the saved session as
//! `Authorization: Bearer <token>`; the website checks it and the account's level itself, so hiding the tab is only
//! for comfort, never the protection.

use crate::config::Session;
use crate::i18n::{t, tf};
use crate::AppState;
use serde::de::DeserializeOwned;
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use std::time::Duration;
use tauri::State;

type Result<T> = std::result::Result<T, String>;

pub const ACTIONS: [&str; 3] = ["start", "stop", "restart"];
pub const COMPONENTS: [&str; 3] = ["all", "worldserver", "bnetserver"];
pub const MAX_SECURITY: u8 = 3;

/// `GET /api/admin/me`
#[derive(Debug, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct Me {
    pub admin: bool,
    pub accounts: Vec<MeAccount>,
}

#[derive(Debug, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct MeAccount {
    /// Number or string, as the website sends it.
    pub id: Value,
    pub name: String,
    pub security: u8,
}

/// `GET /api/admin/status`
#[derive(Debug, Default, Serialize, Deserialize)]
#[serde(default, rename_all(serialize = "camelCase"))]
pub struct Status {
    /// "kubernetes", or "none" when the website cannot start or stop the server.
    pub orchestrator: String,
    pub components: Vec<Component>,
    pub players_online: u32,
    pub players: Vec<String>,
    pub bots_online: u32,
    pub realm: Realm,
}

#[derive(Debug, Serialize, Deserialize)]
#[serde(default)]
pub struct Component {
    pub name: String,
    /// running, stopped, starting or unknown
    pub state: String,
    pub ready: bool,
    pub replicas: i64,
    pub image: String,
    pub restarts: i64,
    pub since: Option<String>,
}

impl Default for Component {
    fn default() -> Self {
        Self { name: String::new(), state: "unknown".into(), ready: false, replicas: 0, image: String::new(), restarts: 0, since: None }
    }
}

#[derive(Debug, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct Realm {
    pub name: String,
    pub online: bool,
}

/// `POST /api/admin/console`
#[derive(Debug, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct ConsoleReply {
    pub ok: bool,
    pub output: String,
}

#[derive(Debug, Default, Deserialize)]
#[serde(default)]
struct AccountReply {
    account: String,
}

/// `GET /api/admin/settings`: the server settings an admin can change, by group.
#[derive(Debug, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct ServerSettings {
    /// "kubernetes", or "none" when the website cannot apply settings (they are then shown read-only).
    pub orchestrator: String,
    pub groups: Vec<SettingGroup>,
}

#[derive(Debug, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct SettingGroup {
    /// bots, rates, realm (others are shown with their raw id)
    pub id: String,
    pub settings: Vec<Setting>,
}

#[derive(Debug, Default, Serialize, Deserialize)]
#[serde(default, rename_all(serialize = "camelCase"))]
pub struct Setting {
    pub key: String,
    /// "settings.<group>.<name>", translated by the UI; an unknown one shows `key`.
    pub label_key: String,
    /// bool, int, float, string or builds (comma-separated client build numbers)
    #[serde(rename = "type")]
    pub kind: String,
    /// null: the server default is used.
    pub value: Value,
    pub default: Value,
    pub min: Option<f64>,
    pub max: Option<f64>,
    /// The component that reads it: worldserver, bnetserver or all.
    pub restart: String,
    /// env or override
    pub source: String,
}

/// `GET /api/admin/bots/model`: the bots' chat model in the server's cluster (the Bots tab's Server mode).
#[derive(Debug, Default, Serialize, Deserialize)]
#[serde(default, rename_all(serialize = "camelCase"))]
pub struct BotsModel {
    /// The website runs in the server's cluster and can manage its Ollama.
    pub in_cluster: bool,
    /// The server's bot bridge is on (Server > Settings, bots).
    pub bridge_on: bool,
    pub bridge_url: String,
    /// The model the bridge asks for ("" when none).
    pub active_model: String,
    pub ollama: ClusterOllama,
    pub models: Vec<ClusterModel>,
    /// The download in progress (or the last one), None when there was none.
    pub pull: Option<ModelPull>,
    /// The launcher's own: the mode the tab opens in (see bots::resolve_mode) and the model suggested for the
    /// server's CPU. Not sent by the website.
    #[serde(skip_deserializing)]
    pub mode: String,
    #[serde(skip_deserializing)]
    pub suggested: String,
}

#[derive(Debug, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct ClusterOllama {
    /// 0: turned off.
    pub replicas: i64,
    pub ready: bool,
    pub image: String,
    /// The website could talk to it.
    pub reachable: bool,
    pub version: Option<String>,
}

#[derive(Debug, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct ClusterModel {
    pub name: String,
    /// Bytes.
    pub size: u64,
    pub modified: String,
    /// Too slow on the server's CPU (bots::server_slow); computed here.
    #[serde(skip_deserializing)]
    pub slow: bool,
}

#[derive(Debug, Default, Serialize, Deserialize)]
#[serde(default)]
pub struct ModelPull {
    pub model: String,
    pub status: String,
    pub completed: u64,
    pub total: u64,
    pub done: bool,
    pub error: Option<String>,
    pub started: String,
}

/// After "Select": the components to restart for the bots to use the new model, and the one restart that covers
/// them (as for a settings save).
#[derive(Debug, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct ModelSelected {
    pub restart: Vec<String>,
    #[serde(skip_deserializing)]
    pub component: Option<String>,
}

/// Result of `PUT /api/admin/settings`: saved (with the components to restart for it to apply), or one setting
/// refused by the website (400 invalid_setting), which the UI shows next to that field.
#[derive(Debug, Default, PartialEq, Serialize)]
pub struct SaveOutcome {
    pub ok: bool,
    pub restart: Vec<String>,
    /// The component to restart for all of `restart` at once (all, worldserver or bnetserver), None if nothing.
    pub component: Option<String>,
    pub error: Option<InvalidSetting>,
}

#[derive(Debug, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct InvalidSetting {
    pub key: String,
    pub reason: String,
}

#[derive(Default, Deserialize)]
#[serde(default)]
struct SaveReply {
    restart: Vec<String>,
}

/// Result of a start / stop / restart: done, or refused because real players are online (`players`), in which case
/// the UI asks and sends it again with `force`.
#[derive(Debug, PartialEq, Serialize)]
pub struct ServerOutcome {
    pub ok: bool,
    pub players: Vec<String>,
}

/// What went wrong with an admin API call.
#[derive(Debug, PartialEq)]
pub enum Failure {
    /// 401: the launcher token is no longer valid.
    Expired,
    /// 403: the account is not (or no longer) an administrator.
    Forbidden,
    /// 501: the website cannot start or stop the server (orchestrator "none").
    NotSupported,
    /// 409: real players are online.
    PlayersOnline(Vec<String>),
    /// 4xx with {"error": "..."}.
    Refused(String),
    Http(u16),
    Unexpected,
}

#[derive(Default, Deserialize)]
#[serde(default)]
struct ErrorBody {
    error: String,
    players: Vec<String>,
    key: String,
    reason: String,
}

/// Reads an answer of the admin API: the JSON body on 2xx, else the failure it describes.
pub fn parse<T: DeserializeOwned>(status: u16, text: &str) -> std::result::Result<T, Failure> {
    match status {
        200..=299 => serde_json::from_str(text).map_err(|_| Failure::Unexpected),
        401 => Err(Failure::Expired),
        403 => Err(Failure::Forbidden),
        501 => Err(Failure::NotSupported),
        _ => {
            let body: ErrorBody = serde_json::from_str(text).unwrap_or_default();
            match (status, body.error.as_str()) {
                (409, "players_online") => Err(Failure::PlayersOnline(body.players)),
                (_, "not_supported") => Err(Failure::NotSupported),
                (400..=499, e) if !e.is_empty() => Err(Failure::Refused(body.error)),
                _ => Err(Failure::Http(status)),
            }
        }
    }
}

/// A start / stop / restart answer: 409 players_online is an outcome the UI confirms, not an error.
pub fn parse_server(status: u16, text: &str) -> std::result::Result<ServerOutcome, Failure> {
    match parse::<Value>(status, text) {
        Ok(_) => Ok(ServerOutcome { ok: true, players: Vec::new() }),
        Err(Failure::PlayersOnline(players)) => Ok(ServerOutcome { ok: false, players }),
        Err(f) => Err(f),
    }
}

/// The request body of a start / stop / restart, or None when the action or the component is not one of the API's.
pub fn server_body(action: &str, component: &str, force: bool) -> Option<Value> {
    (ACTIONS.contains(&action) && COMPONENTS.contains(&component))
        .then(|| json!({"action": action, "component": component, "force": force}))
}

pub fn account_body(email: &str, password: &str, security: u8) -> Option<Value> {
    let email = email.trim();
    (email.contains('@') && !password.is_empty() && security <= MAX_SECURITY)
        .then(|| json!({"email": email, "password": password, "security": security}))
}

/// The body of a settings save: only the changed settings, each a bool, number or string, or null to go back to the
/// server default. None when there is nothing to send or a value is not one of those.
pub fn settings_body(values: &serde_json::Map<String, Value>) -> Option<Value> {
    let valid = |(k, v): (&String, &Value)| {
        !k.trim().is_empty() && matches!(v, Value::Null | Value::Bool(_) | Value::Number(_) | Value::String(_))
    };
    (!values.is_empty() && values.iter().all(valid)).then(|| json!({"values": values}))
}

/// The one restart that covers every component in `restart`: the whole server when it names both or "all".
pub fn restart_component(restart: &[String]) -> Option<String> {
    let has = |c: &str| restart.iter().any(|r| r == c);
    if has("all") || (has("worldserver") && has("bnetserver")) {
        Some("all".into())
    } else {
        ["worldserver", "bnetserver"].into_iter().find(|c| has(c)).map(String::from)
    }
}

/// A settings save answer: 400 invalid_setting is an outcome the UI shows on the field, not an error.
pub fn parse_save(status: u16, text: &str) -> std::result::Result<SaveOutcome, Failure> {
    if status == 400 {
        let body: ErrorBody = serde_json::from_str(text).unwrap_or_default();
        if body.error == "invalid_setting" {
            let error = InvalidSetting { key: body.key, reason: body.reason };
            return Ok(SaveOutcome { error: Some(error), ..Default::default() });
        }
    }
    let reply: SaveReply = parse(status, text)?;
    let component = restart_component(&reply.restart);
    Ok(SaveOutcome { ok: true, restart: reply.restart, component, error: None })
}

/// The bots' model answer, with what the launcher adds: the size warnings, the suggestion and the tab's mode.
pub fn parse_bots_model(status: u16, text: &str, saved_mode: &str) -> std::result::Result<BotsModel, Failure> {
    let mut m: BotsModel = parse(status, text)?;
    for model in &mut m.models {
        model.slow = crate::bots::server_slow(model.size);
    }
    m.suggested = crate::bots::SERVER_MODEL.into();
    m.mode = crate::bots::resolve_mode(saved_mode, Some(m.in_cluster)).into();
    Ok(m)
}

pub fn parse_model_selected(status: u16, text: &str) -> std::result::Result<ModelSelected, Failure> {
    let mut r: ModelSelected = parse(status, text)?;
    r.component = restart_component(&r.restart);
    Ok(r)
}

/// A model name the website can be asked about: Ollama's characters only (they are all safe in a URL path), and
/// never the launcher's local alias.
pub fn model_name(name: &str) -> Option<&str> {
    let name = name.trim();
    (crate::bots::valid_model(name) && !crate::bots::is_alias(name)).then_some(name)
}

/// The message key for the refusals of the bots' model calls, None for the others (the usual admin messages).
pub fn model_refusal(failure: &Failure) -> Option<&'static str> {
    match failure {
        Failure::Refused(e) => match e.as_str() {
            "pull_running" => Some("bots_srv_pull_running"),
            "model_active" => Some("bots_srv_model_active"),
            "model_not_installed" => Some("bots_srv_model_not_installed"),
            "not_found" | "model_not_found" => Some("bots_srv_model_missing"),
            _ => None,
        },
        Failure::Http(404) => Some("bots_srv_model_missing"),
        Failure::NotSupported => Some("bots_srv_not_supported"),
        _ => None,
    }
}

struct Client {
    http: reqwest::Client,
    base: String,
    token: String,
}

impl Client {
    /// The configured website and the saved session's token.
    fn new(state: &AppState) -> Result<Self> {
        let website = state.settings.lock().unwrap().server.website.trim().trim_end_matches('/').to_string();
        if website.is_empty() {
            return Err(t("admin_no_website").into());
        }
        let session = Session::load().ok_or(t("login_first"))?;
        let http = reqwest::Client::builder()
            .connect_timeout(Duration::from_secs(5))
            .timeout(Duration::from_secs(30))
            .build()
            .map_err(|e| e.to_string())?;
        Ok(Self { http, base: format!("{website}/api/admin"), token: session.token })
    }

    /// GET without a body, POST with one.
    async fn call(&self, path: &str, body: Option<Value>) -> Result<(u16, String)> {
        let method = if body.is_some() { reqwest::Method::POST } else { reqwest::Method::GET };
        self.send(method, path, body).await
    }

    async fn send(&self, method: reqwest::Method, path: &str, body: Option<Value>) -> Result<(u16, String)> {
        let mut req = self.http.request(method, format!("{}{path}", self.base));
        if let Some(b) = body {
            req = req.json(&b);
        }
        let res = req.bearer_auth(&self.token).send().await.map_err(describe)?;
        let status = res.status().as_u16();
        Ok((status, res.text().await.map_err(describe)?))
    }
}

fn describe(e: reqwest::Error) -> String {
    if e.is_connect() || e.is_timeout() {
        t("admin_unreachable").into()
    } else {
        tf("network_error", &[&e])
    }
}

/// The message for a failure; an expired session is forgotten (back to the login view) and a refused admin loses
/// the admin tools.
fn fail(state: &AppState, failure: Failure) -> String {
    match failure {
        Failure::Expired => {
            Session::clear();
            crate::set_admin(state, false);
            t("session_expired").into()
        }
        Failure::Forbidden => {
            crate::set_admin(state, false);
            t("admin_forbidden").into()
        }
        Failure::NotSupported => t("admin_not_supported").into(),
        Failure::PlayersOnline(players) => tf("admin_players_online", &[&players.join(", ")]),
        Failure::Refused(e) => tf("admin_refused_by_site", &[&e]),
        Failure::Http(status) => tf("admin_http", &[&status]),
        Failure::Unexpected => t("unexpected_site").into(),
    }
}

async fn get<T: DeserializeOwned>(state: &AppState, path: &str, body: Option<Value>) -> Result<T> {
    let (status, text) = Client::new(state)?.call(path, body).await?;
    parse(status, &text).map_err(|f| fail(state, f))
}

#[tauri::command]
pub async fn admin_me(state: State<'_, AppState>) -> Result<Me> {
    let me: Me = get(&state, "/me", None).await?;
    if !me.admin {
        return Err(fail(&state, Failure::Forbidden));
    }
    Ok(me)
}

#[tauri::command]
pub async fn admin_status(state: State<'_, AppState>) -> Result<Status> {
    get(&state, "/status", None).await
}

#[tauri::command]
pub async fn admin_server(state: State<'_, AppState>, action: String, component: String, force: bool) -> Result<ServerOutcome> {
    let body = server_body(&action, &component, force).ok_or(t("admin_invalid"))?;
    let (status, text) = Client::new(&state)?.call("/server", Some(body)).await?;
    parse_server(status, &text).map_err(|f| fail(&state, f))
}

/// Creates a game account; returns its name.
#[tauri::command]
pub async fn admin_create_account(state: State<'_, AppState>, email: String, password: String, security: u8) -> Result<String> {
    let body = account_body(&email, &password, security).ok_or(t("admin_invalid"))?;
    let reply: AccountReply = get(&state, "/accounts", Some(body)).await?;
    Ok(reply.account)
}

#[tauri::command]
pub async fn admin_console(state: State<'_, AppState>, command: String) -> Result<ConsoleReply> {
    let command = command.trim();
    if command.is_empty() {
        return Err(t("admin_invalid").into());
    }
    get(&state, "/console", Some(json!({"command": command}))).await
}

/// Settings failures: 501 says settings, not start / stop, are what the website cannot do.
fn settings_fail(state: &AppState, failure: Failure) -> String {
    match failure {
        Failure::NotSupported => t("admin_settings_not_supported").into(),
        f => fail(state, f),
    }
}

#[tauri::command]
pub async fn admin_settings_get(state: State<'_, AppState>) -> Result<ServerSettings> {
    let (status, text) = Client::new(&state)?.call("/settings", None).await?;
    parse(status, &text).map_err(|f| settings_fail(&state, f))
}

/// Saves the changed settings (`values`: key → new value, null for the server default).
#[tauri::command]
pub async fn admin_settings_put(state: State<'_, AppState>, values: serde_json::Map<String, Value>) -> Result<SaveOutcome> {
    let body = settings_body(&values).ok_or(t("admin_invalid"))?;
    let (status, text) = Client::new(&state)?.send(reqwest::Method::PUT, "/settings", Some(body)).await?;
    parse_save(status, &text).map_err(|f| settings_fail(&state, f))
}

fn model_fail(state: &AppState, failure: Failure) -> String {
    match model_refusal(&failure) {
        Some(key) => t(key).into(),
        None => fail(state, failure),
    }
}

/// Sends one bots' model call; the answer's body is not needed.
async fn model_call(state: &AppState, method: reqwest::Method, path: &str, body: Option<Value>) -> Result<()> {
    let (status, text) = Client::new(state)?.send(method, path, body).await?;
    parse::<Value>(status, &text).map(|_| ()).map_err(|f| model_fail(state, f))
}

#[tauri::command]
pub async fn admin_bots_model_get(state: State<'_, AppState>) -> Result<BotsModel> {
    let (status, text) = Client::new(&state)?.call("/bots/model", None).await?;
    let saved = crate::bots::BotsSettings::load().realm_mode();
    parse_bots_model(status, &text, &saved).map_err(|f| model_fail(&state, f))
}

/// Starts downloading `model` into the cluster's Ollama; GET shows the progress.
#[tauri::command]
pub async fn admin_bots_model_pull(state: State<'_, AppState>, model: String) -> Result<()> {
    let model = model_name(&model).ok_or(t("bots_bad_model"))?;
    model_call(&state, reqwest::Method::POST, "/bots/model/pull", Some(json!({"model": model}))).await
}

#[tauri::command]
pub async fn admin_bots_model_delete(state: State<'_, AppState>, name: String) -> Result<()> {
    let name = model_name(&name).ok_or(t("bots_bad_model"))?;
    model_call(&state, reqwest::Method::DELETE, &format!("/bots/model/{name}"), None).await
}

/// Turns the cluster's Ollama on (one replica) or off.
#[tauri::command]
pub async fn admin_bots_model_power(state: State<'_, AppState>, on: bool) -> Result<()> {
    model_call(&state, reqwest::Method::POST, "/bots/ollama", Some(json!({"on": on}))).await
}

/// Points the bots at an installed model; worldserver needs a restart for it (the answer says which component).
#[tauri::command]
pub async fn admin_bots_model_select(state: State<'_, AppState>, model: String) -> Result<ModelSelected> {
    let model = model_name(&model).ok_or(t("bots_bad_model"))?;
    let (status, text) = Client::new(&state)?.call("/bots/model/select", Some(json!({"model": model}))).await?;
    parse_model_selected(status, &text).map_err(|f| model_fail(&state, f))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn me_is_parsed() {
        let me: Me = parse(200, r#"{"admin":true,"accounts":[{"id":5,"name":"1#1","security":3}]}"#).unwrap();
        assert!(me.admin);
        assert_eq!(me.accounts.len(), 1);
        assert_eq!(me.accounts[0].name, "1#1");
        assert_eq!(me.accounts[0].security, 3);
        assert_eq!(me.accounts[0].id, json!(5));
    }

    #[test]
    fn status_is_parsed() {
        let text = r#"{"orchestrator":"kubernetes","components":[
            {"name":"worldserver","state":"running","ready":true,"replicas":1,"image":"forevercore:1.2","restarts":2,"since":"2026-12-12T10:00:00Z"},
            {"name":"bnetserver","state":"starting","ready":false,"replicas":1,"image":"forevercore:1.2","restarts":0,"since":null}],
            "players_online":2,"players":["Arthas","Jaina"],"bots_online":40,"realm":{"name":"Forever","online":true}}"#;
        let s: Status = parse(200, text).unwrap();
        assert_eq!(s.orchestrator, "kubernetes");
        assert_eq!(s.components.len(), 2);
        let w = &s.components[0];
        assert_eq!((w.name.as_str(), w.state.as_str(), w.ready, w.replicas, w.restarts), ("worldserver", "running", true, 1, 2));
        assert_eq!(w.since.as_deref(), Some("2026-12-12T10:00:00Z"));
        assert_eq!(s.components[1].since, None);
        assert_eq!((s.players_online, s.bots_online), (2, 40));
        assert_eq!(s.players, ["Arthas", "Jaina"]);
        assert!(s.realm.online);
        assert_eq!(s.realm.name, "Forever");
        // the UI reads camelCase
        let out = serde_json::to_value(&s).unwrap();
        assert_eq!(out["playersOnline"], 2);
        assert_eq!(out["botsOnline"], 40);
    }

    #[test]
    fn status_without_an_orchestrator_is_parsed() {
        let s: Status = parse(200, r#"{"orchestrator":"none","components":[{"name":"worldserver"}]}"#).unwrap();
        assert_eq!(s.orchestrator, "none");
        assert_eq!(s.components[0].state, "unknown");
        assert!(!s.realm.online);
        assert!(s.players.is_empty());
    }

    #[test]
    fn server_actions() {
        assert_eq!(parse_server(202, r#"{"ok":true}"#), Ok(ServerOutcome { ok: true, players: vec![] }));
        assert_eq!(
            parse_server(409, r#"{"error":"players_online","players":["Arthas"]}"#),
            Ok(ServerOutcome { ok: false, players: vec!["Arthas".into()] })
        );
        assert_eq!(parse_server(501, r#"{"error":"not_supported"}"#), Err(Failure::NotSupported));
        assert_eq!(parse_server(401, ""), Err(Failure::Expired));
        assert_eq!(parse_server(403, r#"{"detail":"Forbidden"}"#), Err(Failure::Forbidden));
        assert_eq!(parse_server(500, "Internal Server Error"), Err(Failure::Http(500)));
    }

    #[test]
    fn server_body_only_takes_the_api_values() {
        assert_eq!(
            server_body("restart", "all", true),
            Some(json!({"action": "restart", "component": "all", "force": true}))
        );
        assert!(server_body("stop", "worldserver", false).is_some());
        assert!(server_body("start", "bnetserver", false).is_some());
        assert_eq!(server_body("delete", "all", false), None);
        assert_eq!(server_body("stop", "mysql", false), None);
    }

    #[test]
    fn accounts() {
        let r: AccountReply = parse(200, r#"{"ok":true,"account":"NEW@EXAMPLE.COM"}"#).unwrap();
        assert_eq!(r.account, "NEW@EXAMPLE.COM");
        assert_eq!(
            parse::<AccountReply>(400, r#"{"error":"account exists"}"#).unwrap_err(),
            Failure::Refused("account exists".into())
        );
        assert_eq!(
            account_body(" a@b.c ", "pw", 0),
            Some(json!({"email": "a@b.c", "password": "pw", "security": 0}))
        );
        assert!(account_body("a@b.c", "pw", 3).is_some());
        assert_eq!(account_body("a@b.c", "pw", 4), None);
        assert_eq!(account_body("a@b.c", "", 0), None);
        assert_eq!(account_body("nobody", "pw", 0), None);
    }

    #[test]
    fn console() {
        let r: ConsoleReply = parse(200, r#"{"ok":true,"output":"Players online: 2"}"#).unwrap();
        assert!(r.ok);
        assert_eq!(r.output, "Players online: 2");
        let r: ConsoleReply = parse(200, r#"{"ok":false,"output":"There is no such command."}"#).unwrap();
        assert!(!r.ok);
    }

    #[test]
    fn settings_are_parsed() {
        let text = r#"{"orchestrator":"kubernetes","groups":[
            {"id":"bots","settings":[
              {"key":"Playerbot.World.Enable","label_key":"settings.bots.enable","type":"bool","value":true,"default":false,"min":null,"max":null,"restart":"worldserver","source":"override"},
              {"key":"Playerbot.World.MaxBots","label_key":"settings.bots.maxBots","type":"int","value":null,"default":500,"min":0,"max":5000,"restart":"worldserver","source":"env"},
              {"key":"BOT_BRIDGE_MODEL","label_key":"settings.bots.chatModel","type":"string","value":"forevercore-bots","default":null,"min":null,"max":null,"restart":"all","source":"env"}]},
            {"id":"rates","settings":[
              {"key":"Rate.XP.Kill","label_key":"settings.rates.xpKill","type":"float","value":2.5,"default":1.0,"min":0.1,"max":100,"restart":"worldserver","source":"override"}]},
            {"id":"realm","settings":[
              {"key":"CLIENT_BUILD","label_key":"settings.realm.clientBuilds","type":"builds","value":"70450,70451","default":"70450","min":null,"max":null,"restart":"bnetserver","source":"env"},
              {"key":"Future.Thing","label_key":"settings.realm.somethingNew","type":"int","value":3,"default":null,"min":null,"max":null,"restart":"all","source":"env","extra":1}]}]}"#;
        let s: ServerSettings = parse(200, text).unwrap();
        assert_eq!(s.orchestrator, "kubernetes");
        let ids: Vec<_> = s.groups.iter().map(|g| g.id.as_str()).collect();
        assert_eq!(ids, ["bots", "rates", "realm"]);
        let bots = &s.groups[0].settings;
        assert_eq!((bots[0].kind.as_str(), &bots[0].value, &bots[0].default), ("bool", &json!(true), &json!(false)));
        assert_eq!((bots[1].kind.as_str(), &bots[1].value, &bots[1].default), ("int", &Value::Null, &json!(500)));
        assert_eq!((bots[1].min, bots[1].max), (Some(0.0), Some(5000.0)));
        assert_eq!((bots[0].min, bots[0].max), (None, None));
        assert_eq!((bots[2].kind.as_str(), bots[2].restart.as_str(), bots[2].source.as_str()), ("string", "all", "env"));
        let xp = &s.groups[1].settings[0];
        assert_eq!((xp.kind.as_str(), &xp.value, xp.min, xp.max), ("float", &json!(2.5), Some(0.1), Some(100.0)));
        let realm = &s.groups[2].settings;
        assert_eq!((realm[0].kind.as_str(), &realm[0].value), ("builds", &json!("70450,70451")));
        // an unknown label key and unknown fields come through untouched: the UI shows the raw key
        assert_eq!((realm[1].key.as_str(), realm[1].label_key.as_str()), ("Future.Thing", "settings.realm.somethingNew"));
        // the UI reads camelCase and "type"
        let out = serde_json::to_value(&s).unwrap();
        let first = &out["groups"][0]["settings"][0];
        assert_eq!(first["labelKey"], "settings.bots.enable");
        assert_eq!(first["type"], "bool");
        assert_eq!(out["groups"][0]["settings"][1]["value"], Value::Null);
    }

    #[test]
    fn settings_without_an_orchestrator_are_parsed() {
        let s: ServerSettings = parse(200, r#"{"orchestrator":"none","groups":[{"id":"rates","settings":[{"key":"Rate.XP.Kill"}]}]}"#).unwrap();
        assert_eq!(s.orchestrator, "none");
        let x = &s.groups[0].settings[0];
        assert_eq!((&x.value, &x.default, x.min), (&Value::Null, &Value::Null, None));
    }

    #[test]
    fn settings_save_answers() {
        assert_eq!(
            parse_save(200, r#"{"ok":true,"restart":["worldserver"]}"#),
            Ok(SaveOutcome { ok: true, restart: vec!["worldserver".into()], component: Some("worldserver".into()), error: None })
        );
        assert_eq!(
            parse_save(200, r#"{"ok":true,"restart":[]}"#),
            Ok(SaveOutcome { ok: true, ..Default::default() })
        );
        let both = parse_save(200, r#"{"ok":true,"restart":["worldserver","bnetserver"]}"#).unwrap();
        assert_eq!(both.component.as_deref(), Some("all"));
        assert_eq!(
            parse_save(400, r#"{"error":"invalid_setting","key":"Playerbot.World.MaxBots","reason":"must be at most 5000"}"#),
            Ok(SaveOutcome {
                error: Some(InvalidSetting { key: "Playerbot.World.MaxBots".into(), reason: "must be at most 5000".into() }),
                ..Default::default()
            })
        );
        assert_eq!(parse_save(400, r#"{"error":"bad"}"#), Err(Failure::Refused("bad".into())));
        assert_eq!(parse_save(501, r#"{"error":"not_supported"}"#), Err(Failure::NotSupported));
        assert_eq!(parse_save(401, ""), Err(Failure::Expired));
        assert_eq!(parse_save(403, ""), Err(Failure::Forbidden));
        assert_eq!(parse_save(500, "oops"), Err(Failure::Http(500)));
        assert_eq!(parse_save(200, "<html>"), Err(Failure::Unexpected));
    }

    #[test]
    fn restart_covers_every_component() {
        let r = |v: &[&str]| restart_component(&v.iter().map(|s| s.to_string()).collect::<Vec<_>>());
        assert_eq!(r(&[]), None);
        assert_eq!(r(&["worldserver"]).as_deref(), Some("worldserver"));
        assert_eq!(r(&["bnetserver"]).as_deref(), Some("bnetserver"));
        assert_eq!(r(&["bnetserver", "worldserver"]).as_deref(), Some("all"));
        assert_eq!(r(&["all"]).as_deref(), Some("all"));
        assert_eq!(r(&["mysql"]), None);
    }

    #[test]
    fn settings_body_sends_only_plain_values() {
        let map = |v: Value| v.as_object().unwrap().clone();
        assert_eq!(
            settings_body(&map(json!({"Rate.XP.Kill": 2.0, "Playerbot.World.Enable": false, "REALM_NAME": "Forever", "Playerbot.World.MaxBots": null}))),
            Some(json!({"values": {"Rate.XP.Kill": 2.0, "Playerbot.World.Enable": false, "REALM_NAME": "Forever", "Playerbot.World.MaxBots": null}}))
        );
        assert_eq!(settings_body(&map(json!({}))), None);
        assert_eq!(settings_body(&map(json!({"CLIENT_BUILD": [70450]}))), None);
        assert_eq!(settings_body(&map(json!({"X": {"a": 1}}))), None);
        assert_eq!(settings_body(&map(json!({" ": 1}))), None);
    }

    const BOTS_MODEL: &str = r#"{"in_cluster":true,"bridge_on":true,"bridge_url":"http://ollama.forever.svc:11434",
        "active_model":"llama3.2:3b",
        "ollama":{"replicas":1,"ready":true,"image":"ollama/ollama:0.12.3","reachable":true,"version":"0.12.3"},
        "models":[{"name":"llama3.2:3b","size":2019393189,"modified":"2026-12-10T09:00:00Z"},
                  {"name":"llama3.1:8b","size":4920753328,"modified":"2026-12-11T09:00:00Z"}],
        "pull":{"model":"qwen3.5:4b","status":"pulling 6a0746a1ec1a","completed":1200000000,"total":3400000000,
                "done":false,"error":null,"started":"2026-12-12T10:00:00Z"}}"#;

    #[test]
    fn bots_model_is_parsed() {
        let m = parse_bots_model(200, BOTS_MODEL, "").unwrap();
        assert!(m.in_cluster && m.bridge_on);
        assert_eq!(m.bridge_url, "http://ollama.forever.svc:11434");
        assert_eq!(m.active_model, "llama3.2:3b");
        let o = &m.ollama;
        assert_eq!((o.replicas, o.ready, o.reachable), (1, true, true));
        assert_eq!((o.image.as_str(), o.version.as_deref()), ("ollama/ollama:0.12.3", Some("0.12.3")));
        assert_eq!(m.models.len(), 2);
        assert_eq!((m.models[0].name.as_str(), m.models[0].size, m.models[0].slow), ("llama3.2:3b", 2019393189, false));
        assert_eq!(m.models[0].modified, "2026-12-10T09:00:00Z");
        assert!(m.models[1].slow);
        let p = m.pull.as_ref().unwrap();
        assert_eq!((p.model.as_str(), p.completed, p.total, p.done), ("qwen3.5:4b", 1200000000, 3400000000, false));
        assert_eq!((p.status.as_str(), p.error.as_deref(), p.started.as_str()), ("pulling 6a0746a1ec1a", None, "2026-12-12T10:00:00Z"));
        assert_eq!((m.mode.as_str(), m.suggested.as_str()), ("server", "llama3.2:3b"));
        // the UI reads camelCase
        let out = serde_json::to_value(&m).unwrap();
        assert_eq!(out["inCluster"], true);
        assert_eq!(out["bridgeOn"], true);
        assert_eq!(out["activeModel"], "llama3.2:3b");
        assert_eq!(out["models"][1]["slow"], true);
        assert_eq!(out["pull"]["completed"], 1200000000u64);
    }

    #[test]
    fn bots_model_off_and_outside_the_cluster() {
        let text = r#"{"in_cluster":false,"bridge_on":false,"bridge_url":"","active_model":"",
            "ollama":{"replicas":0,"ready":false,"image":"","reachable":false,"version":null},"models":[],"pull":null}"#;
        let m = parse_bots_model(200, text, "").unwrap();
        assert!(!m.in_cluster && !m.bridge_on);
        assert_eq!((m.ollama.replicas, m.ollama.ready, m.ollama.version.as_deref()), (0, false, None));
        assert!(m.models.is_empty() && m.pull.is_none());
        assert_eq!(m.mode, "local");
        // a mode chosen in the tab wins over the website's answer
        assert_eq!(parse_bots_model(200, text, "server").unwrap().mode, "server");
        assert_eq!(parse_bots_model(200, BOTS_MODEL, "local").unwrap().mode, "local");
        // a finished pull that failed
        let text = r#"{"in_cluster":true,"pull":{"model":"x:1b","status":"error","completed":0,"total":0,"done":true,"error":"pull model manifest: file does not exist","started":"2026-12-12T10:00:00Z"}}"#;
        let p = parse_bots_model(200, text, "").unwrap().pull.unwrap();
        assert!(p.done);
        assert_eq!(p.error.as_deref(), Some("pull model manifest: file does not exist"));
    }

    #[test]
    fn bots_model_answers() {
        assert_eq!(parse::<Value>(202, r#"{"ok":true}"#), Ok(json!({"ok": true})));
        let pull = parse::<Value>(409, r#"{"error":"pull_running"}"#).unwrap_err();
        assert_eq!(model_refusal(&pull), Some("bots_srv_pull_running"));
        let active = parse::<Value>(409, r#"{"error":"model_active"}"#).unwrap_err();
        assert_eq!(model_refusal(&active), Some("bots_srv_model_active"));
        let missing = parse::<Value>(404, r#"{"detail":"Not Found"}"#).unwrap_err();
        assert_eq!(missing, Failure::Http(404));
        assert_eq!(model_refusal(&missing), Some("bots_srv_model_missing"));
        let missing = parse::<Value>(404, r#"{"error":"not_found"}"#).unwrap_err();
        assert_eq!(model_refusal(&missing), Some("bots_srv_model_missing"));
        let not_installed = parse_model_selected(400, r#"{"error":"model_not_installed"}"#).unwrap_err();
        assert_eq!(model_refusal(&not_installed), Some("bots_srv_model_not_installed"));
        assert_eq!(model_refusal(&parse::<Value>(501, "").unwrap_err()), Some("bots_srv_not_supported"));
        // the others keep the usual admin messages (expired session, not an admin, …)
        assert_eq!(model_refusal(&parse::<Value>(401, "").unwrap_err()), None);
        assert_eq!(model_refusal(&parse::<Value>(403, "").unwrap_err()), None);
        assert_eq!(model_refusal(&parse::<Value>(500, "oops").unwrap_err()), None);
        assert_eq!(model_refusal(&Failure::Refused("bad".into())), None);
        assert!(matches!(parse_bots_model(200, "<html>", ""), Err(Failure::Unexpected)));
    }

    #[test]
    fn model_select_says_what_to_restart() {
        assert_eq!(
            parse_model_selected(200, r#"{"ok":true,"restart":["worldserver"]}"#),
            Ok(ModelSelected { restart: vec!["worldserver".into()], component: Some("worldserver".into()) })
        );
        assert_eq!(parse_model_selected(200, r#"{"ok":true}"#), Ok(ModelSelected::default()));
        assert_eq!(parse_model_selected(403, ""), Err(Failure::Forbidden));
    }

    #[test]
    fn model_names_sent_to_the_website() {
        assert_eq!(model_name(" llama3.2:3b "), Some("llama3.2:3b"));
        assert_eq!(model_name("hf.co/org/model:q4_K_M"), Some("hf.co/org/model:q4_K_M"));
        assert_eq!(model_name(""), None);
        assert_eq!(model_name("../etc"), None);
        assert_eq!(model_name("a b"), None);
        assert_eq!(model_name("x?y=1"), None);
        assert_eq!(model_name("forevercore-bots"), None);
    }

    #[test]
    fn every_message_exists() {
        for key in [
            "admin_no_website", "admin_forbidden", "admin_not_supported", "admin_players_online", "admin_refused_by_site",
            "admin_http", "admin_unreachable", "admin_invalid", "session_expired", "login_first", "unexpected_site",
            "network_error", "admin_settings_not_supported", "bots_bad_model", "bots_srv_pull_running",
            "bots_srv_model_active", "bots_srv_model_not_installed", "bots_srv_model_missing", "bots_srv_not_supported",
        ] {
            assert!(!t(key).is_empty(), "{key}");
        }
    }

    #[test]
    fn error_codes() {
        assert_eq!(parse::<Status>(401, r#"{"error":"unauthorized"}"#).unwrap_err(), Failure::Expired);
        assert_eq!(parse::<Status>(403, "").unwrap_err(), Failure::Forbidden);
        assert_eq!(parse::<Status>(501, "").unwrap_err(), Failure::NotSupported);
        assert_eq!(parse::<Status>(404, "<html>").unwrap_err(), Failure::Http(404));
        assert_eq!(parse::<Status>(400, r#"{"error":"bad"}"#).unwrap_err(), Failure::Refused("bad".into()));
        assert_eq!(parse::<Status>(200, "<html>").unwrap_err(), Failure::Unexpected);
        assert_eq!(
            parse::<ConsoleReply>(409, r#"{"error":"players_online","players":["A","B"]}"#).unwrap_err(),
            Failure::PlayersOnline(vec!["A".into(), "B".into()])
        );
    }
}

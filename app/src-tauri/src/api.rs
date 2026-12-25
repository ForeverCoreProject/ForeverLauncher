//! bnetserver REST API (port 8081): login (with its authenticator step), 30-day launcher token, login tickets, server
//! status.
//!
//! The portal host name is resolved to the configured server address here, and only the embedded CA is trusted,
//! so this works before the hosts file and the system certificate store are set up.

use crate::config::{Server, CA_PEM};
use crate::i18n::{t, tf};
use base64::Engine;
use serde::Deserialize;
use serde_json::json;
use std::net::SocketAddr;
use std::time::Duration;

pub type Result<T> = std::result::Result<T, String>;

pub struct Api {
    client: reqwest::Client,
    base: String,
}

#[derive(Deserialize)]
pub struct Remembered {
    pub token: String,
    pub expires: u64,
}

#[derive(Deserialize)]
pub struct GameAccount {
    pub name: String,
    /// GM level of the game account (0 player .. 3 administrator). Older servers do not send it: a player.
    #[serde(default)]
    pub security: u8,
}

/// A realm of the central login that this account may enter (a test realm only for its administrators).
#[derive(Clone, Debug, PartialEq, serde::Serialize, Deserialize)]
pub struct Realm {
    pub id: u32,
    pub name: String,
    /// One of its realms is up (the login says so since ForeverCore 0.1.43; older ones do not: online). The picker
    /// leaves out a realm group that is down, such as a PTR that is not running.
    #[serde(default = "online_by_default")]
    pub online: bool,
    /// The login that lists it: "" the launcher's own, `TEST_LOGIN` the LTR's (`Server::test_login`). Never sent by a
    /// login: the launcher sets it.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub login: String,
}

fn online_by_default() -> bool {
    true
}

/// `Realm::login` of the LTR's realms.
pub const TEST_LOGIN: &str = "ltr";

/// Security level from which a game account is a server administrator.
pub const ADMIN_SECURITY: u8 = 3;

#[derive(Deserialize)]
pub struct LauncherLogin {
    pub login_ticket: String,
    pub email: String,
    #[serde(default)]
    pub game_accounts: Vec<GameAccount>,
    /// Older servers do not send them: the game then picks the realm itself.
    #[serde(default)]
    pub realms: Vec<Realm>,
}

impl LauncherLogin {
    /// The ticket the game logs in with: with a realm chosen among several, "<ticket>-<realm id>", and the bnetserver
    /// opens the game on that realm. Only for a server that listed the realm: an older one refuses such a ticket.
    pub fn ticket_for(&self, realm: u32) -> String {
        if self.realms.len() > 1 && self.realms.iter().any(|r| r.id == realm) {
            format!("{}-{realm}", self.login_ticket)
        } else {
            self.login_ticket.clone()
        }
    }

    /// True when one of the game accounts is a server administrator: the launcher then shows its admin tools.
    pub fn is_admin(&self) -> bool {
        self.game_accounts.iter().any(|a| a.security >= ADMIN_SECURITY)
    }

    pub fn account_names(&self) -> Vec<String> {
        self.game_accounts.iter().map(|a| a.name.clone()).collect()
    }
}

/// The game account Play uses: the chosen one while the login still has it, else the first, else WoW1 (an older
/// server that lists none).
pub fn choose_account(accounts: &[String], chosen: &str) -> String {
    accounts
        .iter()
        .find(|a| !chosen.is_empty() && a.as_str() == chosen)
        .or_else(|| accounts.first())
        .cloned()
        .unwrap_or_else(|| "WoW1".into())
}

pub async fn resolve(address: &str, port: u16) -> Result<SocketAddr> {
    tokio::net::lookup_host((address, port))
        .await
        .map_err(|e| format!("{} : {e}", tf("address_not_found", &[&address])))?
        .find(|a| a.is_ipv4())
        .ok_or_else(|| tf("address_not_found", &[&address]))
}

fn basic(ticket: &str) -> String {
    format!("Basic {}", base64::engine::general_purpose::STANDARD.encode(format!("{ticket}:")))
}

impl Api {
    pub async fn new(server: &Server) -> Result<Self> {
        let addr = resolve(&server.address, server.rest_port).await?;
        let ca = reqwest::Certificate::from_pem(CA_PEM.as_bytes()).map_err(|e| e.to_string())?;
        let builder = reqwest::Client::builder();
        #[cfg(not(windows))]
        let builder = builder.use_rustls_tls();
        #[cfg(windows)]
        let builder = builder.use_native_tls();
        let client = builder
            .tls_built_in_root_certs(false)
            .add_root_certificate(ca)
            .resolve(&server.portal, addr)
            .connect_timeout(Duration::from_secs(5))
            .timeout(Duration::from_secs(15))
            .build()
            .map_err(|e| e.to_string())?;
        Ok(Self { client, base: format!("https://{}:{}/bnetserver", server.portal, server.rest_port) })
    }

    async fn post(&self, path: &str, body: Option<serde_json::Value>, ticket: Option<&str>) -> Result<(u16, String)> {
        let (status, text, _) = self.send(path, body, ticket, &[]).await?;
        Ok((status, text))
    }

    /// Posts with `cookies` and answers the status, the body and the cookies once the answer's are added.
    async fn send(&self, path: &str, body: Option<serde_json::Value>, ticket: Option<&str>, cookies: &[Cookie]) -> Result<(u16, String, Vec<Cookie>)> {
        let mut req = self.client.post(format!("{}{path}", self.base));
        if let Some(t) = ticket {
            req = req.header("Authorization", basic(t));
        }
        if !cookies.is_empty() {
            req = req.header("Cookie", cookies.iter().map(|(n, v)| format!("{n}={v}")).collect::<Vec<_>>().join("; "));
        }
        req = match body {
            Some(b) => req.json(&b),
            None => req.header("Content-Length", "0"),
        };
        let res = req.send().await.map_err(describe)?;
        let status = res.status().as_u16();
        let kept = keep_cookies(cookies, res.headers().get_all(reqwest::header::SET_COOKIE).iter().filter_map(|v| v.to_str().ok()));
        Ok((status, res.text().await.map_err(describe)?, kept))
    }

    /// Checks the e-mail and password: a login ticket, or the authenticator step. Errors are messages for the user.
    pub async fn login(&self, email: &str, password: &str) -> Result<Login> {
        let (_, text, cookies) = self.send("/login/", Some(inputs(&[("account_name", email), ("password", password)])), None, &[]).await?;
        login_answer(&text, cookies)
    }

    /// The authenticator step of a `Login::Code`: its `code` (`authenticator_code`), sent with the login's cookies.
    pub async fn authenticator(&self, cookies: &[Cookie], code: &str) -> std::result::Result<String, CodeRefused> {
        let (_, text, _) = self.send("/login/authenticator/", Some(inputs(&[("authenticator_input", code)])), None, cookies).await.map_err(CodeRefused::Other)?;
        code_answer(&text)
    }

    pub async fn remember(&self, ticket: &str) -> Result<Remembered> {
        let (status, text) = self.post("/launcher/remember/", None, Some(ticket)).await?;
        serde_json::from_str(&text).map_err(|_| tf("remember_refused", &[&status]))
    }

    /// Exchanges the launcher token for a fresh login ticket. Err("expired") when the token is no longer valid.
    pub async fn launcher_login(&self, token: &str) -> Result<LauncherLogin> {
        let (status, text) = self.post("/launcher/login/", None, Some(token)).await?;
        match status {
            200 => serde_json::from_str(&text).map_err(|_| t("unexpected_answer").into()),
            401 => Err("expired".into()),
            403 => Err(t("banned").into()),
            _ => Err(tf("server_error", &[&status])),
        }
    }

    pub async fn forget(&self, token: &str) {
        let _ = self.post("/launcher/forget/", None, Some(token)).await;
    }
}

/// A cookie of bnetserver's login session: name, value.
pub type Cookie = (String, String);

/// What `/login/` answers for the right e-mail and password.
#[derive(Debug, PartialEq)]
pub enum Login {
    Ticket(String),
    /// The account has an authenticator: its code goes to `Api::authenticator` with these cookies, bnetserver's login
    /// session.
    Code(Vec<Cookie>),
}

/// Why `Api::authenticator` gave no ticket.
#[derive(Debug, PartialEq)]
pub enum CodeRefused {
    /// The code is wrong: the same login can try another.
    Wrong,
    /// The login's session is gone (expired, or too many tries): log in again from the password.
    Expired,
    /// The server could not be asked (a message for the user): the same login can try again.
    Other(String),
}

impl CodeRefused {
    pub fn message(&self) -> String {
        match self {
            Self::Wrong => t("authenticator_wrong").into(),
            Self::Expired => t("authenticator_expired").into(),
            Self::Other(m) => m.clone(),
        }
    }
}

/// bnetserver's login form: `{"version":"1.0","inputs":[{"input_id","value"}…]}`.
fn inputs(fields: &[(&str, &str)]) -> serde_json::Value {
    json!({"version": "1.0", "inputs": fields.iter().map(|(id, value)| json!({"input_id": id, "value": value})).collect::<Vec<_>>()})
}

const AUTHENTICATOR: &str = "AUTHENTICATOR";

fn answer_of(text: &str) -> Result<(Option<String>, bool)> {
    let v: serde_json::Value = serde_json::from_str(text).map_err(|_| t("unexpected_answer").to_string())?;
    let ticket = v.get("login_ticket").and_then(|t| t.as_str()).filter(|t| !t.is_empty()).map(String::from);
    Ok((ticket, v.get("authentication_state").and_then(|s| s.as_str()) == Some(AUTHENTICATOR)))
}

fn login_answer(text: &str, cookies: Vec<Cookie>) -> Result<Login> {
    match answer_of(text)? {
        (Some(ticket), _) => Ok(Login::Ticket(ticket)),
        (None, true) => Ok(Login::Code(cookies)),
        (None, false) => Err(t("bad_login").into()),
    }
}

fn code_answer(text: &str) -> std::result::Result<String, CodeRefused> {
    match answer_of(text).map_err(CodeRefused::Other)? {
        (Some(ticket), _) => Ok(ticket),
        // still asking for the code: it was wrong
        (None, true) => Err(CodeRefused::Wrong),
        (None, false) => Err(CodeRefused::Expired),
    }
}

/// The code as typed (spaces and dashes allowed), as bnetserver takes it: its 6 digits.
pub fn authenticator_code(typed: &str) -> Result<String> {
    let code: String = typed.chars().filter(|c| !c.is_whitespace() && *c != '-').collect();
    if code.len() == 6 && code.bytes().all(|b| b.is_ascii_digit()) {
        Ok(code)
    } else {
        Err(t("authenticator_format").into())
    }
}

/// The cookies sent, then each `Set-Cookie` of the answer (one of the same name replaces it). The launcher keeps no
/// cookie store: only the authenticator step needs the login's.
fn keep_cookies<'a>(sent: &[Cookie], set: impl Iterator<Item = &'a str>) -> Vec<Cookie> {
    let mut kept = sent.to_vec();
    for header in set {
        let pair = header.split(';').next().unwrap_or("");
        let Some((name, value)) = pair.split_once('=') else { continue };
        let (name, value) = (name.trim(), value.trim());
        if name.is_empty() {
            continue;
        }
        match kept.iter_mut().find(|(n, _)| n == name) {
            Some(c) => c.1 = value.into(),
            None => kept.push((name.into(), value.into())),
        }
    }
    kept
}

fn describe(e: reqwest::Error) -> String {
    if e.is_connect() || e.is_timeout() {
        t("unreachable").into()
    } else {
        tf("network_error", &[&e])
    }
}

/// A post of the website blog, as served by `<website>/api/news`.
#[derive(serde::Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct NewsItem {
    pub title: String,
    #[serde(default)]
    pub tag: String,
    #[serde(default)]
    pub url: String,
    #[serde(default)]
    pub image: String,
    #[serde(default)]
    pub date: String,
}

/// The website's news address in the launcher's language (`?lang=fr|en|es|pt`): the website serves the posts
/// written for it, and its base language otherwise. `lang` is a setting or language tag; empty is the UI's language.
pub fn news_url(website: &str, lang: &str) -> String {
    format!("{}/api/news?lang={}", website.trim_end_matches('/'), crate::i18n::code(lang))
}

/// Latest blog posts of the website (public certificate, unlike the bnetserver API) in `lang` (see [`news_url`]).
/// Relative links are made absolute.
pub async fn news(website: &str, lang: &str) -> Result<Vec<NewsItem>> {
    let base = website.trim_end_matches('/');
    let client = reqwest::Client::builder().timeout(Duration::from_secs(6)).build().map_err(|e| e.to_string())?;
    let res = client.get(news_url(website, lang)).send().await.map_err(describe)?;
    if !res.status().is_success() {
        return Err(tf("no_news", &[&res.status().as_u16()]));
    }
    let mut items: Vec<NewsItem> = res.json().await.map_err(|_| t("unexpected_site").to_string())?;
    for item in &mut items {
        for link in [&mut item.url, &mut item.image] {
            if link.starts_with('/') {
                *link = format!("{base}{link}");
            }
        }
    }
    Ok(items)
}

/// One release's notes, as served by `<website>/api/patchnotes`: `kind` is `server` (the core) or `launcher`, `body`
/// is Markdown, drawn by the UI with DOM nodes.
#[derive(serde::Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct PatchNote {
    #[serde(default)]
    pub kind: String,
    #[serde(default)]
    pub version: String,
    #[serde(default)]
    pub title: String,
    #[serde(default)]
    pub date: String,
    #[serde(default)]
    pub url: String,
    #[serde(default)]
    pub prerelease: bool,
    #[serde(default)]
    pub body: String,
}

/// Release notes of the server and of the launcher, newest first.
pub async fn patch_notes(website: &str) -> Result<Vec<PatchNote>> {
    let base = website.trim_end_matches('/');
    let client = reqwest::Client::builder().timeout(Duration::from_secs(8)).build().map_err(|e| e.to_string())?;
    let res = client.get(format!("{base}/api/patchnotes")).send().await.map_err(describe)?;
    if !res.status().is_success() {
        return Err(tf("no_patch_notes", &[&res.status().as_u16()]));
    }
    res.json().await.map_err(|_| t("unexpected_site").to_string())
}

/// `GET <website>/api/account/me`: the logged-in account as the website reads it from the auth database.
#[derive(Default, Deserialize)]
#[serde(default, rename_all = "camelCase")]
struct AccountMe {
    battle_tag: String,
}

/// True for a BattleTag the server gives out: a name of 2-12 ASCII letters and digits starting with a letter, `#`,
/// and its number. Anything else is not shown.
pub fn valid_battle_tag(tag: &str) -> bool {
    let Some((name, number)) = tag.split_once('#') else { return false };
    (2..=12).contains(&name.len())
        && name.starts_with(|c: char| c.is_ascii_alphabetic())
        && name.chars().all(|c| c.is_ascii_alphanumeric())
        && (1..=6).contains(&number.len())
        && number.chars().all(|c| c.is_ascii_digit())
}

/// The account's BattleTag from the website's answer: Some("") when it has none, None when the answer says nothing
/// (an error, or a website from before `/api/account/me`).
fn parse_battle_tag(status: u16, text: &str) -> Option<String> {
    if status != 200 {
        return None;
    }
    let me: AccountMe = serde_json::from_str(text).ok()?;
    Some(if valid_battle_tag(&me.battle_tag) { me.battle_tag } else { String::new() })
}

/// The BattleTag of the account behind launcher `token`, asked of the website (the bnetserver's launcher login does
/// not carry it). None when the website cannot say.
pub async fn battle_tag(website: &str, token: &str) -> Option<String> {
    let website = website.trim().trim_end_matches('/');
    if website.is_empty() {
        return None;
    }
    let client = reqwest::Client::builder().timeout(Duration::from_secs(6)).build().ok()?;
    let res = client.get(format!("{website}/api/account/me")).bearer_auth(token).send().await.ok()?;
    let status = res.status().as_u16();
    parse_battle_tag(status, &res.text().await.ok()?)
}

/// True when something accepts TCP connections on address:port.
pub async fn port_open(address: &str, port: u16) -> bool {
    let Ok(addr) = resolve(address, port).await else { return false };
    matches!(tokio::time::timeout(Duration::from_secs(3), tokio::net::TcpStream::connect(addr)).await, Ok(Ok(_)))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn parse(text: &str) -> LauncherLogin {
        serde_json::from_str(text).unwrap()
    }

    fn cookies(pairs: &[(&str, &str)]) -> Vec<Cookie> {
        pairs.iter().map(|(n, v)| (n.to_string(), v.to_string())).collect()
    }

    #[test]
    fn an_authenticator_asks_for_the_code_with_the_logins_cookies() {
        let kept = cookies(&[("JSESSIONID", "S1")]);
        assert_eq!(login_answer(r#"{"login_ticket":"TC-1"}"#, kept.clone()), Ok(Login::Ticket("TC-1".into())));
        assert_eq!(login_answer(r#"{"authentication_state":"AUTHENTICATOR"}"#, kept.clone()), Ok(Login::Code(kept)));
        assert!(login_answer(r#"{"authentication_state":"LOGIN","error_code":"UNABLE_TO_DECODE"}"#, vec![]).is_err(), "wrong password");
        assert!(login_answer("<html>", vec![]).is_err());
    }

    #[test]
    fn a_wrong_code_can_be_tried_again_and_a_lost_session_cannot() {
        assert_eq!(code_answer(r#"{"authentication_state":"DONE","login_ticket":"TC-2"}"#), Ok("TC-2".into()));
        assert_eq!(code_answer(r#"{"authentication_state":"AUTHENTICATOR"}"#), Err(CodeRefused::Wrong));
        assert_eq!(code_answer(r#"{"authentication_state":"LOGIN"}"#), Err(CodeRefused::Expired));
        assert_eq!(code_answer(r#"{"authentication_state":"AUTHENTICATOR","login_ticket":""}"#), Err(CodeRefused::Wrong));
        assert!(matches!(code_answer("not json"), Err(CodeRefused::Other(_))));
    }

    #[test]
    fn the_code_is_its_six_digits() {
        assert_eq!(authenticator_code(" 123 456 "), Ok("123456".into()));
        assert_eq!(authenticator_code("123-456"), Ok("123456".into()));
        assert!(authenticator_code("12345").is_err());
        assert!(authenticator_code("1234567").is_err());
        assert!(authenticator_code("12a456").is_err());
        assert!(authenticator_code("١٢٣٤٥٦").is_err(), "digits bnetserver would not read");
    }

    #[test]
    fn the_answers_cookies_join_the_ones_sent() {
        let sent = cookies(&[("JSESSIONID", "OLD"), ("lang", "en")]);
        let kept = keep_cookies(&sent, ["JSESSIONID=NEW; Path=/bnetserver; Secure; HttpOnly", "XSRF = T1 ;Path=/", "broken", "=nameless"].into_iter());
        assert_eq!(kept, cookies(&[("JSESSIONID", "NEW"), ("lang", "en"), ("XSRF", "T1")]));
        assert_eq!(keep_cookies(&[], std::iter::empty()), vec![]);
    }

    #[test]
    fn the_chosen_realm_goes_behind_the_ticket() {
        let two = parse(r#"{"login_ticket":"TC-AB","email":"A@B.C","realms":[{"id":70,"name":"Forever","online":true},{"id":74,"name":"LTR","online":true}]}"#);
        assert_eq!(two.ticket_for(74), "TC-AB-74");
        assert_eq!(two.ticket_for(70), "TC-AB-70");
        assert_eq!(two.ticket_for(0), "TC-AB", "none chosen");
        assert_eq!(two.ticket_for(99), "TC-AB", "a realm the account no longer has");
        let older = parse(r#"{"login_ticket":"TC-AB","email":"A@B.C"}"#);
        assert_eq!(older.ticket_for(74), "TC-AB", "a server without realm choice refuses a longer ticket");
    }

    #[test]
    fn news_asks_for_the_launchers_language() {
        assert_eq!(news_url("https://play.example.com/", "fr"), "https://play.example.com/api/news?lang=fr");
        assert_eq!(news_url("https://play.example.com", "pt-BR"), "https://play.example.com/api/news?lang=pt");
        assert_eq!(news_url("https://play.example.com", "ES"), "https://play.example.com/api/news?lang=es");
        assert_eq!(news_url("https://play.example.com", "de"), "https://play.example.com/api/news?lang=en", "not a launcher language");
        // No language from the UI: the one it last set for the Rust messages (other tests change it concurrently).
        let url = news_url("https://play.example.com", "");
        assert!(["fr", "en", "es", "pt"].iter().any(|c| url == format!("https://play.example.com/api/news?lang={c}")), "{url}");
    }

    #[test]
    fn the_battle_tag_is_shown_only_as_the_server_makes_them() {
        assert_eq!(parse_battle_tag(200, r#"{"battleTag":"Blair#1234"}"#).as_deref(), Some("Blair#1234"));
        assert_eq!(parse_battle_tag(200, r#"{"battleTag":""}"#).as_deref(), Some(""), "no tag yet");
        assert_eq!(parse_battle_tag(200, r#"{"battleTag":null}"#), None, "not a string: the answer is not understood");
        assert_eq!(parse_battle_tag(200, r#"{"battleTag":"<b>x</b>#1"}"#).as_deref(), Some(""));
        assert_eq!(parse_battle_tag(401, r#"{"error":"unauthorized"}"#), None);
        assert_eq!(parse_battle_tag(404, "not found"), None, "a website from before /api/account/me");
        assert_eq!(parse_battle_tag(200, "<html>"), None);
        for good in ["Ab#1000", "Z9#1", "ABCDEFGHIJKL#9999"] {
            assert!(valid_battle_tag(good), "{good}");
        }
        for bad in ["A#1234", "1ab#1234", "ABCDEFGHIJKLM#1234", "Ab#", "Ab#12a", "Ab", "Ab cd#1234", "Ébc#1234", "Ab#1#2"] {
            assert!(!valid_battle_tag(bad), "{bad}");
        }
    }

    #[test]
    fn play_uses_the_chosen_account_while_it_exists() {
        let names = vec!["1#1".to_string(), "1#2".to_string()];
        assert_eq!(choose_account(&names, "1#2"), "1#2");
        assert_eq!(choose_account(&names, ""), "1#1");
        // an account removed on the server since it was chosen
        assert_eq!(choose_account(&names, "1#9"), "1#1");
        assert_eq!(choose_account(&[], "1#2"), "WoW1");
    }

    #[test]
    fn game_accounts_without_security_are_players() {
        let l = parse(r#"{"login_ticket":"TC-1","email":"A@B.C","game_accounts":[{"name":"1#1"}]}"#);
        assert_eq!(l.game_accounts[0].name, "1#1");
        assert_eq!(l.game_accounts[0].security, 0);
        assert!(!l.is_admin());
        // an older server: no game_accounts at all
        assert!(!parse(r#"{"login_ticket":"TC-1","email":"a@b.c"}"#).is_admin());
    }

    #[test]
    fn admin_is_any_game_account_at_security_three_or_more() {
        let accounts = |levels: &[u8]| {
            let list: Vec<String> =
                levels.iter().enumerate().map(|(i, s)| format!(r#"{{"name":"1#{i}","security":{s}}}"#)).collect();
            parse(&format!(r#"{{"login_ticket":"t","email":"e","game_accounts":[{}]}}"#, list.join(",")))
        };
        assert!(!accounts(&[]).is_admin());
        assert!(!accounts(&[0]).is_admin());
        assert!(!accounts(&[1, 2]).is_admin());
        assert!(accounts(&[3]).is_admin());
        assert!(accounts(&[0, 3]).is_admin());
        assert!(accounts(&[4]).is_admin());
        assert_eq!(accounts(&[2, 3]).game_accounts[1].security, 3);
    }

    #[test]
    fn a_realm_group_is_online_unless_the_login_says_otherwise_and_names_no_login() {
        let realms: Vec<Realm> = serde_json::from_str(r#"[{"id":70,"name":"Forever"},{"id":80,"name":"PTR","online":false}]"#).unwrap();
        assert_eq!((realms[0].online, realms[1].online), (true, false));
        assert!(realms.iter().all(|r| r.login.is_empty()));
        let ltr = Realm { login: TEST_LOGIN.into(), ..realms[0].clone() };
        assert_eq!(serde_json::to_value(&ltr).unwrap()["login"], "ltr");
        assert!(serde_json::to_value(&realms[0]).unwrap().get("login").is_none());
    }

}

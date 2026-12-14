//! Writes the server's public key into the running client's key store.
//!
//! The client keeps 12 Ed25519 public keys (one per region group) in a heap array of 40-byte entries:
//! u32 id (1..12), 32-byte key, u8 flag, 3 bytes padding. The server signs EnterEncryptedMode with the key of
//! `Network.EnterEncryptedModeRegionGroup` (8), so that entry gets the server's key. Same logic as the official
//! forever-launcher-linux.py, except that the first padding byte is ignored (7f on Windows, 00 or 07 under Proton).
//!
//! It also points the game's Breaking News download (the box on the login and character screens) at the server:
//! the client's format string `https://breaking-news.support.blizzard.com/service/%s/%s/%s/%s` is overwritten in the
//! running game only, so nothing on disk or in the hosts file changes and retail keeps Blizzard's news. macOS does
//! the same from inside the game (app/macos/keypatch.c, FOREVER_NEWS_URL), with the URL from [`news_url`].

#[cfg(not(windows))]
mod lin;
#[cfg(windows)]
mod win;

#[cfg(not(windows))]
#[cfg_attr(target_os = "macos", allow(unused_imports))]
pub use lin::{find_client, ProcessMemory};
#[cfg(windows)]
pub use win::{find_client, ProcessMemory};

use crate::i18n::{t, tf};
use memchr::memmem;
use std::time::{Duration, Instant};

const KNOWN_KEYS: [&str; 12] = [
    "9B0671C815DFF513BFD4A2B26AE1F84EC9106841B2FB620DB65F6ADE7C21AD06",
    "112451B9843C2799E4750AA3D9B9AFABF536A645B863C4ADB2078B932B354E04",
    "A6B858485748BF38BE193517AB90F8DE169EFF0989EA9360DB346A378B0FFE15",
    "50FFDEB807F8FF73A299A16000AA6575C5945BE875ADFC8795374ED3415249AC",
    "9F842D078755647C008E5FE3E12B839A981DE02A1F520CB2545CC04CD2323E0E",
    "B8CC75864D8EF461D8DD6AA7425E2C63C24D3982066B8D773A1549BFE24E05EE",
    "76BB7BBDD9F34E124A4573C3AA227E3C87CC603506697D054F6FDEC342E56EBF",
    "1FD6DD8FA0EC30D39E3F72E755B8A045BDE0F70449DC71008B767C2EAA89FB9F",
    "15D618BD7DB577BD9A8D45769C59E4FC631633BF447398A4B489B4C26FBC03AD",
    "B34EC592D2AC4993F5FFC85B15C3DA9078694051CB224345592AF7136D796C99",
    "9E91586DD4B115AB0568B21959E181F6545910BC5E2F30B8975CA09D7BC3EFCE",
    "769C824A1DADD19AEEFA420414D1732DAF44537F98AA229FC5477BCA55F9D59A",
];
const EXPECTED_FLAGS: [u8; 12] = [1, 1, 1, 1, 1, 1, 1, 1, 0, 1, 1, 1];
const ENTRY: usize = 40;
const COUNT: usize = 12;
const BLOCK: usize = ENTRY * COUNT;
const CHUNK: usize = 8 * 1024 * 1024;

/// Access to another process's memory.
pub trait Memory {
    /// Private read/write regions (lo, hi).
    fn regions(&self) -> Vec<(u64, u64)>;
    fn read(&self, addr: u64, len: usize) -> Option<Vec<u8>>;
    fn write(&self, addr: u64, data: &[u8]) -> bool;
    /// Readable regions of the game's own image (where its constant strings are), for the news URL.
    fn image_regions(&self) -> Vec<(u64, u64)> {
        Vec::new()
    }
    /// Writes into a read-only page of the image (the page becomes a private copy of this process).
    fn write_readonly(&self, addr: u64, data: &[u8]) -> bool {
        self.write(addr, data)
    }
    fn alive(&self) -> bool;
    fn pid(&self) -> u32;
}

#[derive(Clone, Copy, PartialEq, Debug)]
enum State {
    Invalid,
    Original,
    Patched,
}

pub enum Event {
    Log(String),
    /// The key is in place: the player can enter the realm.
    Ready,
    Closed,
}

pub struct Patcher {
    keys: Vec<[u8; 32]>,
    new_key: [u8; 32],
    group: usize,
    /// The replacement news URL, NUL-padded to the stock string's length; None: Blizzard's news.
    news: Option<Vec<u8>>,
}

/// The client's Breaking News URL, as a whole C string (the NUL before it is checked separately).
const NEWS_STOCK: &[u8] = b"https://breaking-news.support.blizzard.com/service/%s/%s/%s/%s\0";
/// How long after the game starts the stock URL is looked for (the login screen asks for the news after that).
const NEWS_WINDOW: Duration = Duration::from_secs(60);

/// The Breaking News URL for a server: the website's `/service/…` on the server address, plain HTTP on port 80
/// (the download refuses the server's own certificate). None when it would not fit in the client's string.
pub fn news_url(address: &str) -> Option<String> {
    let address = address.trim();
    if address.is_empty() || !address.chars().all(|c| c.is_ascii_alphanumeric() || c == '.' || c == '-' || c == ':') {
        return None;
    }
    let url = format!("http://{address}/service/%s/%s/%s/%s");
    (url.len() < NEWS_STOCK.len()).then_some(url)
}

/// Every whole-string copy of the stock URL in `buf` (a NUL, or the buffer start when `at_start`, before it).
fn news_hits(buf: &[u8], at_start: bool) -> Vec<usize> {
    memmem::find_iter(buf, NEWS_STOCK).filter(|&i| if i == 0 { at_start } else { buf[i - 1] == 0 }).collect()
}

fn hex32(s: &str) -> Option<[u8; 32]> {
    hex::decode(s).ok()?.try_into().ok()
}

impl Patcher {
    pub fn new(public_key: &str, region_group: u32, news_url: Option<&str>) -> Result<Self, String> {
        let new_key = hex32(public_key).ok_or(t("bad_public_key"))?;
        if !(2..=12).contains(&region_group) || region_group == 9 {
            return Err(t("bad_region_group").into());
        }
        let news = news_url.filter(|u| u.len() < NEWS_STOCK.len()).map(|u| {
            let mut b = u.as_bytes().to_vec();
            b.resize(NEWS_STOCK.len(), 0);
            b
        });
        Ok(Self { keys: KNOWN_KEYS.iter().map(|k| hex32(k).unwrap()).collect(), new_key, group: region_group as usize, news })
    }

    /// Overwrites the stock news URL in the game's image. Returns how many copies were replaced: 0 when it is not
    /// there (yet: a packed client may only unpack its strings after starting).
    fn patch_news(&self, mem: &dyn Memory) -> usize {
        let Some(repl) = &self.news else { return 0 };
        let mut done = 0;
        for (lo, hi) in mem.image_regions() {
            let mut off = lo;
            while off < hi {
                let take = CHUNK.min((hi - off) as usize);
                let Some(buf) = mem.read(off, take) else { break };
                for i in news_hits(&buf, off == lo) {
                    if mem.write_readonly(off + i as u64, repl) {
                        done += 1;
                    }
                }
                if take < CHUNK || buf.len() < take {
                    break;
                }
                off += (CHUNK - NEWS_STOCK.len()) as u64;
            }
        }
        done
    }

    fn state(&self, mem: &dyn Memory, array: u64) -> State {
        let Some(raw) = mem.read(array, BLOCK) else { return State::Invalid };
        if raw.len() != BLOCK {
            return State::Invalid;
        }
        for e in 0..COUNT {
            let o = e * ENTRY;
            if u32::from_le_bytes(raw[o..o + 4].try_into().unwrap()) != e as u32 + 1 {
                return State::Invalid;
            }
            let key = &raw[o + 4..o + 36];
            let ok = if e == self.group - 1 { key == self.keys[e] || key == self.new_key } else { key == self.keys[e] };
            // raw[o + 37] is uninitialised padding: not checked
            if !ok || raw[o + 36] != EXPECTED_FLAGS[e] || raw[o + 38..o + 40] != [0, 0] {
                return State::Invalid;
            }
        }
        let t = (self.group - 1) * ENTRY + 4;
        if raw[t..t + 32] == self.new_key { State::Patched } else { State::Original }
    }

    fn find_stores(&self, mem: &dyn Memory) -> Vec<(u64, State)> {
        let needle = &self.keys[0];
        let finder = memmem::Finder::new(needle);
        let mut found = Vec::new();
        for (lo, hi) in mem.regions() {
            let mut off = lo;
            while off < hi {
                let take = CHUNK.min((hi - off) as usize);
                let Some(buf) = mem.read(off, take) else { break };
                for i in finder.find_iter(&buf) {
                    let hit = off + i as u64;
                    if hit % 4 == 0 && hit >= 4 {
                        let st = self.state(mem, hit - 4);
                        if st != State::Invalid {
                            found.push((hit - 4, st));
                        }
                    }
                }
                if take < CHUNK {
                    break;
                }
                off += (CHUNK - needle.len()) as u64;
            }
        }
        found.sort_by_key(|f| f.0);
        found.dedup_by_key(|f| f.0);
        found
    }

    fn patch(&self, mem: &dyn Memory, array: u64) -> Result<(), String> {
        let addr = array + ((self.group - 1) * ENTRY + 4) as u64;
        for _ in 0..20 {
            match mem.read(addr, 32) {
                Some(cur) if cur == self.keys[self.group - 1] => {
                    if !mem.write(addr, &self.new_key) {
                        return Err(t("write_refused").into());
                    }
                    return if self.state(mem, array) == State::Patched { Ok(()) } else { Err(t("verify_failed").into()) };
                }
                Some(cur) if cur == self.new_key => return Ok(()),
                _ => std::thread::sleep(Duration::from_millis(300)),
            }
        }
        Err(t("memory_changed").into())
    }

    /// Watches the client until it closes. `switch` may return a better process (Linux: the Wine launcher process
    /// is found before the real game process).
    pub fn watch(&self, mut mem: Box<dyn Memory>, mut switch: impl FnMut(&dyn Memory) -> Option<Box<dyn Memory>>,
                 mut emit: impl FnMut(Event)) {
        let mut store: Option<u64> = None;
        let mut last_switch = Instant::now();
        let mut said_waiting = false;
        // the news URL: the process being searched, since when, the last try, and whether it is settled
        let mut news_pid: Option<u32> = None;
        let mut news_since = Instant::now();
        let mut news_tried: Option<Instant> = None;
        let mut news_settled = self.news.is_none();
        loop {
            if !mem.alive() {
                if let Some(other) = switch(mem.as_ref()) {
                    mem = other;
                    continue;
                }
                emit(Event::Closed);
                return;
            }
            // the news URL, once per game process (Linux switches from the Wine launcher process to the game),
            // tried every half second for NEWS_WINDOW: the login screen asks for the news after that
            if self.news.is_some() && news_pid != Some(mem.pid()) {
                news_pid = Some(mem.pid());
                news_since = Instant::now();
                news_tried = None;
                news_settled = false;
            }
            if !news_settled && news_tried.is_none_or(|at| at.elapsed() >= Duration::from_millis(500)) {
                news_tried = Some(Instant::now());
                if self.patch_news(mem.as_ref()) > 0 {
                    emit(Event::Log(t("news_redirected").into()));
                    news_settled = true;
                } else if news_since.elapsed() >= NEWS_WINDOW {
                    emit(Event::Log(t("news_not_found").into()));
                    news_settled = true;
                }
            }
            if let Some(array) = store {
                match self.state(mem.as_ref(), array) {
                    State::Patched => std::thread::sleep(Duration::from_secs(2)),
                    State::Original => match self.patch(mem.as_ref(), array) {
                        Ok(()) => {
                            emit(Event::Log(t("key_restored").into()));
                            emit(Event::Ready);
                        }
                        Err(e) => {
                            emit(Event::Log(tf("key_write_error", &[&e])));
                            store = None;
                        }
                    },
                    State::Invalid => {
                        emit(Event::Log(t("key_store_freed").into()));
                        store = None;
                    }
                }
                continue;
            }
            if last_switch.elapsed() > Duration::from_secs(5) {
                last_switch = Instant::now();
                if let Some(other) = switch(mem.as_ref()) {
                    emit(Event::Log(tf("game_process", &[&other.pid()])));
                    mem = other;
                }
            }
            let stores = self.find_stores(mem.as_ref());
            match stores.as_slice() {
                [(array, st)] => {
                    let res = if *st == State::Patched { Ok(()) } else { self.patch(mem.as_ref(), *array) };
                    match res {
                        Ok(()) => {
                            emit(Event::Log(tf("key_written", &[&self.group])));
                            emit(Event::Ready);
                            store = Some(*array);
                        }
                        Err(e) => emit(Event::Log(tf("key_write_retry", &[&e]))),
                    }
                }
                [] => {
                    if !said_waiting {
                        emit(Event::Log(t("waiting_realm").into()));
                        said_waiting = true;
                    }
                    std::thread::sleep(Duration::from_millis(150));
                }
                many => {
                    emit(Event::Log(tf("many_key_stores", &[&many.len()])));
                    std::thread::sleep(Duration::from_millis(500));
                }
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::cell::RefCell;

    /// One image region at `base`, with every write recorded.
    struct FakeImage {
        base: u64,
        bytes: RefCell<Vec<u8>>,
        writes: RefCell<usize>,
    }

    impl Memory for FakeImage {
        fn regions(&self) -> Vec<(u64, u64)> {
            Vec::new()
        }
        fn image_regions(&self) -> Vec<(u64, u64)> {
            vec![(self.base, self.base + self.bytes.borrow().len() as u64)]
        }
        fn read(&self, addr: u64, len: usize) -> Option<Vec<u8>> {
            let b = self.bytes.borrow();
            let lo = (addr - self.base) as usize;
            (lo < b.len()).then(|| b[lo..(lo + len).min(b.len())].to_vec())
        }
        fn write(&self, addr: u64, data: &[u8]) -> bool {
            let lo = (addr - self.base) as usize;
            self.bytes.borrow_mut()[lo..lo + data.len()].copy_from_slice(data);
            *self.writes.borrow_mut() += 1;
            true
        }
        fn alive(&self) -> bool {
            true
        }
        fn pid(&self) -> u32 {
            1
        }
    }

    const STOCK: &str = "https://breaking-news.support.blizzard.com/service/%s/%s/%s/%s";
    const KEY: &str = "02596F0D0C061A8B30745988FD72C59E29EC367FB0F341F28E0F08D037BAFC69";

    fn image(parts: &[&[u8]]) -> FakeImage {
        FakeImage { base: 0x1000, bytes: RefCell::new(parts.concat()), writes: RefCell::new(0) }
    }

    fn c_string(mem: &FakeImage, at: usize) -> String {
        let b = mem.bytes.borrow();
        let end = b[at..].iter().position(|&c| c == 0).unwrap();
        String::from_utf8(b[at..at + end].to_vec()).unwrap()
    }

    #[test]
    fn news_url_is_plain_http_on_the_server_address_and_fits() {
        assert_eq!(news_url("44.218.36.204").as_deref(), Some("http://44.218.36.204/service/%s/%s/%s/%s"));
        assert_eq!(news_url(" play.example.com ").as_deref(), Some("http://play.example.com/service/%s/%s/%s/%s"));
        // the stock string is 62 characters and "http://" + "/service/%s/%s/%s/%s" take 27: 35 for the address
        assert!(news_url(&"a".repeat(35)).is_some());
        assert!(news_url(&"a".repeat(36)).is_none());
        for bad in ["", "evil.com/%n", "a b", "x/y"] {
            assert!(news_url(bad).is_none(), "{bad}");
        }
    }

    #[test]
    fn replaces_the_whole_stock_string_and_keeps_its_neighbours() {
        let cn = b"https://breaking-news.support.battlenet.com.cn/service/%s/%s/%s/%s\0";
        let mem = image(&[b"\0", cn, STOCK.as_bytes(), b"\0next string\0"]);
        let url = news_url("44.218.36.204").unwrap();
        let p = Patcher::new(KEY, 8, Some(&url)).unwrap();
        assert_eq!(p.patch_news(&mem), 1);
        let at = 1 + cn.len();
        assert_eq!(c_string(&mem, at), url);
        assert_eq!(c_string(&mem, 1), std::str::from_utf8(&cn[..cn.len() - 1]).unwrap());
        assert_eq!(c_string(&mem, at + STOCK.len() + 1), "next string");
        // nothing left to patch
        assert_eq!(p.patch_news(&mem), 0);
    }

    #[test]
    fn ignores_the_stock_url_as_the_tail_of_a_longer_string() {
        let mem = image(&[b"\0xx", STOCK.as_bytes(), b"\0"]);
        let p = Patcher::new(KEY, 8, news_url("1.2.3.4").as_deref()).unwrap();
        assert_eq!(p.patch_news(&mem), 0);
        assert_eq!(*mem.writes.borrow(), 0);
    }

    #[test]
    fn without_a_news_url_nothing_is_written() {
        let mem = image(&[b"\0", STOCK.as_bytes(), b"\0"]);
        let p = Patcher::new(KEY, 8, None).unwrap();
        assert_eq!(p.patch_news(&mem), 0);
        assert_eq!(*mem.writes.borrow(), 0);
    }
}

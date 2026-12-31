//! Optional offline components/1 verifier for a Rust supervisor.
//! The existing component bridge and admin.rs can still be used independently.
use base64ct::{Base64, Encoding};
use ed25519_dalek::{Signature, VerifyingKey};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use std::collections::{HashMap, HashSet};
use std::io::{self, Read};

fn invalid() -> io::Error {
    io::Error::other("invalid QuietShift components")
}
fn check(ok: bool) -> io::Result<()> {
    if ok {
        Ok(())
    } else {
        Err(invalid())
    }
}
fn serial(tag: &str) -> io::Result<u64> {
    let mut value = 0u64;
    let mut parts = tag.strip_prefix('v').ok_or_else(invalid)?.split('.');
    for i in 0..3 {
        let text = parts.next().ok_or_else(invalid)?;
        let n = text.parse::<u64>().map_err(|_| invalid())?;
        check(n < 1_000_000 && (i != 0 || n < 10_000) && n.to_string() == text)?;
        value = value * 1_000_000 + n;
    }
    check(parts.next().is_none() && value < (1 << 53) - 1)?;
    Ok(value + 1)
}
fn digest(data: &[u8]) -> String {
    format!("{:x}", Sha256::digest(data))
}
fn is_hash(s: &str) -> bool {
    s.len() == 64
        && s.bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
}
fn safe(name: &str, machine: bool) -> bool {
    if name.encode_utf16().count() > 180
        || machine
            && !name
                .bytes()
                .all(|c| c.is_ascii_alphanumeric() || b"_./-".contains(&c))
    {
        return false;
    }
    let lower = name.to_lowercase();
    let base = lower.rsplit('/').next().unwrap_or("");
    if matches!(
        base,
        "device.json"
            | "studio.id"
            | "quietshift.auto.json"
            | "quietshift.components.json"
            | "quietshift.project.json"
    ) || [
        "key",
        "pem",
        "p12",
        "pfx",
        "env",
        "qsb",
        "qsu",
        "qsapp",
        "qsbak",
        "studio.json",
        "session.json",
        "qsrelease",
        "db",
        "sqlite",
        "sqlite3",
        "p8",
        "jks",
        "keystore",
    ]
    .iter()
    .any(|ext| base.ends_with(&format!(".{ext}")))
    {
        return false;
    }
    lower.split('/').all(|part| {
        let stem = part.split('.').next().unwrap_or("").trim_end();
        let device = ["com", "lpt"].iter().any(|&prefix| {
            stem.strip_prefix(prefix)
                .is_some_and(|n| n.chars().count() == 1 && "0123456789¹²³".contains(n))
        });
        !part.is_empty()
            && !part.starts_with(['.', ' '])
            && !part.ends_with(['.', ' '])
            && !matches!(part, "quietshift" | "node_modules")
            && !matches!(stem, "con" | "prn" | "aux" | "nul")
            && !device
            && part
                .chars()
                .all(|c| c.is_alphanumeric() || "_. -".contains(c))
    })
}

#[derive(Deserialize, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub struct Component {
    pub id: String,
    pub role: String,
    pub scope: String,
    pub version: String,
    pub files: Vec<String>,
    pub requires: HashMap<String, String>,
}
#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct FileSpec {
    size: u64,
    sha256: String,
    blocks: Vec<(u64, String)>,
}
#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Image {
    format: String,
    framework: String,
    version: u64,
    origin: u64,
    os: String,
    arch: String,
    entry: String,
    entries: Vec<(String, FileSpec)>,
}
fn app() -> String {
    "app".into()
}
#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Body {
    format: String,
    image: Image,
    components: Vec<Component>,
    authorization: serde_json::Value,
    #[serde(default = "app")]
    launch: String,
}
#[derive(Serialize)]
struct Protected<'a> {
    name: &'a str,
    size: u64,
    sha256: &'a str,
    exec: bool,
}

pub struct Verified {
    identity: String,
    key: VerifyingKey,
    version: u64,
    hash: String,
    body: Body,
}
impl Verified {
    pub fn version(&self) -> u64 {
        self.version
    }
    pub fn digest(&self) -> &str {
        &self.hash
    }
    pub fn components(&self) -> &[Component] {
        &self.body.components
    }
    pub fn verify_file(&self, name: &str, mut input: impl Read) -> io::Result<()> {
        let spec = self.file(name)?;
        let mut h = Sha256::new();
        for (n, sha) in &spec.blocks {
            let mut block = vec![0; *n as usize];
            input.read_exact(&mut block)?;
            check(digest(&block) == *sha)?;
            h.update(&block);
        }
        check(input.read(&mut [0])? == 0 && format!("{:x}", h.finalize()) == spec.sha256)
    }
    fn file(&self, name: &str) -> io::Result<&FileSpec> {
        self.body
            .image
            .entries
            .iter()
            .find(|e| e.0 == name)
            .map(|e| &e.1)
            .ok_or_else(invalid)
    }
    pub fn check_upgrade(&self, next: &Self) -> io::Result<()> {
        check(
            self.identity == next.identity
                && self.key == next.key
                && (self.version < next.version || self.hash == next.hash),
        )?;
        for c in &next.body.components {
            if let Some(old) = self.body.components.iter().find(|p| p.id == c.id) {
                check(
                    old.role == c.role
                        && old.scope == c.scope
                        && serial(&old.version)? <= serial(&c.version)?,
                )?;
                if c.version == old.version {
                    check(c == old)?;
                    for file in &c.files {
                        check(self.file(file)?.sha256 == next.file(file)?.sha256)?
                    }
                }
            }
        }
        Ok(())
    }
}

fn signature(key: &VerifyingKey, message: &[u8], sig: &[u8]) -> io::Result<()> {
    key.verify_strict(message, &Signature::from_slice(sig).map_err(|_| invalid())?)
        .map_err(|_| invalid())
}
/// Bind the *installed* identity, platform and key to both signatures.
pub fn verify(raw: &[u8], id: &str, key: &VerifyingKey) -> io::Result<Verified> {
    check((65..=16 << 20).contains(&raw.len()) && !id.contains('\n') && !id.is_empty())?;
    let (sig, msg) = raw.split_at(64);
    signature(key, msg, sig)?;
    let mut parts = msg
        .strip_prefix(format!("quietshift/1\n{id}\n").as_bytes())
        .ok_or_else(invalid)?
        .splitn(2, |b| *b == b'\n');
    let header = std::str::from_utf8(parts.next().ok_or_else(invalid)?).map_err(|_| invalid())?;
    let n = header.parse::<u64>().map_err(|_| invalid())?;
    check(n > 0 && n < (1 << 53) && n.to_string() == header)?;
    let b: Body = serde_json::from_slice(parts.next().ok_or_else(invalid)?)?;
    let im = &b.image;
    let os = match std::env::consts::OS {
        "windows" => "win32",
        "macos" => "darwin",
        "linux" => "linux",
        _ => return Err(invalid()),
    };
    let arch = match std::env::consts::ARCH {
        "x86_64" => "x64",
        "aarch64" => "arm64",
        "x86" => "ia32",
        "arm" => "arm",
        _ => return Err(invalid()),
    };
    check(
        b.format == "quietshift/components/1"
            && im.format == "quietshift/native/1"
            && im.framework == "tauri"
            && im.os == os
            && im.arch == arch
            && im.version == n
            && im.origin == n
            && (1..=64).contains(&b.components.len())
            && (1..=256).contains(&im.entries.len()),
    )?;
    let mut protected = vec![];
    let mut names = HashSet::<String>::new();
    let mut roles = HashSet::new();
    let mut ids = HashSet::new();
    let mut sizes = HashMap::new();
    let mut entries = im.entries.iter();
    let mut total = 0u64;
    for c in &b.components {
        check(
            !c.files.is_empty()
                && ids.insert(&c.id)
                && c.id.len() <= 48
                && c.id.starts_with(|c: char| c.is_ascii_lowercase())
                && c.id.bytes().all(|ch| {
                    ch.is_ascii_lowercase() || ch.is_ascii_digit() || b"_-".contains(&ch)
                })
                && !matches!(c.id.as_str(), "constructor" | "prototype"),
        )?;
        let machine = c.scope == "machine";
        let v = serial(&c.version)?;
        check(machine || c.scope == "user")?;
        match c.role.as_str() {
            "app" | "launcher" | "supervisor" | "bootstrap" | "migration" => {
                check(!machine && roles.insert(c.role.as_str()))?;
                if c.role == "app" {
                    check(c.files[0] == im.entry && v == n)?
                }
                if c.role == "migration" {
                    check(c.files.len() == 1 && c.requires.is_empty() && v == n)?
                }
            }
            "admin" | "service" => check(machine)?,
            "resource" | "runtime" | "sdk" | "library" => {}
            _ => return Err(invalid()),
        }
        for (dep, min) in &c.requires {
            let d = b
                .components
                .iter()
                .find(|p| &p.id == dep)
                .ok_or_else(invalid)?;
            check(
                d.id != c.id
                    && d.role != "migration"
                    && serial(&d.version)? >= serial(min)?
                    && (!machine || d.scope == "machine"),
            )?;
        }
        for (i, file) in c.files.iter().enumerate() {
            let (name, f) = entries.next().ok_or_else(invalid)?;
            check(name == file && safe(name, machine))?;
            let normalized = name.to_uppercase();
            check(
                !names.iter().any(|prev| {
                    prev.starts_with(&(normalized.clone() + "/"))
                        || normalized.starts_with(&(prev.clone() + "/"))
                }) && names.insert(normalized),
            )?;
            let exec = i == 0 && !matches!(c.role.as_str(), "resource" | "sdk" | "library");
            check(!exec || f.size > 0 && (os != "win32" || name.to_lowercase().ends_with(".exe")))?;
            check(f.size <= 2 << 30 && f.blocks.len() <= 16384 && is_hash(&f.sha256))?;
            total += f.size;
            let mut size = 0;
            for (j, (len, hash)) in f.blocks.iter().enumerate() {
                check(
                    is_hash(hash)
                        && *len >= 1
                        && *len <= 1 << 20
                        && (j + 1 == f.blocks.len() || *len >= 128 << 10)
                        && sizes.insert(hash, len).is_none_or(|x| x == len),
                )?;
                size += len;
            }
            check(size == f.size && total <= 2 << 30)?;
            if machine {
                protected.push(Protected {
                    name,
                    size,
                    sha256: &f.sha256,
                    exec,
                });
            }
        }
    }
    check(
        entries.next().is_none()
            && roles.contains("app")
            && roles.contains(b.launch.as_str())
            && b.launch != "migration",
    )?;
    if protected.is_empty() {
        check(b.authorization.is_null())?
    } else {
        let body = serde_json::to_string(&protected)?;
        let message = format!("quietshift/protected/1\n{id}\n{os}-{arch}\n{n}\n{body}");
        check(message.len() <= 131072)?;
        let auth = Base64::decode_vec(b.authorization.as_str().ok_or_else(invalid)?)
            .map_err(|_| invalid())?;
        signature(key, message.as_bytes(), &auth)?;
    }
    Ok(Verified {
        identity: id.to_owned(),
        key: *key,
        version: n,
        hash: digest(raw),
        body: b,
    })
}

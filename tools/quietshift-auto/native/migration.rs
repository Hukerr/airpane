//! One-time upgrade from a single-file Rust host. No Node runtime needed.
//! The caller owns the app-wide lock, existing download policy, trusted HTTPS
//! origin, publisher verification and the OS-specific installer handoff.
use ed25519_dalek::{Signature, VerifyingKey};
use serde::Deserialize;
use serde_json::Value;
use sha2::{Digest, Sha256};
use std::fs::{self, File, OpenOptions};
use std::io::{self, Read, Write};
use std::path::{Path, PathBuf};

#[derive(PartialEq, Debug)]
pub enum Migration {
    Installed,
    AlreadyInstalled,
    Declined,
    Deferred,
}

pub struct Policy<'a> {
    pub id: &'a str,
    pub key: &'a VerifyingKey,
    /// Inclusive, based on the actual host and the native release high-water mark.
    pub minimum: u64,
    /// Private, pre-created, per-app and per-trust directory, never the app data root.
    pub home: &'a Path,
    /// Set only by a fresh explicit user action, never by a timer.
    pub retry: bool,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Spec {
    size: usize,
    sha256: String,
    blocks: Vec<(usize, String)>,
}

fn check(ok: bool) -> io::Result<()> {
    if ok {
        Ok(())
    } else {
        Err(io::Error::other("invalid QuietShift migration"))
    }
}

fn digest(data: &[u8]) -> String {
    format!("{:x}", Sha256::digest(data))
}

fn valid(s: &str) -> bool {
    s.len() == 64
        && s.bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
}

fn select(raw: &[u8], policy: &Policy) -> io::Result<(u64, Spec)> {
    check(
        (65..=16 << 20).contains(&raw.len()) && !policy.id.is_empty() && !policy.id.contains('\n'),
    )?;
    let (sig, msg) = raw.split_at(64);
    let signature = Signature::from_slice(sig).map_err(io::Error::other)?;
    policy
        .key
        .verify_strict(msg, &signature)
        .map_err(io::Error::other)?;
    let prefix = format!("quietshift/1\n{}\n", policy.id);
    let body = msg
        .strip_prefix(prefix.as_bytes())
        .ok_or_else(|| io::Error::other("wrong migration identity"))?;
    let nl = body
        .iter()
        .take(17)
        .position(|&b| b == b'\n')
        .ok_or_else(|| io::Error::other("missing version"))?;
    let doc: Value = serde_json::from_slice(&body[nl + 1..])?;
    let image = &doc["image"];
    let version = image["version"].as_u64().unwrap_or_default();
    let os = match std::env::consts::OS {
        "windows" => "win32",
        "linux" => "linux",
        _ => return Err(io::Error::other("unsupported platform")),
    };
    let arch = match std::env::consts::ARCH {
        "x86_64" => "x64",
        "aarch64" => "arm64",
        "x86" => "ia32",
        _ => return Err(io::Error::other("unsupported architecture")),
    };
    check(
        version >= policy.minimum
            && policy.minimum > 0
            && version <= 9_007_199_254_740_991
            && &body[..nl] == version.to_string().as_bytes()
            && doc["format"] == "quietshift/components/1"
            && image["format"] == "quietshift/native/1"
            && image["origin"] == version
            && image["framework"] == "tauri"
            && image["os"] == os
            && image["arch"] == arch,
    )?;
    let list = doc["components"]
        .as_array()
        .ok_or_else(|| io::Error::other("missing components"))?;
    let mut matches = list.iter().filter(|c| c["role"] == "migration");
    let setup = matches
        .next()
        .ok_or_else(|| io::Error::other("no installer for this release"))?;
    let files = setup["files"]
        .as_array()
        .ok_or_else(|| io::Error::other("missing setup"))?;
    check(
        list.len() <= 64
            && matches.next().is_none()
            && setup["scope"] == "user"
            && setup["requires"].as_object().is_some_and(|r| r.is_empty())
            && files.len() == 1
            && files[0].is_string(),
    )?;
    let n = version - 1;
    let expected = format!(
        "v{}.{}.{}",
        n / 1_000_000_000_000,
        n / 1_000_000 % 1_000_000,
        n % 1_000_000
    );
    check(setup["version"] == expected)?;
    // The signed name is only a lookup key. Never use it as a path or URL.
    let entries = image["entries"]
        .as_array()
        .ok_or_else(|| io::Error::other("missing entries"))?;
    let mut items = entries.iter().filter(|e| e[0] == files[0]);
    let entry = items
        .next()
        .ok_or_else(|| io::Error::other("missing setup entry"))?;
    check(
        items.next().is_none()
            && entries.len() <= 256
            && entry.as_array().is_some_and(|a| a.len() == 2),
    )?;
    let spec: Spec = serde_json::from_value(entry[1].clone())?;
    check(
        valid(&spec.sha256)
            && (1..=1 << 30).contains(&spec.size)
            && (1..=8192).contains(&spec.blocks.len()),
    )?;
    let mut left = spec.size;
    for (n, hash) in &spec.blocks {
        check((1..=1 << 20).contains(n) && *n <= left && valid(hash))?;
        left -= n;
    }
    check(left == 0)?;
    Ok((version, spec))
}

struct Stage(PathBuf);
impl Drop for Stage {
    fn drop(&mut self) {
        // Never recursively delete application or third-party files.
        let _ = fs::remove_file(self.0.join("setup.exe"));
        let _ = fs::remove_dir(&self.0);
    }
}

fn plain(path: &Path) -> io::Result<()> {
    for p in path.ancestors() {
        let m = fs::symlink_metadata(p)?;
        check(!m.file_type().is_symlink())?;
        #[cfg(windows)]
        {
            use std::os::windows::fs::MetadataExt;
            check(m.file_attributes() & 0x400 == 0)?;
        }
    }
    Ok(())
}

fn mark(path: &Path, value: &str) -> io::Result<()> {
    let mut f = OpenOptions::new().write(true).create_new(true).open(path)?;
    f.write_all(value.as_bytes())?;
    f.sync_all()?;
    #[cfg(unix)]
    File::open(path.parent().unwrap())?.sync_all()?;
    Ok(())
}

/// fetch(relative, limit) must reject redirects, enforce TLS and bound reads.
/// verify(path, serial, sha) must check native trust and held builds.
/// ready() must confirm the owner can stop safely. install() is trusted local
/// code, called synchronously under a read lock. Only return true after the
/// installer and the new trusted entry have been verified. No command from a feed.
pub fn migrate(
    policy: Policy,
    mut fetch: impl FnMut(&str, usize) -> io::Result<Vec<u8>>,
    verify: impl FnOnce(&Path, u64, &str) -> io::Result<bool>,
    ready: impl FnOnce() -> bool,
    install: impl FnOnce(&Path, u64, &str) -> io::Result<bool>,
) -> io::Result<Migration> {
    check(policy.home.is_absolute() && policy.home.is_dir())?;
    plain(policy.home)?;
    let done = policy.home.join("migration.installed");
    let prompt = policy.home.join("migration.requested");
    if done.try_exists()? {
        return Ok(Migration::AlreadyInstalled);
    }
    let prior = prompt.try_exists()?;
    if prior && !policy.retry {
        return Ok(Migration::Declined);
    }
    let raw = fetch("components.qsu", 16 << 20)?;
    let (seq, spec) = select(&raw, &policy)?;
    let receipt = format!("{} {}", seq, digest(&raw));
    if prior {
        plain(&prompt)?;
        let mut previous = String::new();
        File::open(&prompt)?
            .take(128)
            .read_to_string(&mut previous)?;
        let old = previous
            .split_once(' ')
            .and_then(|p| p.0.parse::<u64>().ok())
            .unwrap_or(u64::MAX);
        check(seq > old || receipt == previous)?;
    }
    let dir = policy.home.join(format!("stage-{}", uuid::Uuid::new_v4()));
    fs::create_dir(&dir)?;
    let stage = Stage(dir);
    let exe = stage.0.join("setup.exe");
    let mut output = OpenOptions::new().write(true).create_new(true).open(&exe)?;
    for (n, hash) in spec.blocks {
        let bytes = fetch(&format!("blocks/{hash}.qsb"), n)?;
        check(bytes.len() == n && digest(&bytes) == hash)?;
        output.write_all(&bytes)?;
    }
    output.sync_all()?;
    drop(output);
    plain(&exe)?;
    let mut input = OpenOptions::new();
    input.read(true);
    #[cfg(windows)]
    {
        use std::os::windows::fs::OpenOptionsExt;
        input.share_mode(1);
    }
    let mut guard = input.open(&exe)?;
    let mut hash = Sha256::new();
    check(
        guard.metadata()?.len() == spec.size as u64
            && io::copy(&mut guard, &mut hash)? == spec.size as u64
            && format!("{:x}", hash.finalize()) == spec.sha256,
    )?;
    check(verify(&exe, seq, &spec.sha256)?)?;
    if !ready() {
        return Ok(Migration::Deferred);
    }
    // A lost acknowledgement or cancelled OS prompt must survive a restart.
    if prior {
        let tmp = stage.0.join("retry");
        mark(&tmp, &receipt)?;
        fs::rename(tmp, &prompt)?;
    } else {
        mark(&prompt, &receipt)?;
    }
    if !install(&exe, seq, &spec.sha256)? {
        return Ok(Migration::Declined);
    }
    mark(&done, &receipt)?;
    Ok(Migration::Installed)
}

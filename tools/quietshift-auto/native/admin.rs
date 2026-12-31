//! Resolve a worker inside the trusted parent's protected installation.
//! Never take the set, root, key, component id or minimum from a webview.
//! Requires the same serde, sha2, ed25519-dalek and base64ct crates as WinDeck.
use base64ct::{Base64, Encoding};
use ed25519_dalek::{Signature, VerifyingKey};
use serde::Serialize;
use serde_json::Value;
use sha2::{Digest, Sha256};
use std::collections::HashSet;
use std::fs;
use std::io::{self, Read};
use std::path::{Path, PathBuf};

fn invalid() -> io::Error {
    io::Error::other("invalid QuietShift worker binding")
}

fn require(ok: bool) -> io::Result<()> {
    if ok {
        Ok(())
    } else {
        Err(invalid())
    }
}

fn text(v: &Value) -> io::Result<&str> {
    v.as_str().ok_or_else(invalid)
}

fn signature(key: &VerifyingKey, msg: &[u8], sig: &[u8]) -> io::Result<()> {
    let sig = Signature::from_slice(sig).map_err(|_| invalid())?;
    key.verify_strict(msg, &sig).map_err(|_| invalid())
}

fn version(tag: &str) -> io::Result<[u32; 3]> {
    let mut parts = tag.strip_prefix('v').ok_or_else(invalid)?.split('.');
    let mut out = [0; 3];
    for n in &mut out {
        let s = parts.next().ok_or_else(invalid)?;
        *n = s.parse().map_err(|_| invalid())?;
        require(*n <= 999_999 && n.to_string() == s)?;
    }
    require(parts.next().is_none() && out[0] <= 9999)?;
    Ok(out)
}

#[derive(Serialize)]
struct File<'a> {
    name: &'a str,
    size: u64,
    sha256: &'a str,
    exec: bool,
}

// Refuse extra DLLs, unknown subdirectories and reparse points even if the
// listed worker itself still matches the signed digest.
fn inventory(dir: &Path, remaining: &mut HashSet<PathBuf>) -> io::Result<()> {
    for row in fs::read_dir(dir)? {
        let path = row?.path();
        require(remaining.remove(&path))?;
        let meta = fs::symlink_metadata(&path)?;
        require(!meta.is_symlink())?;
        #[cfg(windows)]
        {
            use std::os::windows::fs::MetadataExt;
            require(meta.file_attributes() & 0x400 == 0)?;
        }
        if meta.is_dir() {
            inventory(&path, remaining)?;
        } else {
            require(meta.is_file())?;
            #[cfg(unix)]
            {
                use std::os::unix::fs::MetadataExt;
                require(meta.nlink() == 1)?;
            }
        }
    }
    Ok(())
}

/// Call immediately before starting an administrator operation, including after
/// a rollback. The publisher callback must also enforce the application's own
/// platform policy (PE version, pinned signer, held versions and digests).
pub fn verified_admin(
    install: &Path,
    app_id: &str,
    key: &VerifyingKey,
    set: &Value,
    worker: &str,
    minimum: [u32; 3],
    publisher: impl FnOnce(&Path, &str) -> bool,
) -> io::Result<PathBuf> {
    require(install.is_absolute() && !app_id.contains('\n'))?;
    let mut bytes = Vec::new();
    fs::File::open(text(&set["receipt"])?)?
        .take((16 << 20) + 1)
        .read_to_end(&mut bytes)?;
    require((65..=16 << 20).contains(&bytes.len()))?;
    require(format!("{:x}", Sha256::digest(&bytes)) == text(&set["hash"])?)?;
    let (sig, msg) = bytes.split_at(64);
    signature(key, msg, sig)?;
    let seq = set["version"].as_u64().ok_or_else(invalid)?;
    let prefix = format!("quietshift/1\n{app_id}\n{seq}\n");
    let doc: Value =
        serde_json::from_slice(msg.strip_prefix(prefix.as_bytes()).ok_or_else(invalid)?)?;
    let image = &doc["image"];
    let arch = match std::env::consts::ARCH {
        "x86_64" => "x64",
        "aarch64" => "arm64",
        "x86" => "ia32",
        _ => return Err(invalid()),
    };
    let os = if cfg!(windows) { "win32" } else { "linux" };
    require(
        doc["format"] == "quietshift/components/1"
            && image["format"] == "quietshift/native/1"
            && image["framework"] == "tauri"
            && image["version"] == seq
            && image["origin"] == seq
            && image["os"] == os
            && image["arch"] == arch,
    )?;
    let entries = image["entries"].as_array().ok_or_else(invalid)?;
    let mut files = Vec::new();
    let mut entry = None;
    for c in doc["components"].as_array().ok_or_else(invalid)? {
        if c["scope"] != "machine" {
            continue;
        }
        let role = text(&c["role"])?;
        for (i, item) in c["files"]
            .as_array()
            .ok_or_else(invalid)?
            .iter()
            .enumerate()
        {
            let name = text(item)?;
            require(name.split('/').all(|p| {
                !p.is_empty()
                    && !p.starts_with('.')
                    && !p.ends_with('.')
                    && p.bytes()
                        .all(|b| b.is_ascii_alphanumeric() || b"._-".contains(&b))
            }))?;
            let spec = &entries.iter().find(|e| e[0] == name).ok_or_else(invalid)?[1];
            files.push(File {
                name,
                size: spec["size"].as_u64().ok_or_else(invalid)?,
                sha256: text(&spec["sha256"])?,
                exec: i == 0 && !matches!(role, "library" | "resource" | "sdk"),
            });
            if c["id"] == worker && i == 0 {
                let tag = text(&c["version"])?;
                require(entry.is_none() && role == "admin" && version(tag)? >= minimum)?;
                entry = Some((name, tag));
            }
        }
    }
    let (name, tag) = entry.ok_or_else(invalid)?;
    let body = serde_json::to_string(&files)?;
    let message = format!("quietshift/protected/1\n{app_id}\n{os}-{arch}\n{seq}\n{body}");
    let auth = Base64::decode_vec(text(&doc["authorization"])?).map_err(|_| invalid())?;
    signature(key, message.as_bytes(), &auth)?;
    let protected = fs::canonicalize(install)?
        .join("component-machine")
        .join(format!("{:x}", Sha256::digest(body.as_bytes())));
    require(fs::canonicalize(&protected)? == protected)?;
    // Verify the worker's protected dependencies too. The fixed parent derives
    // the path from the catalog. No path in the IPC reply is used to elevate.
    let resolve = |relative: &str| protected.join(relative.split('/').collect::<PathBuf>());
    let mut remaining = HashSet::new();
    for file in &files {
        let path = resolve(file.name);
        remaining.extend(
            path.ancestors()
                .take_while(|p| *p != protected)
                .map(Path::to_path_buf),
        );
    }
    inventory(&protected, &mut remaining)?;
    require(remaining.is_empty())?;
    for file in files {
        let path = resolve(file.name);
        require(fs::canonicalize(&path)? == path)?;
        let mut input = fs::File::open(path)?;
        require(input.metadata()?.is_file() && input.metadata()?.len() == file.size)?;
        let mut hash = Sha256::new();
        require(io::copy(&mut input, &mut hash)? == file.size)?;
        require(format!("{:x}", hash.finalize()) == file.sha256)?;
    }
    let path = resolve(name);
    require(publisher(&path, tag))?;
    Ok(path)
}

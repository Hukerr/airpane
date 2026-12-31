//! Synchronous worker-thread bridge for an unprivileged Windows application.
//! Requires serde_json 1 and sha2 0.10. Keep project-specific validation in Rust.
use serde_json::Value;
use sha2::{Digest, Sha256};
use std::io::{self, Read, Write};
use std::path::Path;
use std::process::{Command, Stdio};
use std::time::{Duration, Instant};

fn invoke(dir: &Path, args: &[&str], manifest: &[u8]) -> io::Result<Value> {
    if !dir.is_absolute() {
        return Err(io::Error::other("invalid bridge arguments"));
    }
    let bin = if cfg!(windows) { "node.exe" } else { "node" };
    let mut command = Command::new(dir.join("runtime").join(bin));
    command
        .current_dir(dir)
        .arg(dir.join("start.cjs"))
        .args(args)
        .env_clear()
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::null());
    for name in [
        "SystemRoot",
        "SystemDrive",
        "USERPROFILE",
        "LOCALAPPDATA",
        "TEMP",
        "TMP",
        "HOME",
        "LANG",
    ] {
        if let Some(value) = std::env::var_os(name) {
            command.env(name, value);
        }
    }
    #[cfg(windows)]
    {
        use std::os::windows::process::CommandExt;
        command.creation_flags(0x08000000);
    }
    let mut child = command.spawn()?;
    let mut input = child.stdin.take().expect("piped stdin");
    let data = manifest.to_vec();
    let writer = std::thread::spawn(move || input.write_all(&data));
    let end = Instant::now() + Duration::from_secs(30);
    let status = loop {
        match child.try_wait() {
            Ok(Some(status)) => break status,
            Ok(None) if Instant::now() < end => std::thread::sleep(Duration::from_millis(40)),
            _ => {
                let _ = child.kill();
                let _ = child.wait();
                return Err(io::Error::other("QuietShift timeout"));
            }
        }
    };
    writer
        .join()
        .map_err(|_| io::Error::other("stdin failed"))??;
    if !status.success() {
        return Err(io::Error::other("QuietShift bridge unavailable"));
    }
    let mut bytes = Vec::new();
    child
        .stdout
        .take()
        .expect("piped stdout")
        .take(8193)
        .read_to_end(&mut bytes)?;
    if bytes.len() > 8192 {
        return Err(io::Error::other("QuietShift response too large"));
    }
    Ok(serde_json::from_slice(&bytes)?)
}

/// Schedule this independently of app updates, including HTTP 304 and offline checks.
pub fn refresh_sdk(dir: &Path) -> io::Result<Value> {
    let status = invoke(dir, &["sdk", "check"], &[])?;
    if !status["enabled"].is_boolean()
        || ["policy", "active", "bundled"]
            .iter()
            .any(|key| status[*key].as_str().unwrap_or_default().is_empty())
    {
        return Err(io::Error::other("invalid SDK status"));
    }
    Ok(status)
}

pub fn inspect(dir: &Path, id: &str, current: &str, manifest: &[u8]) -> io::Result<Value> {
    inspect_using(dir, id, manifest, &["native", current, "--stdin"])
}

/// Use when refresh_sdk already has its own timer. No SDK network request.
pub fn inspect_cached(dir: &Path, id: &str, current: &str, manifest: &[u8]) -> io::Result<Value> {
    inspect_using(
        dir,
        id,
        manifest,
        &["native", current, "--stdin", "--cached-sdk"],
    )
}

fn inspect_using(dir: &Path, id: &str, manifest: &[u8], args: &[&str]) -> io::Result<Value> {
    if manifest.is_empty() || manifest.len() > 16 << 20 {
        return Err(io::Error::other("invalid bridge arguments"));
    }
    let offer = invoke(dir, args, manifest)?;
    if offer["format"] != "quietshift/offer/1"
        || offer["id"] != id
        || offer["digest"] != format!("{:x}", Sha256::digest(manifest))
        || offer["sdk"].as_str().unwrap_or_default().is_empty()
        || offer["version"].as_u64().unwrap_or(0) == 0
        || !matches!(offer["status"].as_str(), Some("available" | "unchanged"))
    {
        return Err(io::Error::other("invalid QuietShift response"));
    }
    Ok(offer)
}

/// Application polling only. A missing delay means manual mode.
#[derive(Debug)]
pub struct CheckPlan {
    pub choice: String,
    pub default_interval: String,
    pub interval_ms: u64,
    pub delay_ms: Option<u64>,
}

fn check_plan(dir: &Path, args: &[&str], plan: bool) -> io::Result<CheckPlan> {
    let row = invoke(dir, args, &[])?;
    let invalid = || io::Error::other("invalid QuietShift check plan");
    let text = |key: &str| {
        row[key]
            .as_str()
            .filter(|x| !x.is_empty())
            .map(String::from)
            .ok_or_else(invalid)
    };
    let interval_ms = row["intervalMs"].as_u64().ok_or_else(invalid)?;
    if (interval_ms != 0 && !(1000..=604800000).contains(&interval_ms))
        || row["enabled"] != (interval_ms > 0)
    {
        return Err(invalid());
    }
    let delay_ms = match row["delayMs"].as_u64() {
        Some(d) if plan && interval_ms > 0 && d <= 2147483647 => Some(d),
        None if row["delayMs"].is_null() && (!plan || interval_ms == 0) => None,
        _ => return Err(invalid()),
    };
    Ok(CheckPlan {
        choice: text("choice")?,
        default_interval: text("defaultInterval")?,
        interval_ms,
        delay_ms,
    })
}

/// Persist the user's choice. Replan the existing timer after a successful edit.
pub fn set_check_interval(dir: &Path, choice: &str) -> io::Result<CheckPlan> {
    if matches!(choice, "status" | "plan") {
        return Err(io::Error::other("expected an interval"));
    }
    check_plan(dir, &["checks", choice], false)
}

/// Use startup, online or normal. Reset failures on success including HTTP 304.
pub fn plan_checks(dir: &Path, failures: u32, event: &str) -> io::Result<CheckPlan> {
    check_plan(dir, &["checks", "plan", &failures.to_string(), event], true)
}

/// Run on a dedicated worker. Send OS link transitions independently of app
/// updates. Drop the last sender on shutdown. Serialize refresh_sdk with
/// inspect_cached inside the callback. Report errors there and return Err so a
/// reconnect that raced a failed check can trigger one catch-up attempt.
pub fn watch_sdk(
    dir: &Path,
    link: std::sync::mpsc::Receiver<bool>,
    mut refresh: impl FnMut() -> io::Result<()>,
) -> io::Result<()> {
    use std::sync::mpsc::{RecvTimeoutError, TryRecvError};

    let plan = invoke(dir, &["native", "--sdk-plan"], &[])?;
    let ms = match (
        plan["format"].as_str(),
        plan["enabled"].as_bool(),
        plan["intervalMs"].as_u64(),
    ) {
        (Some("quietshift/sdk-plan/1"), Some(false), Some(0)) => return Ok(()),
        (Some("quietshift/sdk-plan/1"), Some(true), Some(ms @ 1000..=604800000)) => ms,
        _ => return Err(io::Error::other("invalid SDK schedule")),
    };
    let interval = Duration::from_millis(ms);
    let mut next = Instant::now();
    let mut online = true;
    let mut absorb = false;
    loop {
        let value = match link.try_recv() {
            Err(TryRecvError::Disconnected) => break,
            Ok(value) => value,
            Err(TryRecvError::Empty) => {
                absorb = false;
                if online {
                    let delay = next.saturating_duration_since(Instant::now());
                    if delay.is_zero() {
                        absorb = refresh().is_ok();
                        next = Instant::now() + interval;
                        continue;
                    }
                    match link.recv_timeout(delay) {
                        Ok(value) => value,
                        Err(RecvTimeoutError::Timeout) => continue,
                        Err(RecvTimeoutError::Disconnected) => break,
                    }
                } else {
                    match link.recv() {
                        Ok(value) => value,
                        Err(_) => break,
                    }
                }
            }
        };
        if !online && value && !absorb {
            next = Instant::now();
        }
        online = value;
    }
    Ok(())
}

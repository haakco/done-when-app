//! Which account this device last used per host. Holds no tokens, so offline commands can open
//! the right local database and a lapsed sign-in is never mistaken for "nobody signed in".

use std::collections::BTreeMap;
use std::fs;
use std::path::{Path, PathBuf};
use std::sync::Mutex;
use std::sync::atomic::{AtomicU64, Ordering};

use serde::{Deserialize, Serialize};

use crate::error::{ClientError, ClientResult};

/// File name used inside a client's data directory.
pub const SESSION_IDENTITIES_FILE: &str = "session-identities.json";

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
struct IdentityFile {
    /// Normalized host origin -> native sign-in `client_id`.
    #[serde(default)]
    client_ids: BTreeMap<String, String>,
    /// Normalized host origin -> identity of the account signed in there. Removed on sign-out.
    #[serde(default)]
    accounts: BTreeMap<String, String>,
}

/// Remembered sign-in facts for one host.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub(crate) struct KnownIdentity {
    pub client_id: Option<String>,
    pub account: Option<String>,
}

/// Reads and writes [`KnownIdentity`], in memory only when no path is configured.
#[derive(Debug, Default)]
pub(crate) struct IdentityRecord {
    path: Option<PathBuf>,
    memory: Mutex<IdentityFile>,
}

impl IdentityRecord {
    pub fn at(path: PathBuf) -> Self {
        Self {
            path: Some(path),
            memory: Mutex::default(),
        }
    }

    pub fn load(&self, host: &str) -> KnownIdentity {
        let file = self.read();
        KnownIdentity {
            client_id: file.client_ids.get(host).cloned(),
            account: file.accounts.get(host).cloned(),
        }
    }

    pub fn save(&self, host: &str, known: &KnownIdentity) -> ClientResult<()> {
        let before = self.read();
        let mut file = before.clone();
        set_or_remove(&mut file.client_ids, host, known.client_id.as_ref());
        set_or_remove(&mut file.accounts, host, known.account.as_ref());
        if file == before {
            return Ok(());
        }
        if let Some(path) = &self.path {
            let json = serde_json::to_vec_pretty(&file)
                .map_err(|e| ClientError::InvalidInput(format!("encode sign-in record: {e}")))?;
            write_private_file(path, &json)?;
        } else if let Ok(mut memory) = self.memory.lock() {
            *memory = file;
        }
        Ok(())
    }

    fn read(&self) -> IdentityFile {
        match &self.path {
            Some(path) => fs::read(path)
                .ok()
                .and_then(|raw| serde_json::from_slice(&raw).ok())
                .unwrap_or_default(),
            None => self
                .memory
                .lock()
                .map(|memory| memory.clone())
                .unwrap_or_default(),
        }
    }
}

fn set_or_remove(map: &mut BTreeMap<String, String>, host: &str, value: Option<&String>) {
    match value {
        Some(value) => map.insert(host.to_owned(), value.clone()),
        None => map.remove(host),
    };
}

/// Replaces `path` in one step so an interrupted write never leaves half a file behind.
pub(crate) fn write_private_file(path: &Path, bytes: &[u8]) -> ClientResult<()> {
    use std::io::Write;

    if let Some(parent) = path.parent()
        && !parent.as_os_str().is_empty()
    {
        fs::create_dir_all(parent)?;
    }
    static NEXT_TEMP: AtomicU64 = AtomicU64::new(0);
    let mut temp = path.as_os_str().to_os_string();
    temp.push(format!(
        ".{}.{}.tmp",
        std::process::id(),
        NEXT_TEMP.fetch_add(1, Ordering::Relaxed)
    ));
    let temp = PathBuf::from(temp);
    let mut options = fs::OpenOptions::new();
    options.write(true).create(true).truncate(true);
    #[cfg(unix)]
    std::os::unix::fs::OpenOptionsExt::mode(&mut options, 0o600);
    let mut file = options.open(&temp)?;
    file.write_all(bytes)?;
    file.sync_all()?;
    drop(file);
    fs::rename(&temp, path)?;
    Ok(())
}

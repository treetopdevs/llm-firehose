use std::sync::Mutex;
use tauri_plugin_shell::ShellExt;

// The webview can only launch the exact URL returned by the bundled resolver.
#[derive(Default)]
pub struct Destination(Mutex<String>);

impl Destination {
    fn remember(&self, url: String) {
        *self.0.lock().unwrap() = url;
    }

    fn claim(&self, url: &str) -> bool {
        let mut saved = self.0.lock().unwrap();
        if url.is_empty() || *saved != url {
            return false;
        }
        saved.clear();
        true
    }
}

#[tauri::command]
pub async fn find_agent_thread(
    app: tauri::AppHandle,
    destination: tauri::State<'_, Destination>,
    source: String,
    id: String,
) -> Result<String, String> {
    destination.remember(String::new());
    let failure = "Thread lookup unavailable";
    if !matches!(source.as_str(), "codex" | "claude-code") || id.len() != 36 {
        return Ok(String::new());
    }
    let output = app.shell().sidecar("firehosed").map_err(|_| failure)?
        .args(["t3-thread", &source, &id]).output().await.map_err(|_| failure)?;
    if !output.status.success() {
        return Err(failure.into());
    }
    let url = String::from_utf8(output.stdout).map_err(|_| failure)?.trim().to_owned();
    if !url.is_empty() && !url.starts_with("t3code://threads/") {
        return Err(failure.into());
    }
    destination.remember(url.clone());
    Ok(url)
}

#[tauri::command]
pub fn open_agent_thread(
    app: tauri::AppHandle,
    destination: tauri::State<'_, Destination>,
    url: String,
) -> Result<(), String> {
    if !destination.claim(&url) {
        return Err("Find this thread again".into());
    }
    #[allow(deprecated)] // Use the shell plugin already bundled with the app.
    app.shell().open(url, None).map_err(|_| "Could not open T3 Code".into())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn opens_only_the_last_resolved_destination_once() {
        let pending = Destination::default();
        let target = "t3code://threads/env/thread";
        pending.remember(target.into());
        assert!(!pending.claim("https://invalid"));
        assert!(pending.claim(target));
        assert!(!pending.claim(target));
        assert!(!pending.claim(""));
    }
}

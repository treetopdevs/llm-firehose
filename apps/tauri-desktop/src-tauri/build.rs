fn main() {
    tauri_build::try_build(tauri_build::Attributes::new().app_manifest(
        tauri_build::AppManifest::new().commands(&[
            "open_path",
            "prune_preview",
            "prune_apply",
            "find_agent_thread",
            "open_agent_thread",
        ]),
    ))
    .expect("failed to run tauri-build");
}

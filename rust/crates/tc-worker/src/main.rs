//! `towncrier-worker-rs` CLI binary.
//!
//! Ported from Go `cmd/towncrier-worker/main.go`.

#![forbid(unsafe_code)]

use std::path::PathBuf;

use clap::{ArgMatches, CommandFactory, FromArgMatches, Parser};
use tc_worker::{
    default_config, load_config, parse_ollama_url_list, parse_tts_models, Config, Runner,
};

const APP_VERSION: &str = env!("CARGO_PKG_VERSION");

/// CLI arguments matching Go `cmd/towncrier-worker` flags (supports both `--flag` and Go-style single-dash flags).
#[derive(Debug, Parser)]
#[command(
    name = "towncrier-worker-rs",
    version = APP_VERSION,
    about = "TownCrier remote processing worker (TTS, STT, Translate, LLM offload)"
)]
struct Cli {
    /// Optional path to JSON worker config file.
    #[arg(long = "config")]
    config: Option<PathBuf>,

    /// HTTP listen address (e.g. :8770).
    #[arg(long = "listen")]
    listen: Option<String>,

    /// UDP LAN discovery port (0 to disable).
    #[arg(long = "discovery-port")]
    discovery_port: Option<u16>,

    /// Worker display name for LAN discovery.
    #[arg(long = "name")]
    name: Option<String>,

    /// Directory for TTS model packs and requested_models.json.
    #[arg(long = "model-dir")]
    model_dir: Option<String>,

    /// Optional allowlist of TTS model families served to clients (repeatable or comma-separated; or TOWNCRIER_TTS_MODELS env).
    #[arg(long = "tts-models")]
    tts_models: Vec<String>,

    /// Directory for Whisper STT model packs.
    #[arg(long = "stt-model-dir")]
    stt_model_dir: Option<String>,

    /// Whisper STT model family served to clients (whisper_tiny, whisper_base, whisper_small, whisper_turbo).
    #[arg(long = "stt-model")]
    stt_model: Option<String>,

    /// Enable GPU execution provider where supported.
    #[arg(long = "gpu", default_missing_value = "true", num_args = 0..=1, action = clap::ArgAction::Set)]
    gpu: Option<bool>,

    /// Override GPU acceleration for TTS only (defaults to --gpu when unset).
    #[arg(long = "tts-gpu", default_missing_value = "true", num_args = 0..=1, action = clap::ArgAction::Set)]
    tts_gpu: Option<bool>,

    /// CPU inference threads.
    #[arg(long = "threads")]
    threads: Option<i32>,

    /// Max clause words per streaming TTS chunk.
    #[arg(long = "max-clause")]
    max_clause: Option<i32>,

    /// Idle minutes before unloading local model sessions (0 = keep loaded).
    #[arg(long = "idle-unload")]
    idle_unload: Option<i32>,

    /// Ollama endpoint URL(s) for translation (repeatable or comma-separated).
    #[arg(long = "ollama-url")]
    ollama_url: Vec<String>,

    /// Optional dedicated Ollama endpoint URL(s) for /v1/llm/chat (repeatable or comma-separated).
    #[arg(long = "llm-ollama-url")]
    llm_ollama_url: Vec<String>,

    /// Ollama translation model served to clients (e.g. translategemma:4b).
    #[arg(long = "translate-model")]
    translate_model: Option<String>,

    /// Optional path to JSON Ollama translation prompt config.
    #[arg(long = "translate-prompt-file")]
    translate_prompt_file: Option<String>,

    /// Optional external whisper.cpp HTTP server URL.
    #[arg(long = "whisper-url")]
    whisper_url: Option<String>,

    /// Interval to check upstream model digests (e.g. 30m).
    #[arg(long = "update-check-interval")]
    update_check_interval: Option<String>,

    /// Zero-client idle duration before applying automatic model updates (e.g. 1h).
    #[arg(long = "update-idle")]
    update_idle: Option<String>,

    /// Idle duration with 0 client references before evicting a custom blend (e.g. 24h).
    #[arg(long = "blend-idle")]
    blend_idle: Option<String>,

    /// Maximum active custom voice blends allowed on worker (capped at 100).
    #[arg(long = "max-blends")]
    max_blends: Option<usize>,

    /// Optional Bearer auth token (or TOWNCRIER_REMOTE_TOKEN env).
    #[arg(long = "token")]
    token: Option<String>,

    /// Respond only to worker peer discovery probes (invisible to desktop clients).
    #[arg(long = "peer-only", default_missing_value = "true", num_args = 0..=1, action = clap::ArgAction::Set)]
    peer_only: Option<bool>,

    /// Peer worker URL(s) to route non-local TTS models to (repeatable or comma-separated).
    #[arg(long = "tts-peer-url")]
    tts_peer_url: Vec<String>,

    /// Bearer token for peer TTS workers (defaults to --token).
    #[arg(long = "tts-peer-token")]
    tts_peer_token: Option<String>,

    /// Periodically discover peer-only TTS workers on LAN UDP discovery port.
    #[arg(long = "discover-tts-peers", default_missing_value = "true", num_args = 0..=1, action = clap::ArgAction::Set)]
    discover_tts_peers: Option<bool>,

    /// Disable Whisper STT subsystem on this worker.
    #[arg(long = "disable-stt", default_missing_value = "true", num_args = 0..=1, action = clap::ArgAction::Set)]
    disable_stt: Option<bool>,

    /// Disable Ollama translation and LLM chat subsystems on this worker.
    #[arg(long = "disable-translate", default_missing_value = "true", num_args = 0..=1, action = clap::ArgAction::Set)]
    disable_translate: Option<bool>,
}

/// Normalizes Go `flag`-style single-dash long flags (e.g. `-config`, `-tts-gpu=false`)
/// into standard `--flag` form for `clap`.
fn normalize_go_style_args(args: &[String]) -> Vec<String> {
    let known = [
        "config",
        "listen",
        "discovery-port",
        "name",
        "model-dir",
        "tts-models",
        "stt-model-dir",
        "stt-model",
        "gpu",
        "tts-gpu",
        "threads",
        "max-clause",
        "idle-unload",
        "ollama-url",
        "llm-ollama-url",
        "translate-model",
        "translate-prompt-file",
        "whisper-url",
        "update-check-interval",
        "update-idle",
        "blend-idle",
        "max-blends",
        "token",
        "peer-only",
        "tts-peer-url",
        "tts-peer-token",
        "discover-tts-peers",
        "disable-stt",
        "disable-translate",
        "help",
        "version",
    ];
    let mut out = Vec::with_capacity(args.len());
    for arg in args {
        if let Some(rest) = arg.strip_prefix('-') {
            if !rest.starts_with('-') {
                let flag_name = rest.split('=').next().unwrap_or(rest);
                if known.contains(&flag_name) {
                    out.push(format!("-{arg}"));
                    continue;
                }
            }
        }
        out.push(arg.clone());
    }
    out
}

/// Parses CLI arguments and merges explicit flags on top of `--config` (or defaults).
pub fn parse_worker_flags<I, S>(args: I) -> Result<Config, String>
where
    I: IntoIterator<Item = S>,
    S: Into<String>,
{
    let raw: Vec<String> = args.into_iter().map(Into::into).collect();
    let normalized = normalize_go_style_args(&raw);
    let mut argv = Vec::with_capacity(normalized.len() + 1);
    argv.push("towncrier-worker-rs".to_string());
    argv.extend(normalized);

    let matches: ArgMatches = Cli::command()
        .try_get_matches_from(argv)
        .map_err(|e| e.to_string())?;
    let cli = Cli::from_arg_matches(&matches).map_err(|e| e.to_string())?;

    let mut cfg = if let Some(ref path) = cli.config {
        load_config(path)?
    } else {
        default_config()
    };

    if let Some(v) = cli.listen {
        cfg.listen = v;
    }
    if let Some(v) = cli.discovery_port {
        cfg.discovery_port = v;
    }
    if let Some(v) = cli.name {
        cfg.name = v;
    }
    if let Some(v) = cli.model_dir {
        cfg.model_dir = v;
    }
    if !cli.tts_models.is_empty() {
        cfg.tts_models = parse_tts_models(&cli.tts_models);
    }
    if let Some(v) = cli.stt_model_dir {
        cfg.stt_model_dir = v;
    }
    if let Some(v) = cli.stt_model {
        cfg.stt_model = v;
    }
    if let Some(v) = cli.gpu {
        cfg.use_gpu = v;
    }
    if let Some(v) = cli.tts_gpu {
        cfg.tts_use_gpu = Some(v);
    }
    if let Some(v) = cli.threads {
        cfg.threads = v;
    }
    if let Some(v) = cli.max_clause {
        cfg.max_clause_words = v;
    }
    if let Some(v) = cli.idle_unload {
        cfg.idle_unload_minutes = v;
    }
    if !cli.ollama_url.is_empty() {
        let parsed = parse_ollama_url_list(&cli.ollama_url);
        if !parsed.is_empty() {
            cfg.ollama_url = parsed[0].clone();
            cfg.ollama_urls = parsed;
        }
    }
    if !cli.llm_ollama_url.is_empty() {
        cfg.llm_ollama_urls = parse_ollama_url_list(&cli.llm_ollama_url);
    }
    if let Some(v) = cli.translate_model {
        cfg.translate_model = v;
    }
    if let Some(v) = cli.translate_prompt_file {
        cfg.translate_prompt_file = v;
    }
    if let Some(v) = cli.whisper_url {
        cfg.whisper_url = v;
    }
    if let Some(v) = cli.update_check_interval {
        cfg.update_check_interval = v;
    }
    if let Some(v) = cli.update_idle {
        cfg.update_idle_duration = v;
    }
    if let Some(v) = cli.blend_idle {
        cfg.blend_idle_duration = v;
    }
    if let Some(v) = cli.max_blends {
        cfg.max_custom_blends = v;
    }
    if let Some(v) = cli.token {
        cfg.token = v;
    }
    if let Some(v) = cli.peer_only {
        cfg.peer_only = v;
    }
    if !cli.tts_peer_url.is_empty() {
        cfg.tts_peer_urls = parse_ollama_url_list(&cli.tts_peer_url);
    }
    if let Some(v) = cli.tts_peer_token {
        cfg.tts_peer_token = v;
    }
    if let Some(v) = cli.discover_tts_peers {
        cfg.discover_tts_peers = v;
    }
    if let Some(v) = cli.disable_stt {
        cfg.disable_stt = v;
    }
    if let Some(v) = cli.disable_translate {
        cfg.disable_translate = v;
    }

    Ok(cfg)
}

async fn wait_for_shutdown() {
    let ctrl_c = async {
        let _ = tokio::signal::ctrl_c().await;
    };
    #[cfg(unix)]
    let terminate = async {
        if let Ok(mut sig) =
            tokio::signal::unix::signal(tokio::signal::unix::SignalKind::terminate())
        {
            sig.recv().await;
        }
    };
    #[cfg(not(unix))]
    let terminate = std::future::pending::<()>();

    tokio::select! {
        _ = ctrl_c => {}
        _ = terminate => {}
    }
}

#[tokio::main]
async fn main() {
    tracing_subscriber::fmt()
        .with_env_filter(
            tracing_subscriber::EnvFilter::try_from_default_env()
                .unwrap_or_else(|_| tracing_subscriber::EnvFilter::new("info")),
        )
        .with_target(false)
        .init();

    let raw_args: Vec<String> = std::env::args().skip(1).collect();
    if raw_args
        .iter()
        .any(|a| a == "-h" || a == "--help" || a == "-help")
    {
        let _ = Cli::command().print_help();
        println!();
        return;
    }
    if raw_args
        .iter()
        .any(|a| a == "-V" || a == "--version" || a == "-version")
    {
        println!("towncrier-worker-rs {APP_VERSION}");
        return;
    }

    let cfg = match parse_worker_flags(raw_args) {
        Ok(c) => c,
        Err(err) => {
            eprintln!("[Worker] Argument error: {err}");
            std::process::exit(2);
        }
    };

    let runner = Runner::new(cfg, APP_VERSION);
    if let Err(err) = runner.start().await {
        eprintln!("[Worker] Failed to start worker: {err}");
        std::process::exit(1);
    }

    wait_for_shutdown().await;
    tracing::info!("[Worker] Shutting down...");
    if let Err(err) = runner.stop().await {
        eprintln!("[Worker] Shutdown error: {err}");
        std::process::exit(1);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use tc_worker::save_config;

    // 23. TestParseWorkerFlagsConfigAndOverrides
    #[test]
    fn parse_worker_flags_config_and_overrides() {
        let prev = std::env::var("TOWNCRIER_TTS_GPU").ok();
        std::env::set_var("TOWNCRIER_TTS_GPU", "");

        let dir = tempfile::tempdir().expect("tempdir");
        let cfg_path = dir.path().join("worker.json");

        let mut base = default_config();
        base.name = "from-file".to_string();
        base.listen = ":9001".to_string();
        base.discovery_port = 9002;
        base.use_gpu = false;
        base.model_dir = dir.path().join("models").to_string_lossy().into_owned();
        base.stt_model_dir = dir.path().join("stt").to_string_lossy().into_owned();
        save_config(&cfg_path, &base).expect("save_config");

        let prompt_path = dir
            .path()
            .join("prompt.json")
            .to_string_lossy()
            .into_owned();
        let cfg_str = cfg_path.to_string_lossy().into_owned();

        let got = parse_worker_flags([
            "-config",
            &cfg_str,
            "-listen",
            ":9099",
            "-threads",
            "8",
            "-gpu",
            "-tts-gpu=false",
            "-stt-model",
            "small",
            "-translate-model",
            "translategemma:4b",
            "-translate-prompt-file",
            &prompt_path,
            "-token",
            "override-token",
        ])
        .expect("parse_worker_flags");

        assert_eq!(got.name, "from-file");
        assert!(got.use_gpu);
        assert_eq!(got.tts_use_gpu, Some(false));
        assert!(!got.effective_tts_use_gpu());
        assert_eq!(got.stt_model, "small");
        assert_eq!(got.listen, ":9099");
        assert_eq!(got.threads, 8);
        assert_eq!(got.translate_model, "translategemma:4b");
        assert_eq!(got.translate_prompt_file, prompt_path);
        assert_eq!(got.token, "override-token");

        // Omitting -tts-gpu leaves tts_use_gpu None so it inherits use_gpu=false from config file.
        let got_inherit =
            parse_worker_flags(["-config", &cfg_str]).expect("parse_worker_flags inherit");
        assert!(!got_inherit.use_gpu);
        assert_eq!(got_inherit.tts_use_gpu, None);
        assert!(!got_inherit.effective_tts_use_gpu());

        match prev {
            Some(v) => std::env::set_var("TOWNCRIER_TTS_GPU", v),
            None => std::env::remove_var("TOWNCRIER_TTS_GPU"),
        }
    }

    // 24. TestParseWorkerFlagsMultipleOllamaURLs
    #[test]
    fn parse_worker_flags_multiple_ollama_urls() {
        let got = parse_worker_flags([
            "--ollama-url",
            "http://192.168.86.125:11434/",
            "--ollama-url",
            "http://192.168.86.15:11434,http://192.168.86.125:11434",
            "--llm-ollama-url",
            "http://192.168.86.20:11434/;http://192.168.86.21:11434",
        ])
        .expect("parse_worker_flags");

        let want_main = vec!["http://192.168.86.125:11434", "http://192.168.86.15:11434"];
        assert_eq!(got.ollama_urls, want_main);
        assert_eq!(got.ollama_url, want_main[0]);

        let want_llm = vec!["http://192.168.86.20:11434", "http://192.168.86.21:11434"];
        assert_eq!(got.llm_ollama_urls, want_llm);
    }
}

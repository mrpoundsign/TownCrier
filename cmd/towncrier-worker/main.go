package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/mrpoundsign/TownCrier/internal/worker"
)

type stringSliceFlag struct {
	vals       []string
	defaultStr string
}

func (f *stringSliceFlag) String() string {
	if len(f.vals) == 0 {
		return f.defaultStr
	}
	return strings.Join(f.vals, ",")
}

func (f *stringSliceFlag) Set(val string) error {
	f.vals = append(f.vals, worker.ParseOllamaURLList(val)...)
	return nil
}

// AppVersion is injected at build time via -ldflags "-X main.AppVersion=...".
var AppVersion = "dev"

func parseWorkerFlags(args []string) (worker.Config, error) {
	cfg := worker.DefaultConfig()
	fs := flag.NewFlagSet("towncrier-worker", flag.ContinueOnError)

	configPath := fs.String("config", "", "Optional path to JSON worker config file")
	listen := fs.String("listen", cfg.Listen, "HTTP listen address (e.g. :8770)")
	discPort := fs.Int("discovery-port", cfg.DiscoveryPort, "UDP LAN discovery port (0 to disable)")
	name := fs.String("name", cfg.Name, "Worker display name for LAN discovery")
	modelDir := fs.String("model-dir", cfg.ModelDir, "Directory for TTS model packs and requested_models.json")
	var ttsModelFlags stringSliceFlag
	fs.Var(&ttsModelFlags, "tts-models", "Optional allowlist of TTS model families served to clients (repeatable or comma-separated; or TOWNCRIER_TTS_MODELS env)")
	sttModelDir := fs.String("stt-model-dir", cfg.STTModelDir, "Directory for Whisper STT model packs")
	sttModel := fs.String("stt-model", cfg.STTModel, "Whisper STT model family served to clients (whisper_tiny, whisper_base, whisper_small, whisper_turbo; or TOWNCRIER_STT_MODEL env)")
	useGPU := fs.Bool("gpu", cfg.UseGPU, "Enable GPU execution provider where supported")
	ttsGPU := fs.Bool("tts-gpu", cfg.EffectiveTTSUseGPU(), "Override GPU acceleration for TTS only (defaults to --gpu when unset)")
	threads := fs.Int("threads", cfg.Threads, "CPU inference threads")
	maxClause := fs.Int("max-clause", cfg.MaxClauseWords, "Max clause words per streaming TTS chunk")
	idleUnload := fs.Int("idle-unload", cfg.IdleUnloadMin, "Idle minutes before unloading local model sessions (0 = keep loaded)")
	ollamaURLs := stringSliceFlag{defaultStr: cfg.OllamaURL}
	fs.Var(&ollamaURLs, "ollama-url", "Ollama endpoint URL(s) for translation (repeatable or comma-separated)")
	var llmOllamaURLs stringSliceFlag
	fs.Var(&llmOllamaURLs, "llm-ollama-url", "Optional dedicated Ollama endpoint URL(s) for /v1/llm/chat (repeatable or comma-separated)")
	translateModel := fs.String("translate-model", cfg.TranslateModel, "Ollama translation model served to clients (e.g. translategemma:4b)")
	translatePromptFile := fs.String("translate-prompt-file", cfg.TranslatePromptFile, "Optional path to JSON Ollama translation prompt config (or TOWNCRIER_TRANSLATE_PROMPT_FILE env)")
	whisperURL := fs.String("whisper-url", cfg.WhisperURL, "Optional external whisper.cpp HTTP server URL")
	updateCheckStr := fs.String("update-check-interval", cfg.UpdateCheckInterval, "Interval to check upstream model digests (e.g. 30m)")
	updateIdleStr := fs.String("update-idle", cfg.UpdateIdleDuration, "Zero-client idle duration before applying automatic model updates (e.g. 1h)")
	blendIdleStr := fs.String("blend-idle", cfg.BlendIdleDuration, "Idle duration with 0 client references before evicting a custom blend (e.g. 24h)")
	maxBlendsFlag := fs.Int("max-blends", cfg.MaxCustomBlends, "Maximum active custom voice blends allowed on worker (capped at 100)")
	token := fs.String("token", cfg.Token, "Optional Bearer auth token (or TOWNCRIER_REMOTE_TOKEN env)")
	peerOnly := fs.Bool("peer-only", cfg.PeerOnly, "Respond only to worker peer discovery probes (invisible to desktop clients)")
	var ttsPeerFlags stringSliceFlag
	fs.Var(&ttsPeerFlags, "tts-peer-url", "Peer worker URL(s) to route non-local TTS models to (repeatable or comma-separated; or TOWNCRIER_TTS_PEER_URLS)")
	ttsPeerToken := fs.String("tts-peer-token", cfg.TTSPeerToken, "Bearer token for peer TTS workers (defaults to --token; or TOWNCRIER_TTS_PEER_TOKEN)")
	discoverPeers := fs.Bool("discover-tts-peers", cfg.DiscoverTTSPeers, "Periodically discover peer-only TTS workers on LAN UDP discovery port")
	disableSTT := fs.Bool("disable-stt", cfg.DisableSTT, "Disable Whisper STT subsystem on this worker")
	disableTranslate := fs.Bool("disable-translate", cfg.DisableTranslate, "Disable Ollama translation and LLM chat subsystems on this worker")

	if err := fs.Parse(args); err != nil {
		return cfg, err
	}

	if *configPath != "" {
		loaded, err := worker.LoadConfig(*configPath)
		if err != nil {
			return cfg, fmt.Errorf("load config %s: %w", *configPath, err)
		}
		cfg = loaded
	}

	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "listen":
			cfg.Listen = *listen
		case "discovery-port":
			cfg.DiscoveryPort = *discPort
		case "name":
			cfg.Name = *name
		case "model-dir":
			cfg.ModelDir = *modelDir
		case "tts-models":
			cfg.TTSModels = worker.ParseOllamaURLList(ttsModelFlags.vals...)
		case "stt-model-dir":
			cfg.STTModelDir = *sttModelDir
		case "stt-model":
			cfg.STTModel = *sttModel
		case "gpu":
			cfg.UseGPU = *useGPU
		case "tts-gpu":
			v := *ttsGPU
			cfg.TTSUseGPU = &v
		case "threads":
			cfg.Threads = *threads
		case "max-clause":
			cfg.MaxClauseWords = *maxClause
		case "idle-unload":
			cfg.IdleUnloadMin = *idleUnload
		case "ollama-url":
			if parsed := worker.ParseOllamaURLList(ollamaURLs.vals...); len(parsed) > 0 {
				cfg.OllamaURLs = parsed
				cfg.OllamaURL = parsed[0]
			}
		case "llm-ollama-url":
			cfg.LLMOllamaURLs = worker.ParseOllamaURLList(llmOllamaURLs.vals...)
		case "translate-model":
			cfg.TranslateModel = *translateModel
		case "translate-prompt-file":
			cfg.TranslatePromptFile = *translatePromptFile
		case "whisper-url":
			cfg.WhisperURL = *whisperURL
		case "update-check-interval":
			cfg.UpdateCheckInterval = *updateCheckStr
		case "update-idle":
			cfg.UpdateIdleDuration = *updateIdleStr
		case "blend-idle":
			cfg.BlendIdleDuration = *blendIdleStr
		case "max-blends":
			cfg.MaxCustomBlends = *maxBlendsFlag
		case "token":
			cfg.Token = *token
		case "peer-only":
			cfg.PeerOnly = *peerOnly
		case "tts-peer-url":
			cfg.TTSPeerURLs = worker.ParseOllamaURLList(ttsPeerFlags.vals...)
		case "tts-peer-token":
			cfg.TTSPeerToken = *ttsPeerToken
		case "discover-tts-peers":
			cfg.DiscoverTTSPeers = *discoverPeers
		case "disable-stt":
			cfg.DisableSTT = *disableSTT
		case "disable-translate":
			cfg.DisableTranslate = *disableTranslate
		}
	})

	return cfg, nil
}

func runWorker(cfg worker.Config) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	runner := worker.NewRunner(cfg, AppVersion)
	if err := runner.Start(ctx); err != nil {
		return err
	}

	<-ctx.Done()
	log.Println("[Worker] Shutting down...")
	return runner.Stop()
}

func main() {
	cfg, err := parseWorkerFlags(os.Args[1:])
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		log.Fatalf("[Worker] Argument error: %v", err)
	}

	if err := runWorker(cfg); err != nil {
		log.Fatalf("[Worker] Failed to start worker: %v", err)
	}
}

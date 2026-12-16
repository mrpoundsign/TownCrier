package remote

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/config"
)

const (
	// DefaultPort is the default HTTP port for the TownCrier remote processing worker.
	DefaultPort = 8770
	// DefaultDiscoveryPort is the default UDP port for LAN server discovery.
	DefaultDiscoveryPort = 8771

	// DiscoveryMagic is the UDP probe payload broadcast by clients.
	DiscoveryMagic = "TOWNCRIER_REMOTE_DISCOVER"
	// PeerDiscoveryMagic is the UDP probe payload used by primary workers to find peer-only workers.
	PeerDiscoveryMagic = "TOWNCRIER_PEER_DISCOVER"
	// LegacyDiscoveryMagic is the legacy LAN TTS UDP probe payload still accepted by workers.
	LegacyDiscoveryMagic = "TOWNCRIER_TTS_DISCOVER"

	// DefaultUpdateIdleDuration is the required zero-client idle window before automatic updates apply.
	DefaultUpdateIdleDuration = time.Hour
	// DefaultMaxCustomBlends is the hard ceiling on active or persisted custom voice blends on a server.
	DefaultMaxCustomBlends = config.MaxCustomVoiceBlends
	// DefaultBlendIdleDuration is the default unreferenced idle lifetime before a custom blend is evicted.
	DefaultBlendIdleDuration = 24 * time.Hour

	// Server lifecycle states.
	StateLoading  = "loading"
	StateUpdating = "updating"
	StateReady    = "ready"
	StateError    = "error"
	StateOffline  = "offline"

	// Model kinds tracked in InfoResponse.Models.
	ModelKindTTS       = "tts"
	ModelKindSTT       = "stt"
	ModelKindTranslate = "translate"

	// Per-model lifecycle statuses.
	ModelStatusNotInstalled = "not_installed"
	ModelStatusQueued       = "queued"
	ModelStatusDownloading  = "downloading"
	ModelStatusLoading      = "loading"
	ModelStatusReady        = "ready"
	ModelStatusUpdating     = "updating"
	ModelStatusError        = "error"

	maxPCMFrameSamples = 16 * 1024 * 1024 // 16M samples (~64 MB) safety cap per chunk
)

var (
	// ErrServerOffline indicates the remote worker could not be reached on the network.
	ErrServerOffline = errors.New("remote server is offline")
	// ErrUnauthorized indicates the bearer token was rejected by the remote worker.
	ErrUnauthorized = errors.New("unauthorized: invalid remote auth token")
	// ErrModelNotReady indicates the requested model is currently downloading, loading, or updating.
	ErrModelNotReady = errors.New("requested remote model is not ready")
	// ErrClientClosed indicates operations were attempted on a closed remote client.
	ErrClientClosed = errors.New("remote client is closed")
	// ErrBlendLimitReached indicates the server or client has reached the 100 custom voice blend ceiling.
	ErrBlendLimitReached = errors.New("custom voice blend limit reached")
)

// Capabilities describes which processing subsystems are configured on a remote worker.
type Capabilities struct {
	TTS       bool `json:"tts"`
	STT       bool `json:"stt"`
	Translate bool `json:"translate"`
	LLM       bool `json:"llm,omitempty"`
}

// GPUInfo reports optional GPU name and VRAM telemetry from the remote worker.
type GPUInfo struct {
	Name        string `json:"name,omitempty"`
	VRAMUsedMB  int    `json:"vram_used_mb,omitempty"`
	VRAMTotalMB int    `json:"vram_total_mb,omitempty"`
}

// ModelState describes the live installation, load, and update status of a single model on the worker.
type ModelState struct {
	Kind            string `json:"kind"`
	ID              string `json:"id"`
	DisplayName     string `json:"display_name,omitempty"`
	Status          string `json:"status"`
	ProgressPct     int    `json:"progress_pct,omitempty"`
	Loaded          bool   `json:"loaded"`
	Provider        string `json:"provider,omitempty"`
	UpdateAvailable bool   `json:"update_available,omitempty"`
	UpdateReason    string `json:"update_reason,omitempty"`
	InstalledAt     string `json:"installed_at,omitempty"`
	Error           string `json:"error,omitempty"`
}

// ModelKey returns the canonical map key ("kind:id") for InfoResponse.Models.
func ModelKey(kind, id string) string {
	return strings.ToLower(strings.TrimSpace(kind)) + ":" + strings.ToLower(strings.TrimSpace(id))
}

// InfoResponse describes the remote worker's health, capabilities, GPU telemetry, and per-model state.
type InfoResponse struct {
	State             string                `json:"state"`
	Message           string                `json:"message,omitempty"`
	Version           string                `json:"version,omitempty"`
	Provider          string                `json:"provider,omitempty"`
	Capabilities      Capabilities          `json:"capabilities"`
	GPU               *GPUInfo              `json:"gpu,omitempty"`
	LoadedFamilies    []string              `json:"loaded_families,omitempty"`
	AllowedTTSModels  []string              `json:"allowed_tts_models,omitempty"`
	Voices            []string              `json:"voices,omitempty"`
	NumSpeakers       int                   `json:"num_speakers,omitempty"`
	STTModel          string                `json:"stt_model,omitempty"`
	TranslateModel    string                `json:"translate_model,omitempty"`
	Models            map[string]ModelState `json:"models,omitempty"`
	ActiveClients     int                   `json:"active_clients"`
	IdleSeconds       int64                 `json:"idle_seconds,omitempty"`
	UpdateIdleSeconds int64                 `json:"update_idle_seconds,omitempty"`
	UpdatesPending    bool                  `json:"updates_pending,omitempty"`
	ActiveBlends      int                   `json:"active_blends,omitempty"`
	MaxBlends         int                   `json:"max_blends,omitempty"`
	BlendIdleSeconds  int64                 `json:"blend_idle_seconds,omitempty"`
}

// EnsureModelsRequest lists the models and custom voice blends a connected client wants ready on the server.
type EnsureModelsRequest struct {
	TTSModels []string `json:"tts_models,omitempty"`
	// EnsureSTT requests that the server ensure/load its configured Whisper STT model.
	EnsureSTT bool `json:"ensure_stt,omitempty"`
	// Legacy field ignored by server in favor of its configured STTModel; kept for wire backward-compatibility.
	STTModels []string `json:"stt_models,omitempty"`
	// EnsureTranslate requests that the server ensure/warm its configured translation model.
	EnsureTranslate bool `json:"ensure_translate,omitempty"`
	// Legacy field ignored by server in favor of its configured TranslateModel; kept for wire backward-compatibility.
	TranslateModels []string                  `json:"translate_models,omitempty"`
	CustomBlends    []config.CustomVoiceBlend `json:"custom_blends,omitempty"`
}

// SynthesizeRequest is the JSON payload sent to POST /v1/tts/synthesize (and /v1/synthesize).
type SynthesizeRequest struct {
	Text    string                   `json:"text"`
	VoiceID string                   `json:"voice_id"`
	Speed   float32                  `json:"speed"`
	Stream  bool                     `json:"stream"`
	Blend   *config.CustomVoiceBlend `json:"blend,omitempty"`
}

// STTTranscribeResponse is the JSON payload returned by POST /v1/stt/transcribe.
type STTTranscribeResponse struct {
	Text            string `json:"text"`
	RawText         string `json:"raw_text,omitempty"`
	DetectedLang    string `json:"detected_lang,omitempty"`
	Provider        string `json:"provider,omitempty"`
	AudioDurationMs int64  `json:"audio_duration_ms,omitempty"`
	LatencyMs       int64  `json:"latency_ms,omitempty"`
}

// TranslateRequest is the JSON payload sent to POST /v1/translate.
type TranslateRequest struct {
	Text           string   `json:"text"`
	SourceLang     string   `json:"source_lang,omitempty"`
	TargetLang     string   `json:"target_lang"`
	TargetLangs    []string `json:"target_langs,omitempty"`
	// Legacy field ignored by server in favor of its configured TranslateModel; kept for wire backward-compatibility.
	Model          string   `json:"model,omitempty"`
	ForceTranslate bool     `json:"force_translate,omitempty"`
}

// TranslateResponse is the JSON payload returned by POST /v1/translate.
type TranslateResponse struct {
	TranslatedText string            `json:"translated_text"`
	SourceLang     string            `json:"source_lang,omitempty"`
	Provider       string            `json:"provider,omitempty"`
	Translations   map[string]string `json:"translations,omitempty"`
}

// LLMChatMessage represents one role/content turn in POST /v1/llm/chat.
type LLMChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// LLMChatRequest is the JSON payload sent to POST /v1/llm/chat.
// Model selection is strictly server-owned; clients cannot request or override the chat model.
// Requests default to low priority so real-time TTS, STT, and chat translation always preempt background LLM tasks.
type LLMChatRequest struct {
	Messages     []LLMChatMessage `json:"messages"`
	Temperature  *float64         `json:"temperature,omitempty"`
	NumCtx       int              `json:"num_ctx,omitempty"`
	Think        bool             `json:"think,omitempty"`
	FormatJSON   bool             `json:"format_json,omitempty"`
	FormatSchema json.RawMessage  `json:"format_schema,omitempty"`
	Priority     string           `json:"priority,omitempty"` // "low" (default) or "normal"
}

// LLMChatResponse is the JSON payload returned by POST /v1/llm/chat.
type LLMChatResponse struct {
	Content      string `json:"content"`
	Model        string `json:"model,omitempty"`
	Provider     string `json:"provider,omitempty"`
	PromptTokens int    `json:"prompt_tokens,omitempty"`
	EvalTokens   int    `json:"eval_tokens,omitempty"`
	LatencyMs    int64  `json:"latency_ms,omitempty"`
}

// DiscoveryBeacon is the JSON payload returned by a remote worker in response to UDP discovery.
type DiscoveryBeacon struct {
	Name             string       `json:"name"`
	Port             int          `json:"port"`
	Role             string       `json:"role,omitempty"`
	State            string       `json:"state"`
	Message          string       `json:"message,omitempty"`
	Provider         string       `json:"provider,omitempty"`
	Capabilities     Capabilities `json:"capabilities"`
	GPU              *GPUInfo     `json:"gpu,omitempty"`
	LoadedFamilies   []string     `json:"loaded_families,omitempty"`
	AllowedTTSModels []string     `json:"allowed_tts_models,omitempty"`
	RequiresAuth     bool         `json:"requires_auth"`
	Version          string       `json:"version,omitempty"`
	URL              string       `json:"url,omitempty"`
}

// NormalizeEndpoint normalizes a user-provided host/URL into an http(s) base URL.
func NormalizeEndpoint(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("remote endpoint URL is empty")
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	s = strings.TrimRight(s, "/")
	return s, nil
}

// BlendContentID returns a deterministic, collision-free blend voice ID derived from the blend's
// family, VoiceA, VoiceB, WeightB, and Gender so different clients never collide by blend name on the server.
func BlendContentID(b config.CustomVoiceBlend) string {
	fam := strings.ToLower(strings.TrimSpace(b.Family))
	prefix := "kokoro_blend:"
	if fam == "supertonic" {
		prefix = "supertonic_blend:"
		fam = "supertonic"
	} else {
		fam = "kokoro"
	}
	w := b.WeightB
	if math.IsNaN(float64(w)) || math.IsInf(float64(w), 0) {
		w = 0.5
	}
	if w < 0 {
		w = 0
	} else if w > 1 {
		w = 1
	}
	payload := fmt.Sprintf("%s|%s|%s|%.4f|%s",
		fam,
		strings.ToLower(strings.TrimSpace(b.VoiceA)),
		strings.ToLower(strings.TrimSpace(b.VoiceB)),
		w,
		strings.ToLower(strings.TrimSpace(b.Gender)),
	)
	sum := sha256.Sum256([]byte(payload))
	return prefix + "h_" + hex.EncodeToString(sum[:6])
}

// WritePCMFrame writes a binary float32 little-endian PCM chunk:
// [4B uint32LE sampleRate][4B uint32LE numSamples][float32LE samples...].
func WritePCMFrame(w io.Writer, sampleRate int, samples []float32) error {
	if sampleRate <= 0 {
		return fmt.Errorf("invalid sample rate: %d", sampleRate)
	}
	if len(samples) > maxPCMFrameSamples {
		return fmt.Errorf("pcm frame too large: %d samples", len(samples))
	}
	var hdr [8]byte
	binary.LittleEndian.PutUint32(hdr[0:4], uint32(sampleRate))
	binary.LittleEndian.PutUint32(hdr[4:8], uint32(len(samples)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(samples) == 0 {
		return nil
	}
	buf := make([]byte, len(samples)*4)
	for i, s := range samples {
		binary.LittleEndian.PutUint32(buf[i*4:(i+1)*4], math.Float32bits(s))
	}
	_, err := w.Write(buf)
	return err
}

// ReadPCMFrame reads a single binary float32 little-endian PCM chunk.
// Returns io.EOF when the stream ends cleanly at a frame boundary.
func ReadPCMFrame(r io.Reader) ([]float32, int, error) {
	var hdr [8]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, 0, err
	}
	sampleRate := int(binary.LittleEndian.Uint32(hdr[0:4]))
	numSamples := int(binary.LittleEndian.Uint32(hdr[4:8]))
	if sampleRate <= 0 {
		return nil, 0, fmt.Errorf("invalid pcm frame sample rate: %d", sampleRate)
	}
	if numSamples < 0 || numSamples > maxPCMFrameSamples {
		return nil, 0, fmt.Errorf("invalid pcm frame sample count: %d", numSamples)
	}
	if numSamples == 0 {
		return nil, sampleRate, nil
	}
	buf := make([]byte, numSamples*4)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, 0, err
	}
	samples := make([]float32, numSamples)
	for i := range numSamples {
		samples[i] = math.Float32frombits(binary.LittleEndian.Uint32(buf[i*4 : (i+1)*4]))
	}
	return samples, sampleRate, nil
}

// EncodePCM16LE converts normalized [-1.0, 1.0] float32 samples into little-endian signed 16-bit PCM bytes.
func EncodePCM16LE(samples []float32) []byte {
	out := make([]byte, len(samples)*2)
	for i, s := range samples {
		clamped := s
		if clamped > 1.0 {
			clamped = 1.0
		} else if clamped < -1.0 {
			clamped = -1.0
		}
		v := int16(math.Round(float64(clamped) * 32767.0))
		binary.LittleEndian.PutUint16(out[i*2:(i+1)*2], uint16(v))
	}
	return out
}

// DrainAndCloseBody discards up to 64 KiB of unread response body bytes before closing
// so Go's net/http transport can reliably reuse Keep-Alive TCP connections (e.g. after
// json.NewDecoder leaves a trailing newline).
func DrainAndCloseBody(body io.ReadCloser) {
	if body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(body, 64<<10))
	_ = body.Close()
}

// DecodePCM16LE converts little-endian signed 16-bit PCM bytes back into normalized float32 samples.
func DecodePCM16LE(data []byte) ([]float32, error) {
	if len(data)%2 != 0 {
		return nil, fmt.Errorf("invalid pcm16 byte length: %d", len(data))
	}
	n := len(data) / 2
	out := make([]float32, n)
	for i := range n {
		v := int16(binary.LittleEndian.Uint16(data[i*2 : (i+1)*2]))
		out[i] = float32(v) / 32767.0
	}
	return out, nil
}

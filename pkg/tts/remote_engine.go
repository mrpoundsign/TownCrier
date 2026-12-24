package tts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
)

const (
	defaultRemoteTTSWaitTimeout  = 5 * time.Minute
	defaultRemoteTTSSynthTimeout = 60 * time.Second
)

// CollectRequiredTTSModels inspects enabled TTS models, custom blends, global rules,
// platform overrides, event voices, and viewer overrides so a remote worker installs every
// model family needed by an existing TownCrier client configuration.
func CollectRequiredTTSModels(cfg *config.Config) []string {
	if cfg == nil {
		return []string{ModelKokoro}
	}
	var out []string
	seen := make(map[string]struct{})
	addFam := func(raw string) {
		fam := strings.ToLower(strings.TrimSpace(raw))
		if fam == "" {
			return
		}
		if fam == ModelKokoroIntl {
			fam = ModelKokoro
		}
		if _, ok := ModelSpecByID(fam); !ok {
			return
		}
		if _, ok := seen[fam]; ok {
			return
		}
		seen[fam] = struct{}{}
		out = append(out, fam)
	}
	addVoice := func(voiceID string) {
		v := strings.TrimSpace(voiceID)
		if v == "" {
			return
		}
		addFam(VoiceFamily(v))
	}

	for _, fam := range cfg.TTS.EffectiveEnabledModels() {
		addFam(fam)
	}
	for _, b := range cfg.TTS.CustomBlends {
		addFam(b.Family)
	}
	addVoice(cfg.GlobalChatRules.DefaultVoice)
	for _, p := range cfg.Platforms {
		addVoice(p.Overrides.DefaultVoice)
		for _, notif := range p.Notifications {
			addVoice(notif.Voice)
		}
	}
	for _, vw := range cfg.Viewers {
		addVoice(vw.Voice)
	}

	if len(out) == 0 {
		return []string{ModelKokoro}
	}
	return out
}

// RemoteEngine implements StreamingEngine by delegating speech synthesis to a *remote.Client.
// If a requested model is still downloading, loading, or updating on the server, RemoteEngine
// waits cleanly for it to reach ready rather than dropping the request.
type RemoteEngine struct {
	client *remote.Client

	mu            sync.RWMutex
	desiredModels []string
	closed        bool
}

// NewRemoteEngine wraps an existing *remote.Client as a StreamingEngine.
func NewRemoteEngine(client *remote.Client, desiredModels []string) (*RemoteEngine, error) {
	if client == nil {
		return nil, errors.New("remote client cannot be nil")
	}
	normModels := normalizeDesiredTTSModels(desiredModels)
	return &RemoteEngine{
		client:        client,
		desiredModels: normModels,
	}, nil
}

func normalizeDesiredTTSModels(models []string) []string {
	out := make([]string, 0, len(models))
	seen := make(map[string]struct{}, len(models))
	for _, m := range models {
		fam := strings.ToLower(strings.TrimSpace(m))
		if fam == ModelKokoroIntl {
			fam = ModelKokoro
		}
		if fam == "" {
			continue
		}
		if _, ok := seen[fam]; ok {
			continue
		}
		seen[fam] = struct{}{}
		out = append(out, fam)
	}
	return out
}

// Client returns the underlying *remote.Client.
func (e *RemoteEngine) Client() *remote.Client {
	return e.client
}

// SetDesiredModels updates the list of TTS model families advertised/synced by this engine.
func (e *RemoteEngine) SetDesiredModels(models []string) {
	norm := normalizeDesiredTTSModels(models)
	e.mu.Lock()
	e.desiredModels = norm
	e.mu.Unlock()
}

// DesiredModels returns a copy of the configured TTS model families for this engine.
func (e *RemoteEngine) DesiredModels() []string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return slices.Clone(e.desiredModels)
}

// Provider returns a concise UI status string describing the remote TTS connection.
func (e *RemoteEngine) Provider() string {
	host := strings.TrimPrefix(strings.TrimPrefix(e.client.Endpoint(), "http://"), "https://")
	conn, info, _ := e.client.Status()
	if !conn {
		return fmt.Sprintf("Remote (%s — Offline)", host)
	}
	if info.State != remote.StateReady {
		return fmt.Sprintf("Remote (%s — %s)", host, info.State)
	}
	if info.Provider != "" {
		return fmt.Sprintf("Remote (%s — %s)", host, info.Provider)
	}
	return fmt.Sprintf("Remote (%s)", host)
}

// LoadedFamilies returns the TTS model families loaded on the remote server, or desired models if still connecting.
func (e *RemoteEngine) LoadedFamilies() []string {
	info := e.client.Info()
	if len(info.LoadedFamilies) > 0 {
		return slices.Clone(info.LoadedFamilies)
	}
	return e.DesiredModels()
}

// Voices returns the union of remote server voices, desired family catalog voices, and active custom blends
// so existing client voice mappings stay intact across reconnects and initial downloads.
func (e *RemoteEngine) Voices() []string {
	seen := make(map[string]struct{})
	var out []string
	add := func(id string) {
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}

	info := e.client.Info()
	for _, v := range info.Voices {
		add(v)
	}
	for _, fam := range e.DesiredModels() {
		if spec, ok := ModelSpecByID(fam); ok {
			for _, v := range spec.Voices {
				add(v.ID)
			}
		}
		if fam == ModelKokoro && (info.NumSpeakers == 0 || info.NumSpeakers >= 53) {
			if intlSpec, ok := ModelSpecByID(ModelKokoroIntl); ok {
				for _, v := range intlSpec.Voices {
					add(v.ID)
				}
			}
		}
	}
	for _, b := range CustomVoiceBlends() {
		add(b.ID)
	}
	if len(out) == 0 {
		for _, v := range KokoroVoiceCatalog {
			add(v.ID)
		}
	}
	return out
}

// NumSpeakers returns the remote server's speaker count (defaulting to Kokoro's 54 if not yet connected).
func (e *RemoteEngine) NumSpeakers() int {
	if n := e.client.Info().NumSpeakers; n > 0 {
		return n
	}
	return 54
}

// SyncCustomBlends updates the global blend registry and pushes updated blends to the remote server
// while preserving the server's currently desired STT and Translate models.
func (e *RemoteEngine) SyncCustomBlends(blends []config.CustomVoiceBlend) error {
	SetCustomVoiceBlends(blends)
	return e.PushCustomBlends(CustomVoiceBlends())
}

// PushCustomBlends sends the given custom voice blends to the remote server without
// modifying the local global blend registry (used by hybrid FailoverEngine).
func (e *RemoteEngine) PushCustomBlends(blends []config.CustomVoiceBlend) error {
	if !e.client.Connected() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	desired := e.client.DesiredModels()
	_, err := e.client.EnsureModels(ctx, remote.EnsureModelsRequest{
		TTSModels:       e.DesiredModels(),
		EnsureSTT:       desired.EnsureSTT,
		STTModels:       desired.STTModels,
		EnsureTranslate: desired.EnsureTranslate,
		TranslateModels: desired.TranslateModels,
		CustomBlends:    config.NormalizeCustomVoiceBlends(blends),
	})
	return err
}

// SynthesizeBlendPreview synthesizes a transient unsaved custom blend preview on the remote worker
// without persisting it into EnsureModels so it idles out after BlendIdleDuration of no references.
func (e *RemoteEngine) SynthesizeBlendPreview(draft config.CustomVoiceBlend, text string, speed float32) ([]float32, int, error) {
	e.mu.RLock()
	closed := e.closed
	e.mu.RUnlock()
	if closed {
		return nil, 0, ErrEngineClosed
	}

	cp := draft
	fam := CanonicalBlendFamily(cp.Family)
	if fam == "" {
		fam = ModelKokoro
		cp.Family = fam
	}
	reqPayload := remote.SynthesizeRequest{
		Text:    text,
		VoiceID: remote.BlendContentID(cp),
		Speed:   speed,
		Stream:  false,
		Blend:   &cp,
	}

	ctx, cancel := context.WithTimeout(context.Background(), defaultRemoteTTSSynthTimeout+defaultRemoteTTSWaitTimeout)
	defer cancel()
	resp, err := e.openSynthesize(ctx, reqPayload, fam)
	if err != nil {
		return nil, 0, err
	}
	defer remote.DrainAndCloseBody(resp.Body)

	samples, sr, err := remote.ReadPCMFrame(resp.Body)
	if err != nil {
		return nil, 0, fmt.Errorf("failed reading remote blend preview audio: %w", err)
	}
	return samples, sr, nil
}

func (e *RemoteEngine) buildRequest(text, voiceID string, speed float32, stream bool) (remote.SynthesizeRequest, string) {
	req := remote.SynthesizeRequest{
		Text:    text,
		VoiceID: voiceID,
		Speed:   speed,
		Stream:  stream,
	}
	fam := VoiceFamily(voiceID)
	if fam == ModelKokoroIntl {
		fam = ModelKokoro
	}
	if IsCustomBlendVoiceID(voiceID) {
		if b, ok := CustomVoiceBlendByID(voiceID); ok {
			cp := b
			req.Blend = &cp
			req.VoiceID = remote.BlendContentID(cp)
			fam = CanonicalBlendFamily(cp.Family)
		}
	}
	return req, fam
}

func (e *RemoteEngine) openSynthesize(ctx context.Context, reqPayload remote.SynthesizeRequest, family string) (*http.Response, error) {
	bodyBytes, err := json.Marshal(reqPayload)
	if err != nil {
		return nil, err
	}

	for attempt := range 2 {
		resp, doErr := e.client.DoStreamRequest(
			ctx,
			http.MethodPost,
			"/v1/tts/synthesize",
			bytes.NewReader(bodyBytes),
			"application/json",
			nil,
		)
		if doErr != nil {
			return nil, doErr
		}

		if resp.StatusCode == http.StatusServiceUnavailable {
			var info remote.InfoResponse
			_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&info)
			remote.DrainAndCloseBody(resp.Body)
			if info.State != "" {
				e.client.UpdateInfoFromResponse(info)
			}

			if attempt == 0 {
				if waitErr := e.client.WaitForModel(ctx, remote.ModelKindTTS, family); waitErr != nil {
					return nil, waitErr
				}
				continue
			}
			return nil, fmt.Errorf("%w: tts model %q not ready (%s)", remote.ErrModelNotReady, family, info.Message)
		}

		if resp.StatusCode != http.StatusOK {
			errMsg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			remote.DrainAndCloseBody(resp.Body)
			return nil, fmt.Errorf("remote TTS HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errMsg)))
		}

		return resp, nil
	}

	return nil, errors.New("remote TTS synthesis failed after waiting for model")
}

// Synthesize generates speech via POST /v1/tts/synthesize (non-streaming).
func (e *RemoteEngine) Synthesize(text string, voiceID string, speed float32) ([]float32, int, error) {
	e.mu.RLock()
	closed := e.closed
	e.mu.RUnlock()
	if closed {
		return nil, 0, ErrEngineClosed
	}

	ctx, cancel := context.WithTimeout(context.Background(), defaultRemoteTTSSynthTimeout+defaultRemoteTTSWaitTimeout)
	defer cancel()

	reqPayload, fam := e.buildRequest(text, voiceID, speed, false)
	resp, err := e.openSynthesize(ctx, reqPayload, fam)
	if err != nil {
		return nil, 0, err
	}
	defer remote.DrainAndCloseBody(resp.Body)

	samples, sr, err := remote.ReadPCMFrame(resp.Body)
	if err != nil {
		return nil, 0, fmt.Errorf("failed reading remote audio: %w", err)
	}
	return samples, sr, nil
}

// SynthesizeStream streams clause-by-clause binary PCM frames from POST /v1/tts/synthesize.
func (e *RemoteEngine) SynthesizeStream(text string, voiceID string, speed float32, onChunk StreamCallback) error {
	e.mu.RLock()
	closed := e.closed
	e.mu.RUnlock()
	if closed {
		return ErrEngineClosed
	}

	ctx, cancel := context.WithTimeout(context.Background(), defaultRemoteTTSSynthTimeout+defaultRemoteTTSWaitTimeout)
	defer cancel()

	reqPayload, fam := e.buildRequest(text, voiceID, speed, true)
	resp, err := e.openSynthesize(ctx, reqPayload, fam)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	for {
		samples, sr, readErr := remote.ReadPCMFrame(resp.Body)
		if errors.Is(readErr, io.EOF) {
			return nil
		}
		if readErr != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("failed reading remote audio stream: %w", readErr)
		}
		if len(samples) == 0 {
			continue
		}
		if onChunk != nil && !onChunk(samples, sr) {
			cancel()
			return nil
		}
	}
}

// Close detaches the RemoteEngine without closing the shared *remote.Client (which is owned by Session/main).
func (e *RemoteEngine) Close() error {
	e.mu.Lock()
	e.closed = true
	e.mu.Unlock()
	return nil
}

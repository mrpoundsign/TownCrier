package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/remote"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)
// RemoteAuthToken returns the stored remote processing Bearer token from OS Keyring,
// falling back to Config.Remote.AuthToken if not stored in the keyring.
func (s *Session) RemoteAuthToken() string {
	s.mu.RLock()
	sec := s.secrets
	var fallback string
	if s.cfg != nil {
		fallback = strings.TrimSpace(s.cfg.Remote.AuthToken)
	}
	s.mu.RUnlock()

	if sec != nil {
		if val, err := sec.Get(remoteAuthTokenSecretKey); err == nil && strings.TrimSpace(val) != "" {
			return strings.TrimSpace(val)
		}
	}
	return fallback
}

// SetRemoteAuthToken persists the remote processing Bearer token in the OS Keyring (or deletes it when empty).
func (s *Session) SetRemoteAuthToken(token string) error {
	trimmed := strings.TrimSpace(token)
	s.mu.RLock()
	sec := s.secrets
	s.mu.RUnlock()

	if sec != nil {
		if trimmed == "" {
			_ = sec.Delete(remoteAuthTokenSecretKey)
		} else if err := sec.Set(remoteAuthTokenSecretKey, trimmed); err != nil {
			return err
		}
	}
	return nil
}

// SetRemoteClient attaches (or replaces/clears) the active *remote.Client for this session,
// closing the previous client if replaced.
func (s *Session) SetRemoteClient(cli *remote.Client) {
	s.remoteMu.Lock()
	prevCli := s.remoteClient
	prevUnsub := s.remoteUnsub
	s.remoteClient = cli
	s.remoteUnsub = nil
	if cli != nil {
		s.remoteUnsub = cli.SubscribeStatus(func(connected bool, info remote.InfoResponse, lastErr string) {
			if connected && s.translator != nil {
				s.translator.ResetProviderBackoff(translate.ProviderRemote)
			}
			s.notifyRemoteStatus(connected, info, lastErr)
		})
	}
	s.remoteMu.Unlock()

	if prevUnsub != nil {
		prevUnsub()
	}
	if prevCli != nil && prevCli != cli {
		_ = prevCli.Close()
	}
	if cli != nil {
		conn, info, lastErr := cli.Status()
		s.notifyRemoteStatus(conn, info, lastErr)
	}
}

// RemoteClient returns the active *remote.Client attached to this session, if any.
func (s *Session) RemoteClient() *remote.Client {
	s.remoteMu.RLock()
	defer s.remoteMu.RUnlock()
	return s.remoteClient
}

// AddOnRemoteStatus subscribes to remote server connectivity and model-state updates.
func (s *Session) AddOnRemoteStatus(fn func(connected bool, info remote.InfoResponse, lastErr string)) func() {
	if fn == nil {
		return func() {}
	}
	id := s.remoteSubSeq.Add(1)
	s.remoteMu.Lock()
	if s.onRemoteStatus == nil {
		s.onRemoteStatus = make(map[uint64]func(connected bool, info remote.InfoResponse, lastErr string))
	}
	s.onRemoteStatus[id] = fn
	s.remoteMu.Unlock()

	return func() {
		s.remoteMu.Lock()
		delete(s.onRemoteStatus, id)
		s.remoteMu.Unlock()
	}
}

func (s *Session) notifyRemoteStatus(connected bool, info remote.InfoResponse, lastErr string) {
	s.remoteMu.RLock()
	subs := make([]func(bool, remote.InfoResponse, string), 0, len(s.onRemoteStatus))
	for _, fn := range s.onRemoteStatus {
		subs = append(subs, fn)
	}
	s.remoteMu.RUnlock()
	for _, fn := range subs {
		fn(connected, info, lastErr)
	}
}

// BuildEnsureRemoteModelsRequest constructs the full list of TTS, STT, Translate models, and
// custom voice blends required by cfg so the remote server installs and keeps them ready.
func (s *Session) BuildEnsureRemoteModelsRequest(cfg *config.Config) remote.EnsureModelsRequest {
	if cfg == nil {
		return remote.EnsureModelsRequest{}
	}
	var req remote.EnsureModelsRequest
	if cfg.EffectiveRemoteTTSEnabled() {
		allRequired := tts.CollectRequiredTTSModels(cfg)
		remoteModels := cfg.EffectiveRemoteTTSModels(allRequired)
		req.TTSModels = remoteModels
		if len(remoteModels) > 0 {
			for _, b := range cfg.TTS.CustomBlends {
				fam := tts.CanonicalBlendFamily(b.Family)
				if slices.Contains(remoteModels, fam) {
					req.CustomBlends = append(req.CustomBlends, b)
				}
			}
		}
	}
	if cfg.EffectiveRemoteSTTEnabled() {
		fam := stt.NormalizeModelFamily(cfg.VoiceSubtitles.ModelFamily)
		if fam != "" {
			req.STTModels = []string{fam}
		}
	}
	if cfg.EffectiveRemoteTranslateEnabled() {
		req.EnsureTranslate = true
	}
	return req
}

// EnsureRemoteModels pushes the client's currently required models & custom blends to the remote worker.
func (s *Session) EnsureRemoteModels(ctx context.Context) (remote.InfoResponse, error) {
	cli := s.RemoteClient()
	if cli == nil {
		return remote.InfoResponse{}, errors.New("remote client is not configured")
	}
	req := s.BuildEnsureRemoteModelsRequest(s.Config())
	return cli.EnsureModels(ctx, req)
}

// SyncRemoteState propagates updated fallback flags and desired models to active remote engines.
func (s *Session) SyncRemoteState(cfg *config.Config) {
	if cfg == nil {
		return
	}
	if eng := s.Engine(); eng != nil {
		if fe, ok := eng.(*tts.FailoverEngine); ok {
			fe.SetFallbackToLocal(cfg.Remote.FallbackToLocal)
			remoteModels := cfg.EffectiveRemoteTTSModels(tts.CollectRequiredTTSModels(cfg))
			fe.SetRemoteFamilies(remoteModels)
			fe.RemoteEngine().SetDesiredModels(remoteModels)
		}
	}
	s.sttMu.Lock()
	sttEng := s.sttEngine
	s.sttMu.Unlock()
	if fe, ok := sttEng.(*stt.FailoverEngine); ok {
		fe.SetFallbackToLocal(cfg.Remote.FallbackToLocal)
	}
	if cli := s.RemoteClient(); cli != nil && cfg.EffectiveRemoteEnabled() && !testing.Testing() {
		go func(r remote.EnsureModelsRequest) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, _ = cli.EnsureModels(ctx, r)
		}(s.BuildEnsureRemoteModelsRequest(cfg))
	}
}

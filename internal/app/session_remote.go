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
			if connected {
				if s.translator != nil {
					s.translator.ResetProviderBackoff(translate.ProviderRemote)
				}
				s.syncRemoteTTSDesiredModels(cli)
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
		if conn {
			s.syncRemoteTTSDesiredModels(cli)
		}
		s.notifyRemoteStatus(conn, info, lastErr)
	}
}

func (s *Session) syncRemoteTTSDesiredModels(cli *remote.Client) {
	if s == nil || cli == nil {
		return
	}
	eng := s.Engine()
	if fe, ok := eng.(*tts.FailoverEngine); ok && fe.RemoteEngine() != nil {
		fe.RemoteEngine().SetDesiredModels(ResolveRemoteTTSModelsForClient(s.ConfigSnapshot(), cli))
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

// ResolveRemoteTTSModelsForClient returns the canonical TTS model families served by cli
// (or all known families while connecting so custom blends and voice choices sync cleanly).
func ResolveRemoteTTSModelsForClient(cfg *config.Config, cli *remote.Client) []string {
	if cfg == nil || !cfg.EffectiveRemoteTTSEnabled() {
		return nil
	}
	if cli != nil {
		conn, info, _ := cli.Status()
		if conn {
			if !info.Capabilities.TTS {
				return nil
			}
			if len(info.AllowedTTSModels) > 0 {
				return config.NormalizeRemoteTTSModels(info.AllowedTTSModels)
			}
			var raw []string
			for _, m := range info.Models {
				if m.Kind == remote.ModelKindTTS && strings.TrimSpace(m.ID) != "" {
					raw = append(raw, m.ID)
				}
			}
			raw = append(raw, info.LoadedFamilies...)
			if norm := config.NormalizeRemoteTTSModels(raw); len(norm) > 0 {
				return norm
			}
		}
	}
	return slices.Clone(config.AllRemoteTTSModels)
}

// ResolveRemoteTTSModels returns the canonical TTS model families served by the remote worker
// (or all known families while connecting so custom blends and voice choices sync cleanly).
func (s *Session) ResolveRemoteTTSModels(cfg *config.Config) []string {
	if s == nil {
		return ResolveRemoteTTSModelsForClient(cfg, nil)
	}
	return ResolveRemoteTTSModelsForClient(cfg, s.RemoteClient())
}

// BuildEnsureRemoteModelsRequest constructs custom voice blends and capability ensure flags
// required by cfg so the remote server keeps its own models and client blends ready.
func (s *Session) BuildEnsureRemoteModelsRequest(cfg *config.Config) remote.EnsureModelsRequest {
	if cfg == nil {
		return remote.EnsureModelsRequest{}
	}
	var req remote.EnsureModelsRequest
	if cfg.EffectiveRemoteTTSEnabled() {
		remoteModels := s.ResolveRemoteTTSModels(cfg)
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
		req.EnsureSTT = true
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
	req := s.BuildEnsureRemoteModelsRequest(s.ConfigSnapshot())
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
			fe.SetRemoteFamilies(nil)
			fe.RemoteEngine().SetDesiredModels(s.ResolveRemoteTTSModels(cfg))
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

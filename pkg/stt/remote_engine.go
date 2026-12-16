package stt

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/remote"
)

const (
	defaultRemoteSTTWaitTimeout   = 5 * time.Minute
	defaultRemoteSTTDecodeTimeout = 45 * time.Second
)

// RemoteEngine implements stt.Engine by sending Silero-VAD-segmented PCM16 audio
// to a *remote.Client (/v1/stt/transcribe).
type RemoteEngine struct {
	client *remote.Client
	family string

	mu     sync.RWMutex
	closed atomic.Bool
}

// NewRemoteEngine creates a remote STT Engine targeting the specified Whisper model family.
func NewRemoteEngine(client *remote.Client, family string) (*RemoteEngine, error) {
	if client == nil {
		return nil, errors.New("remote client cannot be nil")
	}
	return &RemoteEngine{
		client: client,
		family: NormalizeModelFamily(family),
	}, nil
}

// Client returns the underlying *remote.Client.
func (e *RemoteEngine) Client() *remote.Client {
	return e.client
}

// ModelFamily returns the normalized Whisper model family requested on the remote worker.
func (e *RemoteEngine) ModelFamily() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.family
}

// effectiveFamily returns the server-configured Whisper model family when reported,
// falling back to the client's locally configured model family for older servers.
func (e *RemoteEngine) effectiveFamily(info remote.InfoResponse) string {
	if srvModel := strings.TrimSpace(info.STTModel); srvModel != "" {
		return NormalizeModelFamily(srvModel)
	}
	return e.ModelFamily()
}

// Provider returns a UI-friendly description of the remote STT connection.
func (e *RemoteEngine) Provider() string {
	host := strings.TrimPrefix(strings.TrimPrefix(e.client.Endpoint(), "http://"), "https://")
	conn, info, _ := e.client.Status()
	if !conn {
		return fmt.Sprintf("Remote (%s — Offline)", host)
	}
	targetFam := e.effectiveFamily(info)
	if st, ok := info.Models[remote.ModelKey(remote.ModelKindSTT, targetFam)]; ok {
		if st.Status != remote.ModelStatusReady {
			return fmt.Sprintf("Remote (%s — %s %d%%)", host, st.Status, st.ProgressPct)
		}
		if st.Provider != "" {
			return fmt.Sprintf("Remote (%s — %s)", host, st.Provider)
		}
	}
	return fmt.Sprintf("Remote (%s)", host)
}

// SetIdleTimeout is a no-op for remote STT engines (model residency is managed by the server).
func (e *RemoteEngine) SetIdleTimeout(_ time.Duration) {}

// Transcribe sends PCM16LE audio to POST /v1/stt/transcribe and waits if the server is
// actively downloading/loading the requested Whisper model.
func (e *RemoteEngine) Transcribe(samples []float32, sampleRate int, spokenLangs []string) (Transcript, error) {
	return e.TranscribeWithOptions(samples, sampleRate, spokenLangs, TranscribeOptions{})
}

// TranscribeWithOptions sends PCM16LE audio along with an optional stateless initial_prompt
// to POST /v1/stt/transcribe.
func (e *RemoteEngine) TranscribeWithOptions(samples []float32, sampleRate int, spokenLangs []string, opts TranscribeOptions) (Transcript, error) {
	if e.closed.Load() {
		return Transcript{}, ErrEngineClosed
	}
	if len(samples) == 0 {
		return Transcript{}, nil
	}
	if sampleRate <= 0 {
		sampleRate = DefaultSampleRate
	}

	fam := e.ModelFamily()
	pcmBytes := remote.EncodePCM16LE(samples)
	headers := map[string]string{
		"X-TownCrier-STT-Model":    fam,
		"X-TownCrier-Sample-Rate":  strconv.Itoa(sampleRate),
		"X-TownCrier-Audio-Format": "pcm16le",
	}
	if len(spokenLangs) > 0 {
		headers["X-TownCrier-Spoken-Langs"] = strings.Join(spokenLangs, ",")
	}
	if prompt := SanitizePrompt(opts.Prompt); prompt != "" {
		headers["X-TownCrier-STT-Prompt-B64"] = base64.StdEncoding.EncodeToString([]byte(prompt))
	}

	ctx, cancel := context.WithTimeout(context.Background(), defaultRemoteSTTDecodeTimeout+defaultRemoteSTTWaitTimeout)
	defer cancel()

	for attempt := range 2 {
		resp, doErr := e.client.DoStreamRequest(
			ctx,
			http.MethodPost,
			"/v1/stt/transcribe",
			bytes.NewReader(pcmBytes),
			"application/octet-stream",
			headers,
		)
		if doErr != nil {
			return Transcript{}, doErr
		}

		if resp.StatusCode == http.StatusServiceUnavailable {
			var info remote.InfoResponse
			_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&info)
			remote.DrainAndCloseBody(resp.Body)
			if info.State != "" {
				e.client.UpdateInfoFromResponse(info)
			}
			targetFam := e.effectiveFamily(info)
			if attempt == 0 {
				if waitErr := e.client.WaitForModel(ctx, remote.ModelKindSTT, targetFam); waitErr != nil {
					return Transcript{}, waitErr
				}
				continue
			}
			return Transcript{}, fmt.Errorf("%w: stt model %q not ready", remote.ErrModelNotReady, targetFam)
		}

		if resp.StatusCode != http.StatusOK {
			errMsg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			remote.DrainAndCloseBody(resp.Body)
			return Transcript{}, fmt.Errorf("remote STT HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errMsg)))
		}

		var out remote.STTTranscribeResponse
		decErr := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&out)
		remote.DrainAndCloseBody(resp.Body)
		if decErr != nil {
			return Transcript{}, fmt.Errorf("decode remote STT response: %w", decErr)
		}

		audioDur := time.Duration(out.AudioDurationMs) * time.Millisecond
		if audioDur <= 0 {
			audioDur = time.Duration(len(samples)) * time.Second / time.Duration(sampleRate)
		}
		return Transcript{
			Text:          out.Text,
			RawText:       out.RawText,
			DetectedLang:  NormalizeSpokenLang(out.DetectedLang),
			AudioDuration: audioDur,
			Latency:       time.Duration(out.LatencyMs) * time.Millisecond,
		}, nil
	}

	return Transcript{}, ErrTranscribeFailed
}

// Close detaches the RemoteEngine without closing the shared *remote.Client.
func (e *RemoteEngine) Close() error {
	e.closed.Store(true)
	return nil
}

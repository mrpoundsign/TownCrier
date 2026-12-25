package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
	"github.com/mrpoundsign/TownCrier/pkg/translate"
)

type mockSTTEngine struct {
	text string
	lang string
}

func (m *mockSTTEngine) Transcribe(samples []float32, _ int, _ []string) (stt.Transcript, error) {
	if len(samples) == 0 {
		return stt.Transcript{}, nil
	}
	return stt.Transcript{
		Text:         m.text,
		RawText:      m.text,
		DetectedLang: m.lang,
	}, nil
}

func (m *mockSTTEngine) ModelFamily() string               { return stt.ModelWhisperTurbo }
func (m *mockSTTEngine) Provider() string                  { return "cpu" }
func (m *mockSTTEngine) SetIdleTimeout(_ time.Duration)    {}
func (m *mockSTTEngine) Close() error                      { return nil }

type mockSTTSegmenter struct {
	cfg        stt.SegmenterConfig
	resetCount atomic.Int32
}

func (m *mockSTTSegmenter) FeedSamples(samples []float32) {
	if m.cfg.OnSpeechState != nil {
		m.cfg.OnSpeechState(true)
	}
	if m.cfg.OnSegment != nil {
		m.cfg.OnSegment(samples)
	}
	if m.cfg.OnSpeechState != nil {
		m.cfg.OnSpeechState(false)
	}
}

func (m *mockSTTSegmenter) Flush()         {}
func (m *mockSTTSegmenter) Reset()         { m.resetCount.Add(1) }
func (m *mockSTTSegmenter) IsSpeech() bool { return false }
func (m *mockSTTSegmenter) Close() error   { return nil }

func TestSessionVoiceSubtitlesPipelineAndPanicClear(t *testing.T) {
	mtServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lp := r.URL.Query().Get("langpair")
		var out string
		switch lp {
		case "tl|ja":
			out = "皆さん、こんばんは！"
		case "tl|en":
			out = "Good evening everyone!"
		default:
			out = "tx:" + lp
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"responseData":{"translatedText":"` + out + `","match":1.0},"responseStatus":200}`))
	}))
	defer mtServer.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate ephemeral port: %v", err)
	}
	freePort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false     // Verify Voice Subtitles & Mic Capture work even when Chat TTS is completely disabled!
	cfg.Logging.Enabled = false // Verify OBS server runs with only SubtitlesOverlayEnabled
	cfg.WebSocket.Port = freePort
	cfg.WebSocket.SubtitlesOverlayEnabled = true
	cfg.VoiceSubtitles.Enabled = true
	cfg.VoiceSubtitles.SpokenLanguages = []string{"en", "tl"}
	cfg.VoiceSubtitles.TargetLanguages = []string{"tl", "ja", "en"}

	memStore := config.NewMemoryStore(cfg)
	sess := NewSession(cfg, secrets.NewMemoryStore(), memStore)
	defer func() { _ = sess.Close() }()

	sess.SetSTTModelDir(t.TempDir())
	sess.Translator().SetHTTPClient(mtServer.Client())
	sess.Translator().SetCloudEndpoints(mtServer.URL, mtServer.URL, mtServer.URL)

	var activeSeg *mockSTTSegmenter
	var segMu sync.Mutex
	sess.SetSTTFactories(
		func(_, _ string, _ int, _ bool) (stt.Engine, error) {
			return &mockSTTEngine{
				text: "Magandang gabi po sa inyong lahat!",
				lang: "tl",
			}, nil
		},
		func(segCfg stt.SegmenterConfig) (stt.Segmenter, error) {
			segMu.Lock()
			activeSeg = &mockSTTSegmenter{cfg: segCfg}
			s := activeSeg
			segMu.Unlock()
			return s, nil
		},
	)

	subCh := make(chan ws.SubtitleEvent, 8)
	sess.SetOnVoiceSubtitle(func(ev ws.SubtitleEvent) {
		subCh <- ev
	})

	if err := sess.Start(); err != nil {
		t.Fatalf("Session.Start() failed: %v", err)
	}

	if !sess.MicMonitor().IsRunning() {
		t.Fatal("expected CaptureMonitor to start when VoiceSubtitles.Enabled=true even though TTS.Enabled=false")
	}

	// Simulate captured 16 kHz audio buffer arriving on CaptureMonitor
	sess.MicMonitor().ProcessSamples([]float32{0.25, -0.35, 0.45, -0.20}, time.Now())

	var gotSub ws.SubtitleEvent
	select {
	case gotSub = <-subCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for multi-language voice subtitle event")
	}

	if gotSub.Kind != "subtitle" || len(gotSub.Lines) != 3 {
		t.Fatalf("unexpected subtitle event: %+v", gotSub)
	}
	if gotSub.Lines[0].Lang != "tl" || gotSub.Lines[0].Label != "FIL" || !gotSub.Lines[0].IsOriginal {
		t.Errorf("unexpected line[0] (FIL): %+v", gotSub.Lines[0])
	}
	if gotSub.Lines[1].Lang != "ja" || gotSub.Lines[1].Text != "皆さん、こんばんは！" {
		t.Errorf("unexpected line[1] (JA): %+v", gotSub.Lines[1])
	}
	if gotSub.Lines[2].Lang != "en" || gotSub.Lines[2].Text != "Good evening everyone!" {
		t.Errorf("unexpected line[2] (EN): %+v", gotSub.Lines[2])
	}

	snap := sess.SnapshotOverlaySubtitles()
	if snap.Latest == nil || len(snap.Latest.Lines) != 3 {
		t.Fatalf("expected SnapshotOverlaySubtitles().Latest to hold 3 lines, got %+v", snap.Latest)
	}

	// Trigger Emergency Panic Mute -> must immediately clear active subtitle and reset VAD segmenter
	sess.Panic()

	var gotClear ws.SubtitleEvent
	select {
	case gotClear = <-subCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for panic clear subtitle event")
	}
	if gotClear.Kind != "clear" {
		t.Fatalf("expected kind='clear' on Panic(), got %q", gotClear.Kind)
	}
	if sess.SnapshotOverlaySubtitles().Latest != nil {
		t.Fatal("expected SnapshotOverlaySubtitles().Latest to be nil after Panic()")
	}
	segMu.Lock()
	resets := activeSeg.resetCount.Load()
	segMu.Unlock()
	if resets == 0 {
		t.Fatal("expected segmenter.Reset() to be called on Panic()")
	}

	// Master disable of Voice Detection stops MicMonitor, clears subtitles, and disables /overlay/subtitles
	// while preserving VoiceSubtitles.Enabled so re-enabling restores it.
	if err := sess.UpdateConfig(func(c *config.Config) {
		c.SetVoiceDetectionEnabled(false)
	}); err != nil {
		t.Fatalf("UpdateConfig disable VoiceDetection failed: %v", err)
	}
	if sess.MicMonitor().IsRunning() {
		t.Fatal("expected CaptureMonitor to stop when VoiceDetection is disabled")
	}
	if sess.Config().EffectiveSubtitlesOverlayEnabled() {
		t.Fatal("expected EffectiveSubtitlesOverlayEnabled()=false when VoiceDetection is disabled")
	}
	if !sess.Config().VoiceSubtitles.Enabled {
		t.Fatal("expected VoiceSubtitles.Enabled to remain preserved while VoiceDetection is disabled")
	}

	// Re-enabling Voice Detection restores MicMonitor and /overlay/subtitles
	if err := sess.UpdateConfig(func(c *config.Config) {
		c.SetVoiceDetectionEnabled(true)
	}); err != nil {
		t.Fatalf("UpdateConfig re-enable VoiceDetection failed: %v", err)
	}
	if !sess.MicMonitor().IsRunning() {
		t.Fatal("expected CaptureMonitor to restart when VoiceDetection is re-enabled")
	}
	if !sess.Config().EffectiveSubtitlesOverlayEnabled() {
		t.Fatal("expected EffectiveSubtitlesOverlayEnabled()=true after re-enabling VoiceDetection")
	}
}

func TestSessionVoiceTranscriptFeedRecordsWithSubtitlesDisabled(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.VoiceSubtitles.Enabled = false
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{ID: "act-1", Name: "Hello Action", Enabled: true},
	}
	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{ID: "vc-1", Name: "Octo Hello", Enabled: true, Phrase: "octo say hello", MatchMode: "phonetic", ActionID: "act-1"},
	}

	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	sess.SetSTTModelDir(t.TempDir())
	sess.SetSTTFactories(
		func(family, baseDir string, numThreads int, useGPU bool) (stt.Engine, error) {
			return &mockSTTEngine{text: "Auto, say hello.", lang: "en"}, nil
		},
		func(scfg stt.SegmenterConfig) (stt.Segmenter, error) {
			return &mockSTTSegmenter{cfg: scfg}, nil
		},
	)

	var receivedMu sync.Mutex
	var received []bot.VoiceTranscriptEvent
	sess.AddOnVoiceTranscript(func(ev bot.VoiceTranscriptEvent) {
		receivedMu.Lock()
		received = append(received, ev)
		receivedMu.Unlock()
	})

	if err := sess.Start(); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = sess.Close() }()

	if !cfg.EffectiveVoiceCommandsEnabled() {
		t.Fatal("expected EffectiveVoiceCommandsEnabled()=true")
	}

	sess.processUtteranceSamplesWithID([]float32{0.1, 0.2, 0.3}, "")

	receivedMu.Lock()
	gotCount := len(received)
	var first bot.VoiceTranscriptEvent
	if gotCount > 0 {
		first = received[0]
	}
	receivedMu.Unlock()

	if gotCount != 1 {
		t.Fatalf("expected 1 recorded voice transcript event, got %d", gotCount)
	}
	if first.RawText != "Auto, say hello." || first.DetectedLang != "en" {
		t.Fatalf("unexpected transcript event: %+v", first)
	}
	if len(first.Matches) != 1 || !first.Matches[0].Fired || first.Matches[0].CommandName != "Octo Hello" {
		t.Fatalf("expected phonetic match on Octo Hello, got %+v", first.Matches)
	}

	recent := sess.RecentVoiceTranscripts()
	if len(recent) != 1 || recent[0].RawText != "Auto, say hello." {
		t.Fatalf("expected RecentVoiceTranscripts to retain event, got %+v", recent)
	}
}

func TestSessionPlayWakeWordChimeOnActivation(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.VoiceSubtitles.Enabled = false
	cfg.VoiceDetection.WakeWord = "octothorpe, hey octo"
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{ID: "act-1", Name: "Hello Action", Enabled: true},
	}
	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{ID: "vc-1", Name: "Say Hello", Enabled: true, Phrase: "say hello", MatchMode: "contains", ActionID: "act-1"},
	}

	eng := &mockSTTEngine{text: "Hey, Octo.", lang: "en"}
	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	sess.SetSTTModelDir(t.TempDir())
	sess.SetSTTFactories(
		func(_, _ string, _ int, _ bool) (stt.Engine, error) { return eng, nil },
		func(scfg stt.SegmenterConfig) (stt.Segmenter, error) { return &mockSTTSegmenter{cfg: scfg}, nil },
	)
	player := &alertCapturePlayer{}
	sess.SetPlayer(player)

	if err := sess.Start(); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = sess.Close() }()

	// 1. Standalone wake word arms and triggers beep.
	sess.processUtteranceSamplesWithID([]float32{0.1, 0.2, 0.3}, "")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && player.playCount.Load() < 1 {
		time.Sleep(10 * time.Millisecond)
	}
	if got := player.playCount.Load(); got != 1 {
		t.Fatalf("expected wake beep on armed wake word (count=1), got %d", got)
	}

	// 2. Follow-up command in armed window does not play a second wake beep.
	eng.text = "Say hello."
	sess.processUtteranceSamplesWithID([]float32{0.1, 0.2, 0.3}, "")
	time.Sleep(30 * time.Millisecond)
	if got := player.playCount.Load(); got != 1 {
		t.Fatalf("expected no extra wake beep on follow-up phrase, got %d", got)
	}

	// 3. Same-utterance wake alias triggering a command plays wake beep.
	eng.text = "Octothorpe, say hello."
	sess.processUtteranceSamplesWithID([]float32{0.1, 0.2, 0.3}, "")
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && player.playCount.Load() < 2 {
		time.Sleep(10 * time.Millisecond)
	}
	if got := player.playCount.Load(); got != 2 {
		t.Fatalf("expected wake beep on same-utterance wake match (count=2), got %d", got)
	}

	// 4. Disabling WakeSoundEnabled suppresses wake beep.
	if err := sess.UpdateConfig(func(c *config.Config) {
		c.VoiceDetection.SetWakeSoundEnabled(false)
	}); err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}
	eng.text = "Hey, Octo."
	sess.processUtteranceSamplesWithID([]float32{0.1, 0.2, 0.3}, "")
	time.Sleep(40 * time.Millisecond)
	if got := player.playCount.Load(); got != 2 {
		t.Fatalf("expected wake beep suppressed when disabled, got %d", got)
	}

	// 5. Panic suppresses even explicit PlayWakeWordChime().
	sess.Panic()
	_ = sess.PlayWakeWordChime()
	if got := player.playCount.Load(); got != 2 {
		t.Fatalf("expected wake beep suppressed when panicked, got %d", got)
	}
	sess.ClearPanic()
}

func TestSessionLivePartialsAndSingleLanguageBypass(t *testing.T) {
	var translateCalls atomic.Int32
	mtServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		translateCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"responseData":{"translatedText":"should not be called","match":1.0},"responseStatus":200}`))
	}))
	defer mtServer.Close()

	cfg := config.DefaultConfig()
	cfg.VoiceSubtitles.Enabled = true
	cfg.WebSocket.SubtitlesOverlayEnabled = true
	cfg.VoiceSubtitles.SpokenLanguages = []string{"en"}
	cfg.VoiceSubtitles.TargetLanguages = []string{"en"}
	cfg.VoiceSubtitles.PartialIntervalMs = 350
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{ID: "act-1", Name: "Test Cmd", Enabled: true},
	}
	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{ID: "vc-1", Name: "Trigger", Enabled: true, Phrase: "hello world", MatchMode: "contains", ActionID: "act-1"},
	}

	eng := &mockSTTEngine{text: "Hello world partial", lang: "en"}
	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	sess.SetSTTModelDir(t.TempDir())
	sess.Translator().SetHTTPClient(mtServer.Client())
	sess.Translator().SetCloudEndpoints(mtServer.URL, mtServer.URL, mtServer.URL)

	var activeSeg *mockSTTSegmenter
	var segMu sync.Mutex
	sess.SetSTTFactories(
		func(_, _ string, _ int, _ bool) (stt.Engine, error) { return eng, nil },
		func(scfg stt.SegmenterConfig) (stt.Segmenter, error) {
			segMu.Lock()
			activeSeg = &mockSTTSegmenter{cfg: scfg}
			s := activeSeg
			segMu.Unlock()
			return s, nil
		},
	)

	var voiceCmdCount atomic.Int32
	sess.AddOnVoiceTranscript(func(ev bot.VoiceTranscriptEvent) {
		voiceCmdCount.Add(1)
	})

	subCh := make(chan ws.SubtitleEvent, 8)
	sess.SetOnVoiceSubtitle(func(ev ws.SubtitleEvent) {
		subCh <- ev
	})

	if err := sess.Start(); err != nil {
		t.Fatalf("Session.Start() failed: %v", err)
	}

	segMu.Lock()
	seg := activeSeg
	segMu.Unlock()
	if seg == nil || seg.cfg.OnPartial == nil {
		t.Fatal("expected SegmenterConfig.OnPartial to be wired when LivePartials defaults to true")
	}

	// 1. Emit interim snapshot -> produces IsPartial=true spoken-only subtitle, NO Bot Voice Commands, NO translation call.
	seg.cfg.OnPartial([]float32{0.1, 0.2, 0.3})
	var partialEv ws.SubtitleEvent
	select {
	case partialEv = <-subCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for partial subtitle event")
	}
	if !partialEv.IsPartial || partialEv.ID == "" || len(partialEv.Lines) != 1 || partialEv.Lines[0].Text != "Hello world partial" {
		t.Fatalf("unexpected partial subtitle event: %+v", partialEv)
	}
	if voiceCmdCount.Load() != 0 {
		t.Fatalf("expected interim partial NOT to trigger Bot Voice Commands, got %d transcripts", voiceCmdCount.Load())
	}

	// 2. Finalize utterance -> reuses partial's ID, sets IsPartial=false, skips translation HTTP calls, triggers Bot Voice Command once.
	eng.text = "Hello world final!"
	seg.cfg.OnSegment([]float32{0.1, 0.2, 0.3, 0.4})
	var finalEv ws.SubtitleEvent
	select {
	case finalEv = <-subCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for final subtitle event")
	}
	if finalEv.IsPartial || finalEv.ID != partialEv.ID || len(finalEv.Lines) != 1 || finalEv.Lines[0].Text != "Hello world final!" {
		t.Fatalf("expected final event to replace partial ID %q in-place, got %+v", partialEv.ID, finalEv)
	}
	if voiceCmdCount.Load() != 1 {
		t.Fatalf("expected finalized utterance to trigger 1 voice transcript event, got %d", voiceCmdCount.Load())
	}
	if translateCalls.Load() != 0 {
		t.Fatalf("expected 0 translation HTTP calls when SpokenLanguages=[en] matches TargetLanguages=[en], got %d", translateCalls.Load())
	}
}

func TestSessionOBSMuteSyncAndBotVoiceSubtitlesControl(t *testing.T) {
	var obsMu sync.Mutex
	var initMuted = true
	var activeConn *websocket.Conn
	connReady := make(chan struct{}, 4)

	sendWS := func(c *websocket.Conn, op int, d any) {
		rawD, _ := json.Marshal(d)
		env, _ := json.Marshal(map[string]any{"op": op, "d": json.RawMessage(rawD)})
		_ = websocket.Message.Send(c, string(env))
	}
	pushOBSEvent := func(evType string, data map[string]any) {
		obsMu.Lock()
		if evType == "InputMuteStateChanged" {
			if muted, ok := data["inputMuted"].(bool); ok {
				initMuted = muted
			}
		}
		c := activeConn
		obsMu.Unlock()
		if c != nil {
			sendWS(c, 5, map[string]any{"eventType": evType, "eventData": data})
		}
	}

	obsSrv := httptest.NewServer(websocket.Handler(func(conn *websocket.Conn) {
		defer func() {
			obsMu.Lock()
			if activeConn == conn {
				activeConn = nil
			}
			obsMu.Unlock()
			_ = conn.Close()
		}()
		sendWS(conn, 0, map[string]any{"obsWebSocketVersion": "5.4.2", "rpcVersion": 1})
		var idRaw string
		if err := websocket.Message.Receive(conn, &idRaw); err != nil {
			return
		}
		sendWS(conn, 2, map[string]any{"negotiatedRpcVersion": 1})
		obsMu.Lock()
		activeConn = conn
		obsMu.Unlock()
		select {
		case connReady <- struct{}{}:
		default:
		}

		for {
			var raw string
			if err := websocket.Message.Receive(conn, &raw); err != nil {
				return
			}
			var env struct {
				Op int             `json:"op"`
				D  json.RawMessage `json:"d"`
			}
			_ = json.Unmarshal([]byte(raw), &env)
			if env.Op != 6 {
				continue
			}
			var req struct {
				RequestType string         `json:"requestType"`
				RequestID   string         `json:"requestId"`
				RequestData map[string]any `json:"requestData"`
			}
			_ = json.Unmarshal(env.D, &req)
			resp := map[string]any{}
			switch req.RequestType {
			case "GetVersion":
				resp = map[string]any{"obsVersion": "30.2.3", "obsWebSocketVersion": "5.4.2"}
			case "GetInputMute":
				obsMu.Lock()
				muted := initMuted
				obsMu.Unlock()
				resp = map[string]any{"inputMuted": muted}
			case "GetInputList":
				resp = map[string]any{"inputs": []any{map[string]any{"inputName": "Mic/Aux", "inputKind": "wasapi_input_capture"}}}
			case "GetSceneList":
				resp = map[string]any{"currentProgramSceneName": "Main", "scenes": []any{map[string]any{"sceneName": "Main"}}}
			case "GetSceneTransitionList":
				resp = map[string]any{"transitions": []any{map[string]any{"transitionName": "Fade"}}}
			}
			sendWS(conn, 7, map[string]any{
				"requestType":   req.RequestType,
				"requestId":     req.RequestID,
				"requestStatus": map[string]any{"result": true, "code": 100},
				"responseData":  resp,
			})
		}
	}))
	defer obsSrv.Close()

	u, err := url.Parse(obsSrv.URL)
	if err != nil {
		t.Fatalf("parse obs url: %v", err)
	}
	obsHost, obsPortStr, _ := strings.Cut(u.Host, ":")
	obsPort, _ := strconv.Atoi(obsPortStr)

	cfg := config.DefaultConfig()
	cfg.VoiceSubtitles.Enabled = true
	cfg.VoiceSubtitles.SpokenLanguages = []string{"en"}
	cfg.VoiceSubtitles.TargetLanguages = []string{"en"}
	cfg.VoiceSubtitles.PartialIntervalMs = 350
	cfg.VoiceSubtitles.OBSMuteSyncEnabled = true
	cfg.VoiceSubtitles.OBSMuteSyncInput = "Mic/Aux"
	cfg.WebSocket.SubtitlesOverlayEnabled = true
	// Bot.Enabled is FALSE initially -> OBS must still auto-connect for mute sync!
	cfg.Bot.Enabled = false
	cfg.Bot.OBS.Enabled = true
	cfg.Bot.OBS.AutoReconnect = true
	cfg.Bot.OBS.Host = obsHost
	cfg.Bot.OBS.Port = obsPort

	eng := &mockSTTEngine{text: "Unmuted caption", lang: "en"}
	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	sess.SetSTTModelDir(t.TempDir())

	var segMu sync.Mutex
	var activeSeg *mockSTTSegmenter
	sess.SetSTTFactories(
		func(_, _ string, _ int, _ bool) (stt.Engine, error) { return eng, nil },
		func(scfg stt.SegmenterConfig) (stt.Segmenter, error) {
			segMu.Lock()
			activeSeg = &mockSTTSegmenter{cfg: scfg}
			s := activeSeg
			segMu.Unlock()
			return s, nil
		},
	)

	subCh := make(chan ws.SubtitleEvent, 16)
	sess.SetOnVoiceSubtitle(func(ev ws.SubtitleEvent) {
		subCh <- ev
	})
	var transcriptCount atomic.Int32
	sess.AddOnVoiceTranscript(func(_ bot.VoiceTranscriptEvent) {
		transcriptCount.Add(1)
	})

	if err := sess.Start(); err != nil {
		t.Fatalf("Session.Start() failed: %v", err)
	}

	// 1. Wait for OBS auto-connect even with Bot.Enabled=false, and verify initial GetInputMute=true hydrates obsSubtitlesMuted.
	select {
	case <-connReady:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OBS auto-connect with Bot.Enabled=false")
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !sess.IsOBSSubtitlesMuted() {
		time.Sleep(15 * time.Millisecond)
	}
	if !sess.IsOBSSubtitlesMuted() || !sess.IsVoiceSubtitlesPaused() {
		t.Fatal("expected initial GetInputMute=true to pause Voice Subtitles on connect")
	}

	// 2. When Voice Commands are OFF and muted, captured mic samples are dropped before VAD.
	sess.handleCapturedMicSamples([]float32{0.3, -0.3, 0.2})
	time.Sleep(40 * time.Millisecond)
	if transcriptCount.Load() != 0 {
		t.Fatalf("expected samples dropped before VAD when muted and voice commands off, got %d transcripts", transcriptCount.Load())
	}

	// 3. Unmute via InputMuteStateChanged -> captions resume.
	pushOBSEvent("InputMuteStateChanged", map[string]any{"inputName": "mic/aux", "inputMuted": false})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && sess.IsVoiceSubtitlesPaused() {
		time.Sleep(15 * time.Millisecond)
	}
	if sess.IsVoiceSubtitlesPaused() {
		t.Fatal("expected InputMuteStateChanged(false) to resume Voice Subtitles")
	}

	// Emit a finalized subtitle while unmuted.
	sess.handleCapturedMicSamples([]float32{0.3, -0.3, 0.2})
	select {
	case ev := <-subCh:
		if ev.IsPartial || ev.OriginalText != "Unmuted caption" {
			t.Fatalf("unexpected finalized subtitle: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for unmuted finalized subtitle")
	}

	// 4. Enable Bot + Voice Commands -> muting OBS mic suppresses mic gate/ducking and Live Subtitles,
	// preserves finalized caption, clears partial caption, still allows Voice Commands (keyword interaction),
	// and allows manual unmute override for testing while OBS stays muted.
	if err := sess.UpdateConfig(func(c *config.Config) {
		c.Bot.Enabled = true
		c.Bot.Actions = []config.BotActionDef{{ID: "act-unmute", Name: "Unmute", Enabled: true}}
		c.Bot.VoiceCommands = []config.BotVoiceCommandDef{{
			ID: "vc-1", Name: "Unmute Mic", Enabled: true, Phrase: "unmute mic", MatchMode: "contains", ActionID: "act-unmute",
		}}
	}); err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}

	// Activate CaptureMonitor first (draining any mock finalized subtitle it emits) so we can verify OBS mute immediately resets & suppresses it too.
	if _, act := sess.MicMonitor().ProcessSamples([]float32{0.5, -0.5, 0.5, -0.5}, time.Now()); !act {
		t.Fatal("expected MicMonitor active before OBS mute")
	}
	select {
	case <-subCh:
	case <-time.After(time.Second):
		t.Fatal("timed out draining subtitle emitted by CaptureMonitor ProcessSamples")
	}

	// Simulate an in-flight partial first -> mute must clear the partial!
	segMu.Lock()
	seg := activeSeg
	segMu.Unlock()
	eng.text = "Partial in progress"
	seg.cfg.OnPartial([]float32{0.2, 0.2})
	select {
	case ev := <-subCh:
		if !ev.IsPartial {
			t.Fatalf("expected partial subtitle event, got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for partial subtitle")
	}

	pushOBSEvent("InputMuteStateChanged", map[string]any{"inputName": "Mic/Aux", "inputMuted": true})
	select {
	case clearEv := <-subCh:
		if clearEv.Kind != "clear" {
			t.Fatalf("expected partial subtitle to be cleared on mute, got %+v", clearEv)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for partial clear on mute")
	}

	if !sess.IsMicMuted() || !sess.IsOBSMicMuted() || sess.IsMicManualOverride() || !sess.MicMonitor().IsMuted() || sess.MicMonitor().IsActive() {
		t.Fatalf("expected app-wide mic mute synced with OBS (micMuted=%v obsMuted=%v override=%v monMuted=%v monActive=%v)",
			sess.IsMicMuted(), sess.IsOBSMicMuted(), sess.IsMicManualOverride(), sess.MicMonitor().IsMuted(), sess.MicMonitor().IsActive())
	}

	// While muted, MicMonitor RMS gate/ducking is suppressed, but samples still flow to Voice Commands (keyword interaction) without emitting subtitles.
	beforeTx := transcriptCount.Load()
	eng.text = "please unmute mic"
	if _, act := sess.MicMonitor().ProcessSamples([]float32{0.5, -0.5}, time.Now()); act {
		t.Fatal("expected MicMonitor RMS gate/ducking to stay inactive while mic is muted")
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && transcriptCount.Load() == beforeTx {
		time.Sleep(15 * time.Millisecond)
	}
	if transcriptCount.Load() == beforeTx {
		t.Fatal("expected Voice Commands (keyword interaction) to remain active while OBS mic is muted")
	}
	select {
	case extra := <-subCh:
		t.Fatalf("expected no subtitle emission while muted, got %+v", extra)
	case <-time.After(40 * time.Millisecond):
	}

	// User manually unmutes in TownCrier for testing while OBS stays muted -> override active, mic works again!
	if muted := sess.ToggleMicMuted(); muted {
		t.Fatal("expected ToggleMicMuted to unmute TownCrier")
	}
	if sess.IsMicMuted() || !sess.IsOBSMicMuted() || !sess.IsMicManualOverride() || sess.MicMonitor().IsMuted() {
		t.Fatalf("expected manual unmute override while OBS remains muted")
	}
	// Unrelated config changes must NOT clobber the manual override.
	if err := sess.UpdateConfig(func(c *config.Config) {
		c.Audio.MicThresholdDB = -32
	}); err != nil {
		t.Fatalf("UpdateConfig MicThresholdDB failed: %v", err)
	}
	if sess.IsMicMuted() || !sess.IsMicManualOverride() {
		t.Fatal("expected unrelated config reload to preserve manual unmute override")
	}
	if _, act := sess.MicMonitor().ProcessSamples([]float32{0.5, -0.5}, time.Now()); !act {
		t.Fatal("expected MicMonitor to process samples again during manual unmute override")
	}
	select {
	case ev := <-subCh:
		if ev.IsPartial || ev.OriginalText != "please unmute mic" {
			t.Fatalf("expected subtitle during manual unmute override, got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for subtitle during manual unmute override")
	}

	// Subsequent OBS mute/unmute transition clears override and follows OBS again.
	pushOBSEvent("InputMuteStateChanged", map[string]any{"inputName": "Mic/Aux", "inputMuted": false})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && (sess.IsOBSMicMuted() || sess.IsMicManualOverride()) {
		time.Sleep(15 * time.Millisecond)
	}
	if sess.IsMicMuted() || sess.IsOBSMicMuted() || sess.IsMicManualOverride() {
		t.Fatal("expected OBS unmute transition to clear manual override")
	}

	// Emit finalized caption -> then mute again: finalized caption must NOT be cleared on mute!
	eng.text = "Finished sentence before mute"
	sess.handleCapturedMicSamples([]float32{0.3, -0.2})
	select {
	case ev := <-subCh:
		if ev.IsPartial || ev.OriginalText != "Finished sentence before mute" {
			t.Fatalf("unexpected finalized subtitle: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for finalized subtitle")
	}

	pushOBSEvent("InputMuteStateChanged", map[string]any{"inputName": "Mic/Aux", "inputMuted": true})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !sess.IsOBSSubtitlesMuted() {
		time.Sleep(15 * time.Millisecond)
	}
	select {
	case extra := <-subCh:
		t.Fatalf("expected finalized caption NOT to be cleared on mute, got %+v", extra)
	case <-time.After(60 * time.Millisecond):
	}
	if snap := sess.SnapshotOverlaySubtitles(); snap.Latest == nil || snap.Latest.OriginalText != "Finished sentence before mute" {
		t.Fatalf("expected finalized Latest subtitle to remain intact on mute, got %+v", snap.Latest)
	}

	// 5. InputNameChanged updates Audio.OBSMicMuteSyncInput automatically.
	pushOBSEvent("InputNameChanged", map[string]any{"oldInputName": "Mic/Aux", "inputName": "Shure MV7"})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && sess.Config().EffectiveOBSMicMuteSyncInput() != "Shure MV7" {
		time.Sleep(15 * time.Millisecond)
	}
	if got := sess.Config().Audio.OBSMicMuteSyncInput; got != "Shure MV7" {
		t.Fatalf("expected InputNameChanged to update Audio.OBSMicMuteSyncInput to 'Shure MV7', got %q", got)
	}

	// 6. Disconnecting OBS fails open (unmutes TownCrier mic & resumes CC).
	sess.OBSClient().Disconnect()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && (sess.IsOBSSubtitlesMuted() || sess.IsMicMuted()) {
		time.Sleep(15 * time.Millisecond)
	}
	if sess.IsOBSSubtitlesMuted() || sess.IsVoiceSubtitlesPaused() || sess.IsMicMuted() {
		t.Fatal("expected fail-open (unmuted) when OBS disconnects")
	}

	// Manual mute remains muted even when OBS is disconnected.
	sess.SetMicMuted(true)
	if !sess.IsMicMuted() || !sess.IsMicManualOverride() {
		t.Fatal("expected manual mute to stay active while OBS disconnected")
	}
	sess.SetMicMuted(false)

	// 7. ControlVoiceSubtitles runtime pause/resume/toggle/clear leaves VoiceSubtitles.Enabled preserved.
	if err := sess.ControlVoiceSubtitles("pause"); err != nil {
		t.Fatalf("ControlVoiceSubtitles pause: %v", err)
	}
	if !sess.IsBotSubtitlesPaused() || !sess.IsVoiceSubtitlesPaused() {
		t.Fatal("expected ControlVoiceSubtitles('pause') to pause CC")
	}
	if !sess.Config().VoiceSubtitles.Enabled {
		t.Fatal("expected saved VoiceSubtitles.Enabled to stay true")
	}
	if err := sess.ControlVoiceSubtitles("toggle"); err != nil {
		t.Fatalf("ControlVoiceSubtitles toggle: %v", err)
	}
	if sess.IsVoiceSubtitlesPaused() {
		t.Fatal("expected ControlVoiceSubtitles('toggle') to resume CC")
	}
	if err := sess.ControlVoiceSubtitles("clear"); err != nil {
		t.Fatalf("ControlVoiceSubtitles clear: %v", err)
	}
	if snap := sess.SnapshotOverlaySubtitles(); snap.Latest != nil {
		t.Fatalf("expected ControlVoiceSubtitles('clear') to clear Latest subtitle, got %+v", snap.Latest)
	}
}

func TestSaveSubtitlesOverlayStyleSyncsPartialModeAndSnapshot(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.VoiceSubtitles.Enabled = true
	cfg.WebSocket.SubtitlesOverlayEnabled = true

	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	sess.SetSTTModelDir(t.TempDir())

	seedPartial := func() {
		sess.sttMu.Lock()
		sess.latestSubtitle = &ws.SubtitleEvent{
			Kind:         "subtitle",
			ID:           "part-1",
			IsPartial:    true,
			OriginalText: "Testing partial",
			Lines:        []ws.SubtitleLine{{Lang: "en", Label: "EN", Text: "Testing partial", IsOriginal: true}},
		}
		sess.sttMu.Unlock()
	}

	if err := sess.SaveSubtitlesOverlayStyle("/* css */", `{"subPartialMode":"garbled","subOverflowMode":"strict","subEdgeFade":true}`); err != nil {
		t.Fatalf("SaveSubtitlesOverlayStyle(garbled) failed: %v", err)
	}
	if got := sess.Config().VoiceSubtitles.EffectivePartialMode(); got != config.SubtitlePartialModeGarbled {
		t.Fatalf("expected PartialMode=%q, got %q", config.SubtitlePartialModeGarbled, got)
	}
	if !sess.Config().VoiceSubtitles.EffectiveLivePartials() {
		t.Fatal("expected EffectiveLivePartials()=true for garbled mode")
	}
	seedPartial()
	snap := sess.SnapshotOverlaySubtitles()
	if snap.PartialMode != config.SubtitlePartialModeGarbled || snap.StyleJSON == "" || snap.Latest == nil {
		t.Fatalf("unexpected SnapshotOverlaySubtitles for garbled: %+v", snap)
	}

	// Switching to "off" disables LivePartials and suppresses any stale partial in SnapshotOverlaySubtitles
	if err := sess.SaveSubtitlesOverlayStyle("/* css */", `{"subPartialMode":"off","subOverflowMode":"strict","subEdgeFade":false}`); err != nil {
		t.Fatalf("SaveSubtitlesOverlayStyle(off) failed: %v", err)
	}
	if got := sess.Config().VoiceSubtitles.EffectivePartialMode(); got != config.SubtitlePartialModeOff {
		t.Fatalf("expected PartialMode=%q, got %q", config.SubtitlePartialModeOff, got)
	}
	if sess.Config().VoiceSubtitles.EffectiveLivePartials() {
		t.Fatal("expected EffectiveLivePartials()=false when PartialMode=off")
	}
	seedPartial()
	snapOff := sess.SnapshotOverlaySubtitles()
	if snapOff.PartialMode != config.SubtitlePartialModeOff {
		t.Fatalf("expected snapshot PartialMode=off, got %q", snapOff.PartialMode)
	}
	if snapOff.Latest != nil {
		t.Fatalf("expected stale partial Latest to be suppressed when PartialMode=off, got %+v", snapOff.Latest)
	}

	// Resetting style_json to empty restores default "italic"
	if err := sess.SaveSubtitlesOverlayStyle("", ""); err != nil {
		t.Fatalf("SaveSubtitlesOverlayStyle(reset) failed: %v", err)
	}
	if got := sess.Config().VoiceSubtitles.EffectivePartialMode(); got != config.SubtitlePartialModeItalic {
		t.Fatalf("expected reset PartialMode=%q, got %q", config.SubtitlePartialModeItalic, got)
	}
}

func TestPartialStabilizerProgressiveAgreement(t *testing.T) {
	var stab partialStabilizer

	// 1. First decode: everything is provisional.
	c1, p1 := stab.Split("Hello everyone")
	if c1 != "" || p1 != "Hello everyone" {
		t.Fatalf("tick 1: got confirmed=%q provisional=%q, want %q / %q", c1, p1, "", "Hello everyone")
	}

	// 2. Second decode agrees on "Hello everyone", adds "welcome back" -> "Hello everyone " confirmed.
	c2, p2 := stab.Split("Hello everyone welcome back")
	if c2 != "Hello everyone " || p2 != "welcome back" {
		t.Fatalf("tick 2: got confirmed=%q provisional=%q, want %q / %q", c2, p2, "Hello everyone ", "welcome back")
	}

	// 3. Third decode agrees through "welcome back", adds "to the stream".
	c3, p3 := stab.Split("Hello everyone welcome back to the stream")
	if c3 != "Hello everyone welcome back " || p3 != "to the stream" {
		t.Fatalf("tick 3: got confirmed=%q provisional=%q, want %q / %q", c3, p3, "Hello everyone welcome back ", "to the stream")
	}

	// 4. Resynchronizing alignment advances through the matching tail even if an earlier word shifts,
	// and monotonic lock never shrinks confirmed count when the trailing words diverge.
	c4, p4 := stab.Split("Hello everybody welcome back to the stream today")
	if c4 != "Hello everybody welcome back to the stream " || p4 != "today" {
		t.Fatalf("tick 4 resync: got confirmed=%q provisional=%q", c4, p4)
	}
	c5, p5 := stab.Split("Hello everybody welcome back to the stream tomorrow maybe")
	if c5 != "Hello everybody welcome back to the stream " || p5 != "tomorrow maybe" {
		t.Fatalf("tick 5 monotonic: got confirmed=%q provisional=%q", c5, p5)
	}

	// 5. Reset clears state for a new utterance; CJK text confirms character-by-character without spaces.
	stab.Reset()
	jc1, jp1 := stab.Split("皆さんこんにちは")
	if jc1 != "" || jp1 != "皆さんこんにちは" {
		t.Fatalf("CJK tick 1: got %q / %q", jc1, jp1)
	}
	jc2, jp2 := stab.Split("皆さんこんにちは配信へ")
	if jc2 != "皆さんこんにちは" || jp2 != "配信へ" {
		t.Fatalf("CJK tick 2: got %q / %q, want %q / %q", jc2, jp2, "皆さんこんにちは", "配信へ")
	}

	// 6. Multi-sentence rant on first decode immediately confirms completed sentences.
	stab.Reset()
	sc1, sp1 := stab.Split("First sentence is done. Second sentence too! Now I am still")
	if sc1 != "First sentence is done. Second sentence too! " || sp1 != "Now I am still" {
		t.Fatalf("multi-sentence split: got %q / %q", sc1, sp1)
	}

	// 7. Abbreviations, single-letter initials, ellipses, and single completed sentences do NOT over-split.
	stab.Reset()
	ac1, ap1 := stab.Split("Dr. Smith arrived.")
	if ac1 != "" || ap1 != "Dr. Smith arrived." {
		t.Fatalf("single completed sentence should stay provisional: got %q / %q", ac1, ap1)
	}
	stab.Reset()
	ac2, ap2 := stab.Split("Wait... Dr. Smith arrived. Then we started")
	if ac2 != "Wait... Dr. Smith arrived. " || ap2 != "Then we started" {
		t.Fatalf("abbrev/ellipsis split: got %q / %q", ac2, ap2)
	}

	// 8. Resynchronizing alignment keeps confirming even when Whisper inserts/edits an early word.
	stab.Reset()
	_, _ = stab.Split("I'm going to the store")
	rc2, rp2 := stab.Split("Well, I am going to the store and buying milk")
	if rc2 != "Well, I am going to the store " || rp2 != "and buying milk" {
		t.Fatalf("resync alignment split: got %q / %q, want %q / %q", rc2, rp2, "Well, I am going to the store ", "and buying milk")
	}

	// 9. CJK completed sentence immediately confirms through sentence punctuation.
	stab.Reset()
	cc1, cp1 := stab.Split("皆さんこんにちは。配信へ")
	if cc1 != "皆さんこんにちは。" || cp1 != "配信へ" {
		t.Fatalf("CJK sentence split: got %q / %q, want %q / %q", cc1, cp1, "皆さんこんにちは。", "配信へ")
	}

	// 10. Full-range trigram resync handles 8+ word front window shifts cleanly.
	stab.Reset()
	_, _ = stab.Split("Yeah, well if you're not gonna hold much it's still kind of disappearing and it's kind of a pain in the ass and it's kind of like not showing up the first line")
	wc2, wp2 := stab.Split("it's still kind of disappearing and it's kind of a pain in the ass and it's kind of like not showing up the first line and then like the next line looks kind of weird")
	wantConf := "it's still kind of disappearing and it's kind of a pain in the ass and it's kind of like not showing up the first line "
	if wc2 != wantConf {
		t.Fatalf("full-range trigram shift: got confirmed=%q provisional=%q, want confirmed=%q", wc2, wp2, wantConf)
	}

	// 11. Stub regression guard ignores brief 1-2 word Whisper blips mid-utterance, but resets cleanly.
	stab.Reset()
	_, _ = stab.Split("it's not gonna like overlap and")
	if !stab.IsStubRegression("and") {
		t.Fatal("expected IsStubRegression('and')=true after 6-token partial")
	}
	if stab.IsStubRegression("it's not gonna like overlap and be weird") {
		t.Fatal("expected IsStubRegression=false when partial continues growing")
	}
	stab.Reset()
	if stab.IsStubRegression("and") {
		t.Fatal("expected IsStubRegression('and')=false after Reset()")
	}
}

func TestOrphanedPartialPromotedWhenFinalFiltered(t *testing.T) {
	eng := &mockSTTEngine{}
	cfg := config.DefaultConfig()
	cfg.VoiceSubtitles.Enabled = true
	cfg.VoiceSubtitles.SpokenLanguages = []string{"en"}
	cfg.VoiceSubtitles.TargetLanguages = []string{"en"}

	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()
	sess.SetSTTModelDir(t.TempDir())
	sess.SetSTTFactories(
		func(_, _ string, _ int, _ bool) (stt.Engine, error) { return eng, nil },
		func(scfg stt.SegmenterConfig) (stt.Segmenter, error) { return &mockSTTSegmenter{cfg: scfg}, nil },
	)

	subCh := make(chan ws.SubtitleEvent, 8)
	sess.SetOnVoiceSubtitle(func(ev ws.SubtitleEvent) {
		subCh <- ev
	})
	if err := sess.Start(); err != nil {
		t.Fatalf("Session.Start() failed: %v", err)
	}

	// Seed active partial matching uttID
	sess.sttMu.Lock()
	sess.latestSubtitle = &ws.SubtitleEvent{
		Kind:         "subtitle",
		ID:           "utt-orphan-1",
		IsPartial:    true,
		SourceLang:   "en",
		OriginalText: "Partial rant before hallucination",
		Lines: []ws.SubtitleLine{
			{Lang: "en", Label: "EN", Text: "Partial rant before hallucination", IsOriginal: true},
		},
	}
	sess.sttMu.Unlock()

	// Final decode returns empty (filtered hallucination) -> orphaned partial must promote to finalized
	eng.text = ""
	sess.processUtteranceSamplesWithID([]float32{0.1, 0.2}, "utt-orphan-1")

	select {
	case ev := <-subCh:
		if ev.IsPartial || ev.ID != "utt-orphan-1" || ev.OriginalText != "Partial rant before hallucination" {
			t.Fatalf("expected promoted finalized subtitle, got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for orphaned partial promotion")
	}
}

type blockingUntilClosedSTTEngine struct {
	started chan struct{}
	closed  chan struct{}
	once    sync.Once
}

func (e *blockingUntilClosedSTTEngine) Transcribe(samples []float32, _ int, _ []string) (stt.Transcript, error) {
	if len(samples) == 0 {
		return stt.Transcript{}, nil
	}
	close(e.started)
	<-e.closed
	return stt.Transcript{}, stt.ErrEngineClosed
}

func (e *blockingUntilClosedSTTEngine) ModelFamily() string            { return stt.ModelWhisperTurbo }
func (e *blockingUntilClosedSTTEngine) Provider() string               { return "cpu" }
func (e *blockingUntilClosedSTTEngine) SetIdleTimeout(_ time.Duration) {}
func (e *blockingUntilClosedSTTEngine) Close() error {
	e.once.Do(func() {
		close(e.closed)
	})
	return nil
}

func TestSessionCloseUnblocksInFlightSTTTranscribe(t *testing.T) {
	eng := &blockingUntilClosedSTTEngine{
		started: make(chan struct{}),
		closed:  make(chan struct{}),
	}
	cfg := config.DefaultConfig()
	cfg.VoiceSubtitles.Enabled = true
	cfg.VoiceSubtitles.SpokenLanguages = []string{"en"}
	cfg.VoiceSubtitles.TargetLanguages = []string{"en"}

	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	sess.SetSTTModelDir(t.TempDir())
	sess.SetSTTFactories(
		func(_, _ string, _ int, _ bool) (stt.Engine, error) { return eng, nil },
		func(scfg stt.SegmenterConfig) (stt.Segmenter, error) { return &mockSTTSegmenter{cfg: scfg}, nil },
	)

	if err := sess.Start(); err != nil {
		t.Fatalf("Session.Start() failed: %v", err)
	}

	// Trigger an utterance that blocks inside eng.Transcribe() until eng.Close() runs.
	sess.handleCapturedMicSamples([]float32{0.1, -0.1, 0.2, -0.2})

	select {
	case <-eng.started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for STT worker to enter Transcribe")
	}

	closeDone := make(chan error, 1)
	go func() {
		closeDone <- sess.Close()
	}()

	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Session.Close() failed: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Session.Close() hung instead of closing STT engine before waiting on sttWg")
	}
}

type mockSTTTranscriptWithLatency struct {
	text         string
	lang         string
	latency      time.Duration
	onTranscribe func()
}

func (m *mockSTTTranscriptWithLatency) Transcribe(samples []float32, _ int, _ []string) (stt.Transcript, error) {
	if len(samples) == 0 {
		return stt.Transcript{}, nil
	}
	if m.onTranscribe != nil {
		m.onTranscribe()
	}
	return stt.Transcript{
		Text:         m.text,
		RawText:      m.text,
		DetectedLang: m.lang,
		Latency:      m.latency,
	}, nil
}

func (m *mockSTTTranscriptWithLatency) ModelFamily() string            { return stt.ModelWhisperTurbo }
func (m *mockSTTTranscriptWithLatency) Provider() string               { return "cpu" }
func (m *mockSTTTranscriptWithLatency) SetIdleTimeout(_ time.Duration) {}
func (m *mockSTTTranscriptWithLatency) Close() error                   { return nil }

func TestSTTEventLoggingAndOverlayFiltering(t *testing.T) {
	ctx := context.Background()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"translatedText": "translated [ja]: clip that right now",
		})
	}))
	defer ts.Close()

	sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend failed: %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlStore)

	cfg := config.DefaultConfig()
	cfg.Logging.Enabled = true
	cfg.Translation.Enabled = true
	cfg.Translation.Provider = config.TranslationProviderLibreTranslate
	cfg.Translation.EndpointURL = ts.URL
	cfg.VoiceSubtitles.Enabled = true
	cfg.VoiceSubtitles.SpokenLanguages = []string{"en"}
	cfg.VoiceSubtitles.TargetLanguages = []string{"en", "ja"}
	cfg.SetVoiceDetectionEnabled(true)
	cfg.Bot.Enabled = true
	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{
			ID:        "vc-1",
			Name:      "Clip That",
			Enabled:   true,
			Phrase:    "clip that",
			MatchMode: "contains",
			ActionID:  "act-1",
		},
	}
	cfg.Bot.Actions = []config.BotActionDef{
		{ID: "act-1", Name: "Clip Action", Enabled: true},
	}
	cfg.Logging.LiveLogs = []config.LiveLogPreset{
		{
			ID:          "preset-no-stt",
			Name:        "No STT",
			SessionMode: "all",
			ShowSTT:     false,
		},
		{
			ID:          "preset-with-stt",
			Name:        "With STT",
			SessionMode: "all",
			ShowSTT:     true,
		},
	}

	eng := &mockSTTTranscriptWithLatency{
		text:    "clip that right now",
		lang:    "en",
		latency: 85 * time.Millisecond,
	}

	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	sess.SetEventLogger(logMgr)
	sess.SetSTTModelDir(t.TempDir())
	sess.SetSTTFactories(
		func(_, _ string, _ int, _ bool) (stt.Engine, error) { return eng, nil },
		func(scfg stt.SegmenterConfig) (stt.Segmenter, error) { return &mockSTTSegmenter{cfg: scfg}, nil },
	)
	trSvc := translate.NewService()
	trSvc.SetHTTPClient(ts.Client())
	sess.SetTranslator(trSvc)

	if err := sess.Start(); err != nil {
		t.Fatalf("Session.Start() failed: %v", err)
	}
	defer func() { _ = sess.Close() }()

	// 0. While offline with default LogSTTWhenOffline=false, speech is NOT persisted to eventlog.db
	eng.text = "offline private whisper"
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "")
	resOffline, err := logMgr.Query(ctx, eventlog.QueryFilter{ShowSTT: true})
	if err != nil {
		t.Fatalf("Query offline failed: %v", err)
	}
	if resOffline.TotalCount != 0 {
		t.Fatalf("expected 0 STT entries while offline by default, got %d", resOffline.TotalCount)
	}

	eng.text = "clip that right now"
	sess.streamMu.Lock()
	sess.livePlatforms["twitch"] = "streamer"
	sess.activeSessionID = 42
	sess.streamMu.Unlock()

	// 1. Utterance logged with translation, decode latency, session ID, and fired command detail
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "")

	resDefault, err := logMgr.Query(ctx, eventlog.QueryFilter{})
	if err != nil {
		t.Fatalf("Query default failed: %v", err)
	}
	if resDefault.TotalCount != 0 {
		t.Fatalf("expected default query (ShowSTT=false) to hide STT entries, got %d", resDefault.TotalCount)
	}

	resSTT, err := logMgr.Query(ctx, eventlog.QueryFilter{ShowSTT: true})
	if err != nil {
		t.Fatalf("Query ShowSTT=true failed: %v", err)
	}
	if resSTT.TotalCount != 1 {
		t.Fatalf("expected 1 STT entry, got %d", resSTT.TotalCount)
	}
	got := resSTT.Entries[0]
	if got.Kind != "stt" || got.Platform != "stt" || got.Outcome != eventlog.OutcomeSTT {
		t.Errorf("unexpected STT entry identity: %+v", got)
	}
	if got.UserID != "" || got.UserName != "" || got.DisplayName != "" || len(got.Roles) != 0 {
		t.Errorf("expected STT entry user fields to be empty, got userID=%q userName=%q displayName=%q roles=%v", got.UserID, got.UserName, got.DisplayName, got.Roles)
	}
	if got.SessionID != 42 {
		t.Errorf("expected SessionID=42, got %d", got.SessionID)
	}
	if got.RawText != "clip that right now" {
		t.Errorf("unexpected RawText %q", got.RawText)
	}
	if !strings.Contains(got.TranslatedText, "translated [ja]") {
		t.Errorf("expected TranslatedText to contain Japanese translation, got %q", got.TranslatedText)
	}
	if got.SourceLang != "en" {
		t.Errorf("expected SourceLang=en, got %q", got.SourceLang)
	}
	if !strings.Contains(got.OutcomeDetail, "85ms") || !strings.Contains(got.OutcomeDetail, "Fired: Clip That") {
		t.Errorf("expected OutcomeDetail to include latency and fired command, got %q", got.OutcomeDetail)
	}

	// 2. QueryOverlayChat respects preset.ShowSTT
	snapHidden, err := sess.QueryOverlayChat(ctx, "preset-no-stt", 20)
	if err != nil {
		t.Fatalf("QueryOverlayChat(no-stt) failed: %v", err)
	}
	if len(snapHidden.Entries) != 0 {
		t.Errorf("expected 0 entries in preset-no-stt overlay snapshot, got %d", len(snapHidden.Entries))
	}
	snapVisible, err := sess.QueryOverlayChat(ctx, "preset-with-stt", 20)
	if err != nil {
		t.Fatalf("QueryOverlayChat(with-stt) failed: %v", err)
	}
	if len(snapVisible.Entries) != 1 || snapVisible.Entries[0].Kind != "stt" {
		t.Errorf("expected 1 STT entry in preset-with-stt overlay snapshot, got %+v", snapVisible.Entries)
	}

	// 3. Disabling LogSTT suppresses further STT logging even while Logging.Enabled stays true
	if err := sess.UpdateConfig(func(c *config.Config) {
		c.Logging.SetLogSTT(false)
	}); err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}
	eng.text = "should not be logged"
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "")

	resAfterDisable, err := logMgr.Query(ctx, eventlog.QueryFilter{KindFilter: "stt"})
	if err != nil {
		t.Fatalf("Query after LogSTT=false failed: %v", err)
	}
	if resAfterDisable.TotalCount != 1 {
		t.Fatalf("expected still 1 STT entry after disabling LogSTT, got %d", resAfterDisable.TotalCount)
	}
}

func TestSessionSTTEventLogSkipsMutedAndWakeWordEvents(t *testing.T) {
	ctx := context.Background()
	memLog, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend failed: %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, memLog)
	defer func() { _ = logMgr.Close() }()

	cfg := config.DefaultConfig()
	cfg.SetVoiceDetectionEnabled(true)
	cfg.VoiceDetection.WakeWord = "octo"
	cfg.VoiceSubtitles.Enabled = false
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{ID: "act-clip", Name: "Clip That", Enabled: true},
	}
	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{ID: "vc-clip", Name: "Clip Command", Enabled: true, Phrase: "clip that", MatchMode: "contains", ActionID: "act-clip"},
	}
	cfg.Logging = config.LoggingConfig{
		Enabled: true,
	}
	cfg.Logging.SetLogSTT(true)

	eng := &mockSTTTranscriptWithLatency{
		text:    "hello everyone",
		lang:    "en",
		latency: 50 * time.Millisecond,
	}

	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	sess.SetEventLogger(logMgr)
	sess.SetSTTModelDir(t.TempDir())
	sess.SetSTTFactories(
		func(_, _ string, _ int, _ bool) (stt.Engine, error) { return eng, nil },
		func(scfg stt.SegmenterConfig) (stt.Segmenter, error) { return &mockSTTSegmenter{cfg: scfg}, nil },
	)

	var seen []bot.VoiceTranscriptEvent
	sess.AddOnVoiceTranscript(func(ev bot.VoiceTranscriptEvent) {
		seen = append(seen, ev)
	})

	if err := sess.Start(); err != nil {
		t.Fatalf("Session.Start() failed: %v", err)
	}
	defer func() { _ = sess.Close() }()

	sess.UpdatePlatformStreamState("twitch", "streamer", true)

	// 1. When mic is muted, regular speech does NOT log to eventlog.
	sess.SetMicMuted(true)
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "")

	// 2. When mic is muted, full transcript is still passed to wake word evaluation, and wake word does NOT log.
	eng.text = "octo"
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "")
	if len(seen) != 2 || seen[1].WakeState != "armed" || seen[1].RawText != "octo" {
		t.Fatalf("expected full transcript passed to wake word while muted, got %+v", seen)
	}

	// 3. When mic is muted, a wake-word-armed command still executes (intentional) and does NOT log to eventlog.
	eng.text = "clip that"
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "")
	if len(seen) != 3 || len(seen[2].Matches) == 0 || !seen[2].Matches[0].Fired {
		t.Fatalf("expected muted armed command to fire via voice evaluation, got %+v", seen)
	}

	// 4. Mid-utterance unmute during decode still suppresses eventlog (captured while muted).
	eng.text = "muted before unmute"
	eng.onTranscribe = func() {
		sess.SetMicMuted(false)
	}
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "")
	eng.onTranscribe = nil

	resMuted, err := logMgr.Query(ctx, eventlog.QueryFilter{KindFilter: "stt"})
	if err != nil {
		t.Fatalf("Query while muted failed: %v", err)
	}
	if resMuted.TotalCount != 0 {
		t.Fatalf("expected 0 STT entries for muted utterances, got %d (%+v)", resMuted.TotalCount, resMuted.Entries)
	}

	// 5. When unmuted, standalone wake word ("armed" with no fired command) still does NOT log to eventlog.
	eng.text = "octo"
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "")

	resWakeUnmuted, err := logMgr.Query(ctx, eventlog.QueryFilter{KindFilter: "stt"})
	if err != nil {
		t.Fatalf("Query after unmuted wake word failed: %v", err)
	}
	if resWakeUnmuted.TotalCount != 0 {
		t.Fatalf("expected 0 STT entries for standalone wake word, got %d (%+v)", resWakeUnmuted.TotalCount, resWakeUnmuted.Entries)
	}

	// 6. When unmuted, same-utterance wake+command DOES log with Fired detail.
	eng.text = "octo clip that"
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "")

	resSameUtt, err := logMgr.Query(ctx, eventlog.QueryFilter{KindFilter: "stt"})
	if err != nil {
		t.Fatalf("Query after same_utterance command failed: %v", err)
	}
	if resSameUtt.TotalCount != 1 || resSameUtt.Entries[0].RawText != "octo clip that" || !strings.Contains(resSameUtt.Entries[0].OutcomeDetail, "Fired: Clip Command") {
		t.Fatalf("expected 1 STT entry with Fired detail for same_utterance, got %+v", resSameUtt.Entries)
	}

	// 7. When unmuted, mid-utterance mute during decode still logs (captured while unmuted).
	eng.text = "back on air"
	eng.onTranscribe = func() {
		sess.SetMicMuted(true)
	}
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "")
	eng.onTranscribe = nil
	sess.SetMicMuted(false)

	resUnmuted, err := logMgr.Query(ctx, eventlog.QueryFilter{KindFilter: "stt"})
	if err != nil {
		t.Fatalf("Query after unmuted speech failed: %v", err)
	}
	if resUnmuted.TotalCount != 2 {
		t.Fatalf("expected 2 STT entries, got %+v", resUnmuted.Entries)
	}

	// 8. IgnoreWakeWord command matching the standalone wake phrase when unmuted still logs its Fired detail.
	if err := sess.UpdateConfig(func(c *config.Config) {
		c.Bot.VoiceCommands = append(c.Bot.VoiceCommands, config.BotVoiceCommandDef{
			ID:             "vc-always-octo",
			Name:           "Always Octo",
			Enabled:        true,
			Phrase:         "octo",
			MatchMode:      "exact",
			IgnoreWakeWord: true,
			ActionID:       "act-clip",
		})
	}); err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}
	eng.text = "octo"
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "")

	resIgnoreWake, err := logMgr.Query(ctx, eventlog.QueryFilter{KindFilter: "stt"})
	if err != nil {
		t.Fatalf("Query after IgnoreWakeWord wake match failed: %v", err)
	}
	if resIgnoreWake.TotalCount != 3 || !strings.Contains(resIgnoreWake.Entries[0].OutcomeDetail, "Fired: Always Octo") {
		t.Fatalf("expected 3 STT entries with latest Fired: Always Octo, got %+v", resIgnoreWake.Entries)
	}
}

var (
	sttPluginWasmOnce  sync.Once
	sttPluginWasmBytes []byte
	sttPluginWasmErr   error
)

func compiledSTTPluginWasmBytes(t *testing.T) []byte {
	t.Helper()
	sttPluginWasmOnce.Do(func() {
		const sttPluginSrc = `package main

import (
	"sync"

	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

type sttTestPlugin struct {
	pluginsdk.BasePlugin
	mu   sync.Mutex
	host *pluginsdk.Host
}

func (p *sttTestPlugin) Manifest() *pluginv1.Manifest {
	return &pluginv1.Manifest{
		Uuid:                 "com.example.teststt",
		Name:                 "TestSTT",
		Version:              "1.0.0",
		Author:               "Test",
		ApiVersion:           &pluginv1.ProtocolVersion{Major: 1, Minor: 5, Patch: 0, MinHostMinor: 5},
		RequiredCapabilities: []string{"core.v1", "events.v1", "stt.v1"},
		SubscribedEvents:     []string{"stt_transcript"},
		Permissions:          &pluginv1.Permissions{ReadEvents: true},
	}
}

func (p *sttTestPlugin) Init(h *pluginsdk.Host) error {
	p.mu.Lock()
	p.host = h
	p.mu.Unlock()
	return nil
}

func (p *sttTestPlugin) OnVoiceTranscript(ev *pluginv1.VoiceTranscriptEvent) error {
	p.mu.Lock()
	h := p.host
	p.mu.Unlock()
	if h != nil && ev != nil {
		h.Logf("stt=%s|%s", ev.GetId(), ev.GetText())
	}
	return nil
}

func init() {
	pluginsdk.Register(&sttTestPlugin{})
}

func main() {}
`
		sttPluginWasmBytes, sttPluginWasmErr = buildTempGoPluginBytes(
			"example.com/teststtplugin",
			sttPluginSrc,
			"teststt.wasm",
			[]string{"build", "-mod=mod", "-buildmode=c-shared"},
			"GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0",
		)
	})
	if sttPluginWasmErr != nil {
		t.Fatalf("build teststt wasm failed: %v", sttPluginWasmErr)
	}
	if len(sttPluginWasmBytes) == 0 {
		t.Fatalf("build teststt wasm produced empty binary")
	}
	return sttPluginWasmBytes
}

func TestSessionSTTDispatchesVoiceTranscriptToSubscribedPlugin(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Go compiler e2e plugin build in -short mode")
	}

	ctx := context.Background()
	memLog, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend failed: %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, memLog)
	defer func() { _ = logMgr.Close() }()

	tmpDir := t.TempDir()
	loc := config.TestLocations(tmpDir)
	pluginDir := filepath.Join(tmpDir, "plugins", "wasm")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	wasmOut := filepath.Join(pluginDir, "teststt.wasm")
	if err := os.WriteFile(wasmOut, compiledSTTPluginWasmBytes(t), 0o644); err != nil {
		t.Fatalf("write teststt.wasm: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	cfg.VoiceSubtitles.Enabled = false
	cfg.SetVoiceDetectionEnabled(true)
	cfg.VoiceDetection.WakeWord = "octo"
	cfg.Bot.Enabled = true
	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{ID: "vc-clip", Name: "Clip Command", Enabled: true, Phrase: "clip that", MatchMode: "exact", ActionID: "act-clip"},
	}
	cfg.Bot.Actions = []config.BotActionDef{{ID: "act-clip", Name: "Clip", Enabled: true}}
	cfg.Logging = config.LoggingConfig{Enabled: true}
	cfg.Logging.SetLogSTT(true)

	fileStore, err := config.NewFileStore(loc)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	if err := fileStore.Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}

	eng := &mockSTTTranscriptWithLatency{text: "hello muted", lang: "en", latency: 25 * time.Millisecond}
	sess := NewSession(cfg, secrets.NewMemoryStore(), fileStore)
	sess.SetEventLogger(logMgr)
	sess.SetSTTModelDir(t.TempDir())
	sess.SetSTTFactories(
		func(_, _ string, _ int, _ bool) (stt.Engine, error) { return eng, nil },
		func(scfg stt.SegmenterConfig) (stt.Segmenter, error) { return &mockSTTSegmenter{cfg: scfg}, nil },
	)
	if err := sess.Start(); err != nil {
		t.Fatalf("sess.Start: %v", err)
	}
	defer func() { _ = sess.Close() }()

	// 0. While offline with default LogSTTWhenOffline=false, unmuted speech must NOT dispatch to plugins or eventlog.
	eng.text = "offline private secret"
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "")
	time.Sleep(100 * time.Millisecond)
	if logs := strings.Join(sess.PluginManager().PluginLogs("com.example.teststt"), "\n"); strings.Contains(logs, "offline private secret") {
		t.Fatalf("unexpected offline plugin STT dispatch in plugin logs:\n%s", logs)
	}
	if resOffline, qErr := logMgr.Query(ctx, eventlog.QueryFilter{KindFilter: "stt"}); qErr != nil || resOffline.TotalCount != 0 {
		t.Fatalf("expected 0 logged STT entries while offline, got %+v (err=%v)", resOffline, qErr)
	}

	// Go live on a streaming platform for live-stream dispatch tests.
	sess.UpdatePlatformStreamState("twitch", "testchan", true)

	// 1. Muted mic must NOT dispatch VoiceTranscriptEvent to plugins.
	eng.text = "hello muted"
	sess.SetMicMuted(true)
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "")

	// 2. Unmuted standalone wake word ("armed" with no fired command) must NOT dispatch.
	sess.SetMicMuted(false)
	eng.text = "octo"
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "")

	// 3. Unmuted normal speech DOES dispatch with the same ID recorded in eventlog.
	eng.text = "awesome stream today"
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "")

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		logs := strings.Join(sess.PluginManager().PluginLogs("com.example.teststt"), "\n")
		if strings.Contains(logs, "awesome stream today") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	logs := strings.Join(sess.PluginManager().PluginLogs("com.example.teststt"), "\n")
	if strings.Contains(logs, "hello muted") || strings.Contains(logs, "|octo") {
		t.Fatalf("unexpected muted or standalone wake-word dispatch in plugin logs:\n%s", logs)
	}
	if !strings.Contains(logs, "awesome stream today") {
		t.Fatalf("expected awesome stream today in plugin logs, got:\n%s", logs)
	}
	res, err := logMgr.Query(ctx, eventlog.QueryFilter{KindFilter: "stt"})
	if err != nil || res.TotalCount != 1 {
		t.Fatalf("expected 1 logged STT entry, got %+v (err=%v)", res, err)
	}
	if !strings.Contains(logs, "stt="+res.Entries[0].ID+"|awesome stream today") {
		t.Fatalf("expected plugin event ID %q to match eventlog ID in logs:\n%s", res.Entries[0].ID, logs)
	}

	// 4. Going offline suppresses again unless LogSTTWhenOffline is enabled (e.g. for testing).
	sess.UpdatePlatformStreamState("twitch", "testchan", false)
	if err := sess.UpdateConfig(func(c *config.Config) {
		c.Logging.LogSTTWhenOffline = true
	}); err != nil {
		t.Fatalf("UpdateConfig(LogSTTWhenOffline=true) failed: %v", err)
	}
	eng.text = "offline test allowed"
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "")

	deadlineOffline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadlineOffline) {
		curLogs := strings.Join(sess.PluginManager().PluginLogs("com.example.teststt"), "\n")
		if strings.Contains(curLogs, "offline test allowed") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	logsAfterOptIn := strings.Join(sess.PluginManager().PluginLogs("com.example.teststt"), "\n")
	if !strings.Contains(logsAfterOptIn, "offline test allowed") {
		t.Fatalf("expected offline test allowed in plugin logs when LogSTTWhenOffline=true, got:\n%s", logsAfterOptIn)
	}
	resAfterOptIn, err := logMgr.Query(ctx, eventlog.QueryFilter{KindFilter: "stt"})
	if err != nil || resAfterOptIn.TotalCount != 2 {
		t.Fatalf("expected 2 logged STT entries after LogSTTWhenOffline=true, got %+v (err=%v)", resAfterOptIn, err)
	}
}

func TestSessionSTTLoggingGatedByLiveStreamAndRedactsDebugLogs(t *testing.T) {
	ctx := context.Background()
	memLog, err := eventlog.NewSQLiteBackend(":memory:")
	if err != nil {
		t.Fatalf("NewSQLiteBackend failed: %v", err)
	}
	logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, memLog)
	defer func() { _ = logMgr.Close() }()

	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() {
		log.SetOutput(origOut)
	})

	cfg := config.DefaultConfig()
	cfg.SetVoiceDetectionEnabled(true)
	cfg.VoiceSubtitles.Enabled = true
	cfg.VoiceSubtitles.SpokenLanguages = []string{"en"}
	cfg.VoiceSubtitles.TargetLanguages = []string{"en"}
	cfg.Logging = config.LoggingConfig{Enabled: true}
	cfg.Logging.SetLogSTT(true)

	const secretPhrase = "top secret offline passphrase alpha"
	eng := &mockSTTTranscriptWithLatency{
		text:    secretPhrase,
		lang:    "en",
		latency: 15 * time.Millisecond,
	}

	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	sess.SetEventLogger(logMgr)
	sess.SetSTTModelDir(t.TempDir())
	sess.SetSTTFactories(
		func(_, _ string, _ int, _ bool) (stt.Engine, error) { return eng, nil },
		func(scfg stt.SegmenterConfig) (stt.Segmenter, error) { return &mockSTTSegmenter{cfg: scfg}, nil },
	)

	if err := sess.Start(); err != nil {
		t.Fatalf("Session.Start() failed: %v", err)
	}
	defer func() { _ = sess.Close() }()

	// 1. Offline + default config: NOT logged to eventlog.db, still visible in RAM RecentVoiceTranscripts, and redacted from debug logs.
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "")
	res1, err := logMgr.Query(ctx, eventlog.QueryFilter{KindFilter: "stt"})
	if err != nil || res1.TotalCount != 0 {
		t.Fatalf("expected 0 STT entries while offline, got %+v (err=%v)", res1, err)
	}
	if recent := sess.RecentVoiceTranscripts(); len(recent) != 1 || recent[0].RawText != secretPhrase {
		t.Fatalf("expected in-memory RecentVoiceTranscripts to retain transcript, got %+v", recent)
	}

	// 2. Go live on Twitch: utterance IS logged to eventlog.db, and debug logs remain redacted.
	sess.UpdatePlatformStreamState("twitch", "streamer", true)
	eng.text = "live stream phrase bravo"
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "")
	res2, err := logMgr.Query(ctx, eventlog.QueryFilter{KindFilter: "stt"})
	if err != nil || res2.TotalCount != 1 || res2.Entries[0].RawText != "live stream phrase bravo" {
		t.Fatalf("expected 1 live STT entry, got %+v (err=%v)", res2, err)
	}

	// 3. Go offline again: subsequent utterance is NOT logged to eventlog.db.
	sess.UpdatePlatformStreamState("twitch", "streamer", false)
	eng.text = "back offline secret charlie"
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "")
	res3, err := logMgr.Query(ctx, eventlog.QueryFilter{KindFilter: "stt"})
	if err != nil || res3.TotalCount != 1 {
		t.Fatalf("expected still 1 STT entry after going offline, got %+v (err=%v)", res3, err)
	}

	// 4. Enable LogSTTWhenOffline: offline utterance IS logged with SessionID == 0.
	if err := sess.UpdateConfig(func(c *config.Config) {
		c.Logging.LogSTTWhenOffline = true
	}); err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}
	eng.text = "offline opt in delta"
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "")
	res4, err := logMgr.Query(ctx, eventlog.QueryFilter{KindFilter: "stt"})
	if err != nil || res4.TotalCount != 2 {
		t.Fatalf("expected 2 STT entries with LogSTTWhenOffline=true, got %+v (err=%v)", res4, err)
	}
	if res4.Entries[0].RawText != "offline opt in delta" || res4.Entries[0].SessionID != 0 {
		t.Fatalf("expected latest offline opt-in entry with SessionID=0, got %+v", res4.Entries[0])
	}

	debugLog := logBuf.String()
	for _, phrase := range []string{secretPhrase, "live stream phrase bravo", "back offline secret charlie", "offline opt in delta"} {
		if strings.Contains(debugLog, phrase) {
			t.Fatalf("expected debug log output to redact spoken text %q, got:\n%s", phrase, debugLog)
		}
	}
}

type mockSTTCoalesceCall struct {
	sampleLen int
}

type mockSTTCoalesceEngine struct {
	mu           sync.Mutex
	handler      func(samples []float32, callIdx int) stt.Transcript
	calls        []mockSTTCoalesceCall
	refinementCh chan struct{}
}

func (m *mockSTTCoalesceEngine) Transcribe(samples []float32, _ int, _ []string) (stt.Transcript, error) {
	m.mu.Lock()
	idx := len(m.calls)
	m.calls = append(m.calls, mockSTTCoalesceCall{sampleLen: len(samples)})
	fn := m.handler
	ch := m.refinementCh
	m.mu.Unlock()

	tr := fn(samples, idx)
	if ch != nil && tr.Text != "" && len(samples) > 0 {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	return tr, nil
}

func (m *mockSTTCoalesceEngine) CallCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.calls)
}

func (m *mockSTTCoalesceEngine) Calls() []mockSTTCoalesceCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]mockSTTCoalesceCall, len(m.calls))
	copy(out, m.calls)
	return out
}

func (m *mockSTTCoalesceEngine) ModelFamily() string            { return stt.ModelWhisperTurbo }
func (m *mockSTTCoalesceEngine) Provider() string               { return "vulkan-test" }
func (m *mockSTTCoalesceEngine) SetIdleTimeout(_ time.Duration) {}
func (m *mockSTTCoalesceEngine) Close() error                   { return nil }

func makeTestPCM(n int, val float32) []float32 {
	out := make([]float32, n)
	for i := range out {
		out[i] = val
	}
	return out
}

func TestSTTLogCoalescerMergeRefineAndBoundaries(t *testing.T) {
	ctx := context.Background()

	t.Run("mid_sentence_thought_delay_merges_and_refines_with_translation", func(t *testing.T) {
		var trCalls atomic.Int32
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Q string `json:"q"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			trCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"translatedText": "ES: " + body.Q,
			})
		}))
		defer ts.Close()

		sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
		if err != nil {
			t.Fatalf("NewSQLiteBackend: %v", err)
		}
		logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlStore)
		defer func() { _ = logMgr.Close() }()
		baseTime := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
		logMgr.SetRetentionPolicy(eventlog.RetentionPolicy{Now: baseTime})

		var (
			liveMu     sync.Mutex
			liveEvents []eventlog.LiveUpdate
		)
		unsubLive := logMgr.Subscribe(func(ev eventlog.LiveUpdate) {
			liveMu.Lock()
			liveEvents = append(liveEvents, ev)
			liveMu.Unlock()
		})
		defer unsubLive()

		cfg := config.DefaultConfig()
		cfg.Logging.Enabled = true
		cfg.Logging.LogSTTWhenOffline = true
		cfg.Translation.Enabled = true
		cfg.Translation.Provider = config.TranslationProviderLibreTranslate
		cfg.Translation.EndpointURL = ts.URL
		cfg.VoiceSubtitles.Enabled = true
		cfg.VoiceSubtitles.SpokenLanguages = []string{"en"}
		cfg.VoiceSubtitles.TargetLanguages = []string{"en", "es"}
		cfg.SetVoiceDetectionEnabled(true)

		var segCfg stt.SegmenterConfig
		eng := &mockSTTCoalesceEngine{
			refinementCh: make(chan struct{}, 8),
			handler: func(samples []float32, idx int) stt.Transcript {
				switch idx {
				case 0:
					return stt.Transcript{
						Text:          "So I was thinking",
						DetectedLang:  "en",
						AudioDuration: 1 * time.Second,
						Latency:       30 * time.Millisecond,
					}
				case 1:
					return stt.Transcript{
						Text:          "we should refactor this",
						DetectedLang:  "en",
						AudioDuration: 1 * time.Second,
						Latency:       35 * time.Millisecond,
					}
				default:
					return stt.Transcript{
						Text:          "So I was thinking we should refactor this.",
						DetectedLang:  "en",
						AudioDuration: 2 * time.Second,
						Latency:       55 * time.Millisecond,
					}
				}
			},
		}

		sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
		sess.SetEventLogger(logMgr)
		sess.SetSTTModelDir(t.TempDir())
		sess.SetSTTFactories(
			func(_, _ string, _ int, _ bool) (stt.Engine, error) { return eng, nil },
			func(scfg stt.SegmenterConfig) (stt.Segmenter, error) {
				segCfg = scfg
				return &mockSTTSegmenter{cfg: scfg}, nil
			},
		)
		trSvc := translate.NewService()
		trSvc.SetHTTPClient(ts.Client())
		sess.SetTranslator(trSvc)

		var subMu sync.Mutex
		var subtitleTexts []string
		sess.SetOnVoiceSubtitle(func(ev ws.SubtitleEvent) {
			if ev.Kind == "subtitle" && !ev.IsPartial {
				subMu.Lock()
				subtitleTexts = append(subtitleTexts, ev.OriginalText)
				subMu.Unlock()
			}
		})

		var clockMu sync.Mutex
		now := baseTime
		sess.sttNowFunc = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		coalescer := sess.ensureSTTLogCoalescer()
		coalescer.settleOverride = 40 * time.Millisecond

		if err := sess.Start(); err != nil {
			t.Fatalf("sess.Start: %v", err)
		}
		defer func() { _ = sess.Close() }()

		// Fragment 1 (1s audio ending at t=0)
		frag1 := makeTestPCM(16000, 0.1)
		segCfg.OnSegment(frag1)
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if eng.CallCount() >= 1 {
				res, _ := logMgr.Query(ctx, eventlog.QueryFilter{ShowSTT: true})
				if res.TotalCount == 1 {
					break
				}
			}
			time.Sleep(10 * time.Millisecond)
		}

		// Fragment 2 after a 3.5s thought delay (audio ends at t+4.5s, segStart = t+3.5s -> silenceGap = 3.5s <= 4.5s)
		clockMu.Lock()
		now = baseTime.Add(4500 * time.Millisecond)
		clockMu.Unlock()
		frag2 := makeTestPCM(16000, 0.2)
		segCfg.OnSegment(frag2)

		// Wait for both immediate merge AND quiet refinement decode (3rd Transcribe call)
		deadline = time.Now().Add(5 * time.Second)
		var refinedRow *eventlog.Entry
		for time.Now().Before(deadline) {
			res, qErr := logMgr.Query(ctx, eventlog.QueryFilter{ShowSTT: true})
			if qErr == nil && res.TotalCount == 1 && strings.Contains(res.Entries[0].OutcomeDetail, "refined") {
				cp := res.Entries[0]
				refinedRow = &cp
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if refinedRow == nil {
			res, _ := logMgr.Query(ctx, eventlog.QueryFilter{ShowSTT: true})
			t.Fatalf("expected 1 refined STT row, got %+v (calls=%+v)", res, eng.Calls())
		}
		if refinedRow.RawText != "So I was thinking we should refactor this." {
			t.Fatalf("unexpected refined RawText: %q", refinedRow.RawText)
		}
		if refinedRow.TranslatedText != "ES: So I was thinking we should refactor this." {
			t.Fatalf("unexpected refined TranslatedText: %q", refinedRow.TranslatedText)
		}
		if !strings.Contains(refinedRow.OutcomeDetail, "2 parts") || !strings.Contains(refinedRow.OutcomeDetail, "refined") {
			t.Fatalf("unexpected OutcomeDetail: %q", refinedRow.OutcomeDetail)
		}

		calls := eng.Calls()
		if len(calls) != 3 || calls[2].sampleLen != len(frag1)+len(frag2) {
			t.Fatalf("expected 3 Transcribe calls with concatenated %d samples on refine, got %+v", len(frag1)+len(frag2), calls)
		}

		// Refinement must NOT broadcast a duplicate subtitle event to /overlay/subtitles
		subMu.Lock()
		gotSubtitles := append([]string(nil), subtitleTexts...)
		subMu.Unlock()
		if len(gotSubtitles) != 2 {
			t.Fatalf("expected only 2 live subtitle broadcasts (no refinement broadcast), got %v", gotSubtitles)
		}

		// Verify Live Tail events: 1 append + at least 2 updates (merge + refinement).
		// Poll briefly because logMgr.Query can observe the committed SQLite row microseconds
		// before Manager.UpdateContent finishes fetching the updated entry and notifying subscribers.
		liveDeadline := time.Now().Add(2 * time.Second)
		var appendCount, updateCount int
		for {
			appendCount, updateCount = 0, 0
			liveMu.Lock()
			for _, ev := range liveEvents {
				switch ev.Kind {
				case eventlog.LiveUpdateAppend:
					appendCount++
				case eventlog.LiveUpdateUpdate:
					updateCount++
				}
			}
			liveMu.Unlock()
			if (appendCount == 1 && updateCount >= 2) || time.Now().After(liveDeadline) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if appendCount != 1 || updateCount < 2 {
			t.Fatalf("expected 1 append and >=2 updates, got append=%d update=%d", appendCount, updateCount)
		}
	})

	t.Run("long_silence_and_single_fragment_no_refine", func(t *testing.T) {
		sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
		if err != nil {
			t.Fatalf("NewSQLiteBackend: %v", err)
		}
		baseTime := time.Date(2026, 12, 11, 13, 0, 0, 0, time.UTC)
		logMgr := eventlog.NewManager(eventlog.RetentionPolicy{Now: baseTime}, sqlStore)
		defer func() { _ = logMgr.Close() }()

		cfg := config.DefaultConfig()
		cfg.Logging.Enabled = true
		cfg.Logging.LogSTTWhenOffline = true
		cfg.VoiceSubtitles.Enabled = false
		cfg.SetVoiceDetectionEnabled(true)

		eng := &mockSTTCoalesceEngine{
			handler: func(_ []float32, idx int) stt.Transcript {
				if idx == 0 {
					return stt.Transcript{Text: "First sentence.", DetectedLang: "en", AudioDuration: time.Second, Latency: 20 * time.Millisecond}
				}
				return stt.Transcript{Text: "Second sentence.", DetectedLang: "en", AudioDuration: time.Second, Latency: 20 * time.Millisecond}
			},
		}

		sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
		sess.SetEventLogger(logMgr)
		sess.SetSTTModelDir(t.TempDir())
		sess.SetSTTFactories(
			func(_, _ string, _ int, _ bool) (stt.Engine, error) { return eng, nil },
			func(scfg stt.SegmenterConfig) (stt.Segmenter, error) { return &mockSTTSegmenter{cfg: scfg}, nil },
		)

		now := baseTime
		sess.sttNowFunc = func() time.Time { return now }
		coalescer := sess.ensureSTTLogCoalescer()
		coalescer.settleOverride = 30 * time.Millisecond

		if err := sess.Start(); err != nil {
			t.Fatalf("sess.Start: %v", err)
		}
		defer func() { _ = sess.Close() }()

		sess.processUtteranceSamplesWithID(makeTestPCM(16000, 0.1), "")
		// 3.0s silence gap after terminal period (> 2.5s complete gap) -> separate row, NO refinement for 1-fragment first row
		now = baseTime.Add(4 * time.Second)
		sess.processUtteranceSamplesWithID(makeTestPCM(16000, 0.1), "")
		time.Sleep(80 * time.Millisecond)

		res, err := logMgr.Query(ctx, eventlog.QueryFilter{ShowSTT: true})
		if err != nil || res.TotalCount != 2 {
			t.Fatalf("expected 2 separate STT rows, got %+v (err=%v)", res, err)
		}
		if eng.CallCount() != 2 {
			t.Fatalf("expected 0 refinement decodes for single-fragment utterances (2 total calls), got %d", eng.CallCount())
		}
	})

	t.Run("audio_cap_splits_and_refines_sealed_row", func(t *testing.T) {
		sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
		if err != nil {
			t.Fatalf("NewSQLiteBackend: %v", err)
		}
		baseTime := time.Date(2026, 12, 11, 14, 0, 0, 0, time.UTC)
		logMgr := eventlog.NewManager(eventlog.RetentionPolicy{Now: baseTime}, sqlStore)
		defer func() { _ = logMgr.Close() }()

		cfg := config.DefaultConfig()
		cfg.Logging.Enabled = true
		cfg.Logging.LogSTTWhenOffline = true
		cfg.VoiceSubtitles.Enabled = false
		cfg.SetVoiceDetectionEnabled(true)

		var segCfg stt.SegmenterConfig
		eng := &mockSTTCoalesceEngine{
			handler: func(samples []float32, idx int) stt.Transcript {
				switch idx {
				case 0:
					return stt.Transcript{Text: "Part one", DetectedLang: "en", AudioDuration: 15 * time.Second, Latency: 20 * time.Millisecond}
				case 1:
					return stt.Transcript{Text: "part two", DetectedLang: "en", AudioDuration: 5 * time.Second, Latency: 20 * time.Millisecond}
				case 2:
					return stt.Transcript{Text: "part three", DetectedLang: "en", AudioDuration: 10 * time.Second, Latency: 20 * time.Millisecond}
				default:
					return stt.Transcript{Text: "Part one, part two.", DetectedLang: "en", AudioDuration: 20 * time.Second, Latency: 30 * time.Millisecond}
				}
			},
		}

		sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
		sess.SetEventLogger(logMgr)
		sess.SetSTTModelDir(t.TempDir())
		sess.SetSTTFactories(
			func(_, _ string, _ int, _ bool) (stt.Engine, error) { return eng, nil },
			func(scfg stt.SegmenterConfig) (stt.Segmenter, error) {
				segCfg = scfg
				return &mockSTTSegmenter{cfg: scfg}, nil
			},
		)

		var clockMu sync.Mutex
		now := baseTime
		sess.sttNowFunc = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}

		if err := sess.Start(); err != nil {
			t.Fatalf("sess.Start: %v", err)
		}
		defer func() { _ = sess.Close() }()

		// 15s + 5s = 20s (merges); then +10s = 30s (> 28s cap -> splits & seals first row for refinement)
		segCfg.OnSegment(makeTestPCM(15*stt.DefaultSampleRate, 0.1))
		clockMu.Lock()
		now = baseTime.Add(5500 * time.Millisecond)
		clockMu.Unlock()
		segCfg.OnSegment(makeTestPCM(5*stt.DefaultSampleRate, 0.1))
		clockMu.Lock()
		now = baseTime.Add(16000 * time.Millisecond)
		clockMu.Unlock()
		segCfg.OnSegment(makeTestPCM(10*stt.DefaultSampleRate, 0.1))

		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			res, _ := logMgr.Query(ctx, eventlog.QueryFilter{ShowSTT: true})
			if res.TotalCount == 2 && strings.Contains(res.Entries[1].OutcomeDetail, "refined") {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		res, err := logMgr.Query(ctx, eventlog.QueryFilter{ShowSTT: true})
		if err != nil || res.TotalCount != 2 {
			t.Fatalf("expected 2 rows after audio cap split, got %+v (err=%v)", res, err)
		}
		if res.Entries[0].RawText != "part three" || res.Entries[1].RawText != "Part one, part two." {
			t.Fatalf("unexpected rows after cap split + refine: newest=%q older=%q", res.Entries[0].RawText, res.Entries[1].RawText)
		}
	})

	t.Run("voice_command_seals_prior_thought_and_starts_fresh", func(t *testing.T) {
		sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
		if err != nil {
			t.Fatalf("NewSQLiteBackend: %v", err)
		}
		baseTime := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
		logMgr := eventlog.NewManager(eventlog.RetentionPolicy{Now: baseTime}, sqlStore)
		defer func() { _ = logMgr.Close() }()

		cfg := config.DefaultConfig()
		cfg.Logging.Enabled = true
		cfg.Logging.LogSTTWhenOffline = true
		cfg.VoiceSubtitles.Enabled = false
		cfg.SetVoiceDetectionEnabled(true)
		cfg.Bot.Enabled = true
		cfg.Bot.Actions = []config.BotActionDef{{ID: "a1", Name: "Clip", Enabled: true}}
		cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{{ID: "vc1", Name: "Clip Cmd", Enabled: true, Phrase: "clip that", MatchMode: "contains", ActionID: "a1"}}

		eng := &mockSTTCoalesceEngine{
			handler: func(_ []float32, idx int) stt.Transcript {
				switch idx {
				case 0:
					return stt.Transcript{Text: "before command", DetectedLang: "en", AudioDuration: time.Second, Latency: 20 * time.Millisecond}
				case 1:
					return stt.Transcript{Text: "clip that", DetectedLang: "en", AudioDuration: time.Second, Latency: 20 * time.Millisecond}
				default:
					return stt.Transcript{Text: "after command", DetectedLang: "en", AudioDuration: time.Second, Latency: 20 * time.Millisecond}
				}
			},
		}

		sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
		sess.SetEventLogger(logMgr)
		sess.SetSTTModelDir(t.TempDir())
		sess.SetSTTFactories(
			func(_, _ string, _ int, _ bool) (stt.Engine, error) { return eng, nil },
			func(scfg stt.SegmenterConfig) (stt.Segmenter, error) { return &mockSTTSegmenter{cfg: scfg}, nil },
		)

		now := baseTime
		sess.sttNowFunc = func() time.Time { return now }

		if err := sess.Start(); err != nil {
			t.Fatalf("sess.Start: %v", err)
		}
		defer func() { _ = sess.Close() }()

		sess.processUtteranceSamplesWithID(makeTestPCM(16000, 0.1), "")
		now = baseTime.Add(1200 * time.Millisecond)
		sess.processUtteranceSamplesWithID(makeTestPCM(16000, 0.1), "")
		now = baseTime.Add(2400 * time.Millisecond)
		sess.processUtteranceSamplesWithID(makeTestPCM(16000, 0.1), "")

		res, err := logMgr.Query(ctx, eventlog.QueryFilter{ShowSTT: true})
		if err != nil || res.TotalCount != 3 {
			t.Fatalf("expected 3 distinct entries across voice command boundary, got %+v (err=%v)", res, err)
		}
		if res.Entries[0].RawText != "after command" || res.Entries[1].RawText != "clip that" || res.Entries[2].RawText != "before command" {
			t.Fatalf("unexpected entry texts: %+v", res.Entries)
		}
	})

	t.Run("slow_cpu_guard_skips_refinement", func(t *testing.T) {
		sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
		if err != nil {
			t.Fatalf("NewSQLiteBackend: %v", err)
		}
		baseTime := time.Date(2026, 12, 11, 16, 0, 0, 0, time.UTC)
		logMgr := eventlog.NewManager(eventlog.RetentionPolicy{Now: baseTime}, sqlStore)
		defer func() { _ = logMgr.Close() }()

		cfg := config.DefaultConfig()
		cfg.Logging.Enabled = true
		cfg.Logging.LogSTTWhenOffline = true
		cfg.VoiceSubtitles.Enabled = false
		cfg.SetVoiceDetectionEnabled(true)

		var segCfg stt.SegmenterConfig
		eng := &mockSTTCoalesceEngine{
			handler: func(_ []float32, idx int) stt.Transcript {
				if idx == 0 {
					return stt.Transcript{Text: "Slow CPU part one", DetectedLang: "en", AudioDuration: time.Second, Latency: 1800 * time.Millisecond}
				}
				return stt.Transcript{Text: "part two", DetectedLang: "en", AudioDuration: time.Second, Latency: 1800 * time.Millisecond}
			},
		}

		sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
		sess.SetEventLogger(logMgr)
		sess.SetSTTModelDir(t.TempDir())
		sess.SetSTTFactories(
			func(_, _ string, _ int, _ bool) (stt.Engine, error) { return eng, nil },
			func(scfg stt.SegmenterConfig) (stt.Segmenter, error) {
				segCfg = scfg
				return &mockSTTSegmenter{cfg: scfg}, nil
			},
		)

		var clockMu sync.Mutex
		now := baseTime
		sess.sttNowFunc = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		coalescer := sess.ensureSTTLogCoalescer()
		coalescer.settleOverride = 25 * time.Millisecond

		if err := sess.Start(); err != nil {
			t.Fatalf("sess.Start: %v", err)
		}
		defer func() { _ = sess.Close() }()

		segCfg.OnSegment(makeTestPCM(16000, 0.1))
		clockMu.Lock()
		now = baseTime.Add(1500 * time.Millisecond)
		clockMu.Unlock()
		segCfg.OnSegment(makeTestPCM(16000, 0.1))

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			res, _ := logMgr.Query(ctx, eventlog.QueryFilter{ShowSTT: true})
			if res.TotalCount == 1 && res.Entries[0].RawText == "Slow CPU part one part two" {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		time.Sleep(80 * time.Millisecond)

		if eng.CallCount() != 2 {
			t.Fatalf("expected slow-CPU guard to skip refinement (2 calls total), got %d", eng.CallCount())
		}
		res, _ := logMgr.Query(ctx, eventlog.QueryFilter{ShowSTT: true})
		if res.TotalCount != 1 || res.Entries[0].RawText != "Slow CPU part one part two" || strings.Contains(res.Entries[0].OutcomeDetail, "refined") {
			t.Fatalf("expected unrefined merged row preserved, got %+v", res.Entries)
		}
	})

	t.Run("truncation_hallucination_guard_preserves_merged_text", func(t *testing.T) {
		sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
		if err != nil {
			t.Fatalf("NewSQLiteBackend: %v", err)
		}
		baseTime := time.Date(2026, 12, 11, 17, 0, 0, 0, time.UTC)
		logMgr := eventlog.NewManager(eventlog.RetentionPolicy{Now: baseTime}, sqlStore)
		defer func() { _ = logMgr.Close() }()

		cfg := config.DefaultConfig()
		cfg.Logging.Enabled = true
		cfg.Logging.LogSTTWhenOffline = true
		cfg.VoiceSubtitles.Enabled = false
		cfg.SetVoiceDetectionEnabled(true)

		var segCfg stt.SegmenterConfig
		eng := &mockSTTCoalesceEngine{
			handler: func(_ []float32, idx int) stt.Transcript {
				switch idx {
				case 0:
					return stt.Transcript{Text: "This is a fairly long first fragment", DetectedLang: "en", AudioDuration: time.Second, Latency: 20 * time.Millisecond}
				case 1:
					return stt.Transcript{Text: "and this continues the exact same thought", DetectedLang: "en", AudioDuration: time.Second, Latency: 20 * time.Millisecond}
				default:
					return stt.Transcript{Text: "Yeah.", DetectedLang: "en", AudioDuration: 2 * time.Second, Latency: 25 * time.Millisecond}
				}
			},
		}

		sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
		sess.SetEventLogger(logMgr)
		sess.SetSTTModelDir(t.TempDir())
		sess.SetSTTFactories(
			func(_, _ string, _ int, _ bool) (stt.Engine, error) { return eng, nil },
			func(scfg stt.SegmenterConfig) (stt.Segmenter, error) {
				segCfg = scfg
				return &mockSTTSegmenter{cfg: scfg}, nil
			},
		)

		var clockMu sync.Mutex
		now := baseTime
		sess.sttNowFunc = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		coalescer := sess.ensureSTTLogCoalescer()
		coalescer.settleOverride = 25 * time.Millisecond

		if err := sess.Start(); err != nil {
			t.Fatalf("sess.Start: %v", err)
		}
		defer func() { _ = sess.Close() }()

		segCfg.OnSegment(makeTestPCM(16000, 0.1))
		clockMu.Lock()
		now = baseTime.Add(1500 * time.Millisecond)
		clockMu.Unlock()
		segCfg.OnSegment(makeTestPCM(16000, 0.1))

		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) && eng.CallCount() < 3 {
			time.Sleep(15 * time.Millisecond)
		}
		time.Sleep(40 * time.Millisecond)

		res, _ := logMgr.Query(ctx, eventlog.QueryFilter{ShowSTT: true})
		want := "This is a fairly long first fragment and this continues the exact same thought"
		if res.TotalCount != 1 || res.Entries[0].RawText != want || strings.Contains(res.Entries[0].OutcomeDetail, "refined") {
			t.Fatalf("expected hallucination truncation guard to keep %q, got %+v", want, res.Entries)
		}
	})

	t.Run("clear_and_close_cancel_pending_timers_cleanly", func(t *testing.T) {
		sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
		if err != nil {
			t.Fatalf("NewSQLiteBackend: %v", err)
		}
		logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, sqlStore)
		defer func() { _ = logMgr.Close() }()

		cfg := config.DefaultConfig()
		cfg.Logging.Enabled = true
		cfg.Logging.LogSTTWhenOffline = true
		cfg.VoiceSubtitles.Enabled = false
		cfg.SetVoiceDetectionEnabled(true)

		eng := &mockSTTCoalesceEngine{
			handler: func(_ []float32, _ int) stt.Transcript {
				return stt.Transcript{Text: "pending thought", DetectedLang: "en", AudioDuration: time.Second, Latency: 20 * time.Millisecond}
			},
		}

		sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
		sess.SetEventLogger(logMgr)
		sess.SetSTTModelDir(t.TempDir())
		sess.SetSTTFactories(
			func(_, _ string, _ int, _ bool) (stt.Engine, error) { return eng, nil },
			func(scfg stt.SegmenterConfig) (stt.Segmenter, error) { return &mockSTTSegmenter{cfg: scfg}, nil },
		)

		if err := sess.Start(); err != nil {
			t.Fatalf("sess.Start: %v", err)
		}
		sess.processUtteranceSamplesWithID(makeTestPCM(16000, 0.1), "")
		sess.processUtteranceSamplesWithID(makeTestPCM(16000, 0.1), "")

		sess.ClearVoiceSubtitles()
		if err := sess.Close(); err != nil {
			t.Fatalf("sess.Close: %v", err)
		}
	})
}

type failingAppendBackend struct {
	eventlog.Backend
	failNextAppend atomic.Bool
}

func (b *failingAppendBackend) Append(ctx context.Context, entry *eventlog.Entry) error {
	if b.failNextAppend.Swap(false) {
		return errors.New("transient append error")
	}
	return b.Backend.Append(ctx, entry)
}

func TestSTTLogCoalescerReviewHardening(t *testing.T) {
	ctx := context.Background()

	t.Run("transient_append_failure_recovers_next_fragment_via_fresh_insert", func(t *testing.T) {
		sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
		if err != nil {
			t.Fatalf("NewSQLiteBackend: %v", err)
		}
		wrapBackend := &failingAppendBackend{Backend: sqlStore}
		wrapBackend.failNextAppend.Store(true)
		logMgr := eventlog.NewManager(eventlog.RetentionPolicy{}, wrapBackend)
		defer func() { _ = logMgr.Close() }()

		c := newSTTLogCoalescer(nil, nil)
		base := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

		// First Append fails transiently; active must be cleared instead of remaining as a dangling merge target.
		c.Record(sttLogRecordParams{
			elog:       logMgr,
			eventID:    "stt-fail-1",
			sessionID:  1,
			eval:       bot.VoiceTranscriptEvent{Timestamp: base, RawText: "first failed", DetectedLang: "en", DecodeMs: 20},
			samples:    makeTestPCM(16000, 0.1),
			audioDur:   time.Second,
			capturedAt: base,
		})

		// Second fragment arrives within merge window; must insert a fresh row rather than calling UpdateContent on stt-fail-1.
		c.Record(sttLogRecordParams{
			elog:       logMgr,
			eventID:    "stt-ok-2",
			sessionID:  1,
			eval:       bot.VoiceTranscriptEvent{Timestamp: base.Add(1500 * time.Millisecond), RawText: "second recovered", DetectedLang: "en", DecodeMs: 20},
			samples:    makeTestPCM(16000, 0.1),
			audioDur:   time.Second,
			capturedAt: base.Add(1500 * time.Millisecond),
		})

		res, err := logMgr.Query(ctx, eventlog.QueryFilter{ShowSTT: true, KindFilter: "stt"})
		if err != nil || res.TotalCount != 1 {
			t.Fatalf("expected 1 recovered STT row after initial Append failure, got %+v (err=%v)", res, err)
		}
		if res.Entries[0].ID != "stt-ok-2" || res.Entries[0].RawText != "second recovered" {
			t.Fatalf("unexpected recovered row: %+v", res.Entries[0])
		}
	})

	t.Run("settle_timer_defers_while_sttTranscribing_is_active", func(t *testing.T) {
		sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
		if err != nil {
			t.Fatalf("NewSQLiteBackend: %v", err)
		}
		base := time.Date(2026, 12, 12, 11, 0, 0, 0, time.UTC)
		logMgr := eventlog.NewManager(eventlog.RetentionPolicy{Now: base}, sqlStore)
		defer func() { _ = logMgr.Close() }()

		cfg := config.DefaultConfig()
		cfg.Logging.Enabled = true
		cfg.Logging.LogSTTWhenOffline = true
		cfg.VoiceSubtitles.Enabled = false
		cfg.SetVoiceDetectionEnabled(true)

		sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
		sess.SetEventLogger(logMgr)
		defer func() { _ = sess.Close() }()

		c := sess.ensureSTTLogCoalescer()
		c.settleOverride = 25 * time.Millisecond
		c.speakingRetryDelay = 25 * time.Millisecond

		c.Record(sttLogRecordParams{
			elog:       logMgr,
			eventID:    "stt-busy-1",
			sessionID:  2,
			eval:       bot.VoiceTranscriptEvent{Timestamp: base, RawText: "part one", DetectedLang: "en", DecodeMs: 20},
			samples:    makeTestPCM(16000, 0.1),
			audioDur:   time.Second,
			capturedAt: base,
		})

		// Simulate fragment 3 decoding in flight while VAD speaking=false
		sess.sttTranscribing.Store(true)
		c.Record(sttLogRecordParams{
			elog:       logMgr,
			eventID:    "stt-busy-2",
			sessionID:  2,
			eval:       bot.VoiceTranscriptEvent{Timestamp: base.Add(1200 * time.Millisecond), RawText: "part two", DetectedLang: "en", DecodeMs: 20},
			samples:    makeTestPCM(16000, 0.1),
			audioDur:   time.Second,
			capturedAt: base.Add(1200 * time.Millisecond),
		})

		// Wait past settleOverride while sttTranscribing stays true -> active must remain open
		time.Sleep(80 * time.Millisecond)
		c.mu.Lock()
		stillOpen := c.active != nil && c.active.entryID == "stt-busy-1"
		c.mu.Unlock()
		if !stillOpen {
			t.Fatal("expected settle timer to defer sealing while sttTranscribing=true")
		}

		// Record fragment 3 and clear sttTranscribing -> merges into same stt-busy-1 row
		sess.sttTranscribing.Store(false)
		c.Record(sttLogRecordParams{
			elog:       logMgr,
			eventID:    "stt-busy-3",
			sessionID:  2,
			eval:       bot.VoiceTranscriptEvent{Timestamp: base.Add(2400 * time.Millisecond), RawText: "part three.", DetectedLang: "en", DecodeMs: 20},
			samples:    makeTestPCM(16000, 0.1),
			audioDur:   time.Second,
			capturedAt: base.Add(2400 * time.Millisecond),
		})

		res, err := logMgr.Query(ctx, eventlog.QueryFilter{ShowSTT: true, KindFilter: "stt"})
		if err != nil || res.TotalCount != 1 {
			t.Fatalf("expected 1 merged STT row after deferred settle, got %+v (err=%v)", res, err)
		}
		if res.Entries[0].RawText != "part one part two part three." {
			t.Fatalf("unexpected merged RawText: %q", res.Entries[0].RawText)
		}
	})

	t.Run("compact_historical_seals_live_coalescer_deterministically", func(t *testing.T) {
		sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
		if err != nil {
			t.Fatalf("NewSQLiteBackend: %v", err)
		}
		base := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
		logMgr := eventlog.NewManager(eventlog.RetentionPolicy{Now: base}, sqlStore)
		defer func() { _ = logMgr.Close() }()

		for i, txt := range []string{"Old fragment", "continues cleanly."} {
			_ = logMgr.Append(ctx, &eventlog.Entry{
				ID:            "old-" + string(rune('1'+i)),
				SessionID:     3,
				CreatedAt:     base.Add(time.Duration(i*1500) * time.Millisecond),
				UpdatedAt:     base.Add(time.Duration(i*1500) * time.Millisecond),
				Platform:      "stt",
				Kind:          "stt",
				RawText:       txt,
				SourceLang:    "en",
				Outcome:       eventlog.OutcomeSTT,
				OutcomeDetail: "en • 40ms",
			})
		}

		cfg := config.DefaultConfig()
		cfg.Logging.Enabled = true
		cfg.Logging.LogSTTWhenOffline = true
		cfg.VoiceSubtitles.Enabled = false
		cfg.SetVoiceDetectionEnabled(true)

		sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
		sess.SetEventLogger(logMgr)
		defer func() { _ = sess.Close() }()

		c := sess.ensureSTTLogCoalescer()
		tLive := base.Add(10 * time.Second)
		c.Record(sttLogRecordParams{
			elog:       logMgr,
			eventID:    "live-det-1",
			sessionID:  3,
			eval:       bot.VoiceTranscriptEvent{Timestamp: tLive, RawText: "live one", DetectedLang: "en", DecodeMs: 20},
			samples:    makeTestPCM(16000, 0.1),
			audioDur:   time.Second,
			capturedAt: tLive,
		})

		compacted, err := sess.CompactHistoricalSTTLogs(ctx, false)
		if err != nil {
			t.Fatalf("CompactHistoricalSTTLogs: %v", err)
		}
		if compacted.RowsRemoved != 1 {
			t.Fatalf("expected 1 historical row removed, got %+v", compacted)
		}

		// Compaction sealed live-det-1, so live-det-2 must append cleanly as its own preserved row.
		c.Record(sttLogRecordParams{
			elog:       logMgr,
			eventID:    "live-det-2",
			sessionID:  3,
			eval:       bot.VoiceTranscriptEvent{Timestamp: tLive.Add(1200 * time.Millisecond), RawText: "live two.", DetectedLang: "en", DecodeMs: 20},
			samples:    makeTestPCM(16000, 0.1),
			audioDur:   time.Second,
			capturedAt: tLive.Add(1200 * time.Millisecond),
		})

		res, err := logMgr.Query(ctx, eventlog.QueryFilter{ShowSTT: true, KindFilter: "stt", Limit: 20})
		if err != nil {
			t.Fatalf("Query failed: %v", err)
		}
		var hasLive1, hasLive2, hasOld1, hasOld2 bool
		for _, e := range res.Entries {
			if e.ID == "old-1" && e.RawText == "Old fragment continues cleanly." {
				hasOld1 = true
			}
			if e.ID == "old-2" {
				hasOld2 = true
			}
			if e.ID == "live-det-1" && e.RawText == "live one" {
				hasLive1 = true
			}
			if e.ID == "live-det-2" && e.RawText == "live two." {
				hasLive2 = true
			}
		}
		if !hasOld1 || hasOld2 || !hasLive1 || !hasLive2 {
			t.Fatalf("expected compacted historical row and both live fragments in separate rows, got %+v", res.Entries)
		}
	})

	t.Run("compact_historical_serializes_with_live_coalescer_under_race", func(t *testing.T) {
		sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
		if err != nil {
			t.Fatalf("NewSQLiteBackend: %v", err)
		}
		base := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
		logMgr := eventlog.NewManager(eventlog.RetentionPolicy{Now: base}, sqlStore)
		defer func() { _ = logMgr.Close() }()

		for i, txt := range []string{"Old fragment", "continues cleanly."} {
			_ = logMgr.Append(ctx, &eventlog.Entry{
				ID:            "old-" + string(rune('1'+i)),
				SessionID:     3,
				CreatedAt:     base.Add(time.Duration(i*1500) * time.Millisecond),
				UpdatedAt:     base.Add(time.Duration(i*1500) * time.Millisecond),
				Platform:      "stt",
				Kind:          "stt",
				RawText:       txt,
				SourceLang:    "en",
				Outcome:       eventlog.OutcomeSTT,
				OutcomeDetail: "en • 40ms",
			})
		}

		cfg := config.DefaultConfig()
		cfg.Logging.Enabled = true
		cfg.Logging.LogSTTWhenOffline = true
		cfg.VoiceSubtitles.Enabled = false
		cfg.SetVoiceDetectionEnabled(true)

		sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
		sess.SetEventLogger(logMgr)
		defer func() { _ = sess.Close() }()

		c := sess.ensureSTTLogCoalescer()
		startBarrier := make(chan struct{})
		var (
			wg         sync.WaitGroup
			compactErr error
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-startBarrier
			_, compactErr = sess.CompactHistoricalSTTLogs(ctx, false)
		}()
		go func() {
			defer wg.Done()
			<-startBarrier
			tLive := base.Add(10 * time.Second)
			c.Record(sttLogRecordParams{
				elog:       logMgr,
				eventID:    "live-1",
				sessionID:  3,
				eval:       bot.VoiceTranscriptEvent{Timestamp: tLive, RawText: "live one", DetectedLang: "en", DecodeMs: 20},
				samples:    makeTestPCM(16000, 0.1),
				audioDur:   time.Second,
				capturedAt: tLive,
			})
			c.Record(sttLogRecordParams{
				elog:       logMgr,
				eventID:    "live-2",
				sessionID:  3,
				eval:       bot.VoiceTranscriptEvent{Timestamp: tLive.Add(1200 * time.Millisecond), RawText: "live two.", DetectedLang: "en", DecodeMs: 20},
				samples:    makeTestPCM(16000, 0.1),
				audioDur:   time.Second,
				capturedAt: tLive.Add(1200 * time.Millisecond),
			})
		}()
		close(startBarrier)
		wg.Wait()

		if compactErr != nil {
			t.Fatalf("CompactHistoricalSTTLogs failed under concurrency: %v", compactErr)
		}

		res, err := logMgr.Query(ctx, eventlog.QueryFilter{ShowSTT: true, KindFilter: "stt", Limit: 20})
		if err != nil {
			t.Fatalf("Query failed: %v", err)
		}
		var sawLiveOne, sawLiveTwo, sawOldOne, sawOldTwo bool
		for _, e := range res.Entries {
			if e.ID == "old-1" && strings.Contains(e.RawText, "Old fragment") {
				sawOldOne = true
			}
			if e.ID == "old-2" {
				sawOldTwo = true
			}
			if strings.Contains(e.RawText, "live one") {
				sawLiveOne = true
			}
			if strings.Contains(e.RawText, "live two.") {
				sawLiveTwo = true
			}
		}
		if !sawOldOne || sawOldTwo {
			t.Fatalf("expected historical old-2 absorbed into old-1, got %+v", res.Entries)
		}
		if !sawLiveOne || !sawLiveTwo {
			t.Fatalf("expected both live fragments preserved regardless of interleaving, got %+v", res.Entries)
		}
	})

	t.Run("restore_backup_invalidates_coalescer_merge_target", func(t *testing.T) {
		tmpDir := t.TempDir()
		dbPath := filepath.Join(tmpDir, "events.db")
		sqlStore, err := eventlog.NewSQLiteBackend(dbPath)
		if err != nil {
			t.Fatalf("NewSQLiteBackend: %v", err)
		}
		base := time.Date(2026, 12, 12, 13, 0, 0, 0, time.UTC)
		logMgr := eventlog.NewManager(eventlog.RetentionPolicy{Now: base}, sqlStore)
		defer func() { _ = logMgr.Close() }()

		if err := logMgr.Append(ctx, &eventlog.Entry{
			ID:            "baseline-1",
			SessionID:     5,
			CreatedAt:     base,
			UpdatedAt:     base,
			Platform:      "stt",
			Kind:          "stt",
			RawText:       "Baseline entry.",
			SourceLang:    "en",
			Outcome:       eventlog.OutcomeSTT,
			OutcomeDetail: "en • 30ms",
		}); err != nil {
			t.Fatalf("Append baseline: %v", err)
		}

		snapPath := filepath.Join(tmpDir, "pre-live.db")
		snapFile, err := os.Create(snapPath)
		if err != nil {
			t.Fatalf("create snapshot file: %v", err)
		}
		if err := sqlStore.WriteSnapshot(snapFile); err != nil {
			_ = snapFile.Close()
			t.Fatalf("WriteSnapshot: %v", err)
		}
		_ = snapFile.Close()

		cfg := config.DefaultConfig()
		cfg.Logging.Enabled = true
		cfg.Logging.LogSTTWhenOffline = true
		cfg.VoiceSubtitles.Enabled = false
		cfg.SetVoiceDetectionEnabled(true)

		sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
		sess.SetEventLogger(logMgr)
		defer func() { _ = sess.Close() }()

		c := sess.ensureSTTLogCoalescer()
		tLive := base.Add(20 * time.Second)
		c.Record(sttLogRecordParams{
			elog:       logMgr,
			eventID:    "pre-restore-1",
			sessionID:  5,
			eval:       bot.VoiceTranscriptEvent{Timestamp: tLive, RawText: "before restore", DetectedLang: "en", DecodeMs: 20},
			samples:    makeTestPCM(16000, 0.1),
			audioDur:   time.Second,
			capturedAt: tLive,
		})

		if err := logMgr.RestoreBackup(snapPath); err != nil {
			t.Fatalf("RestoreBackup: %v", err)
		}

		// Record another fragment right within the merge gap: must append cleanly rather than failing
		// by updating the vanished pre-restore-1 row ID.
		c.Record(sttLogRecordParams{
			elog:       logMgr,
			eventID:    "post-restore-2",
			sessionID:  5,
			eval:       bot.VoiceTranscriptEvent{Timestamp: tLive.Add(1200 * time.Millisecond), RawText: "after restore.", DetectedLang: "en", DecodeMs: 20},
			samples:    makeTestPCM(16000, 0.1),
			audioDur:   time.Second,
			capturedAt: tLive.Add(1200 * time.Millisecond),
		})

		res, err := logMgr.Query(ctx, eventlog.QueryFilter{ShowSTT: true, KindFilter: "stt", Limit: 20})
		if err != nil || res.TotalCount != 2 {
			t.Fatalf("expected baseline + post-restore-2 entries (2 rows), got %+v (err=%v)", res, err)
		}
		var sawBaseline, sawPost bool
		for _, e := range res.Entries {
			if e.ID == "baseline-1" {
				sawBaseline = true
			}
			if e.ID == "post-restore-2" && e.RawText == "after restore." {
				sawPost = true
			}
		}
		if !sawBaseline || !sawPost {
			t.Fatalf("expected baseline-1 and post-restore-2 preserved, got %+v", res.Entries)
		}
	})

	t.Run("overlay_update_respects_preset_ShowSTT_filter", func(t *testing.T) {
		sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
		if err != nil {
			t.Fatalf("NewSQLiteBackend: %v", err)
		}
		base := time.Date(2026, 12, 12, 14, 0, 0, 0, time.UTC)
		logMgr := eventlog.NewManager(eventlog.RetentionPolicy{Now: base}, sqlStore)
		defer func() { _ = logMgr.Close() }()

		cfg := config.DefaultConfig()
		cfg.Logging.Enabled = true
		cfg.Logging.LiveLogs = []config.LiveLogPreset{
			{ID: "chat-only", Name: "Chat Only", SessionMode: "all", Platform: "All Platforms", EventType: "All Types", Outcome: "All Statuses", ShowSTT: false},
			{ID: "with-stt", Name: "With STT", SessionMode: "all", Platform: "All Platforms", EventType: "All Types", Outcome: "All Statuses", ShowSTT: true},
		}

		sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
		sess.SetEventLogger(logMgr)
		defer func() { _ = sess.Close() }()

		var (
			mu          sync.Mutex
			chatEvents  []ws.OverlayStreamEvent
			sttEvents   []ws.OverlayStreamEvent
		)
		unsubChat := sess.SubscribeOverlayChat("chat-only", func(ev ws.OverlayStreamEvent) {
			mu.Lock()
			chatEvents = append(chatEvents, ev)
			mu.Unlock()
		})
		defer unsubChat()
		unsubSTT := sess.SubscribeOverlayChat("with-stt", func(ev ws.OverlayStreamEvent) {
			mu.Lock()
			sttEvents = append(sttEvents, ev)
			mu.Unlock()
		})
		defer unsubSTT()

		if err := logMgr.Append(ctx, &eventlog.Entry{
			ID:        "overlay-stt-1",
			SessionID: 1,
			CreatedAt: base,
			UpdatedAt: base,
			Platform:  "stt",
			Kind:      "stt",
			RawText:   "first chunk",
			Outcome:   eventlog.OutcomeSTT,
		}); err != nil {
			t.Fatalf("Append: %v", err)
		}
		if err := logMgr.UpdateContent(ctx, "overlay-stt-1", eventlog.ContentUpdate{
			RawText:   "first chunk second chunk.",
			UpdatedAt: base.Add(time.Second),
		}); err != nil {
			t.Fatalf("UpdateContent: %v", err)
		}

		mu.Lock()
		gotChat := len(chatEvents)
		gotSTT := len(sttEvents)
		mu.Unlock()
		if gotChat != 0 {
			t.Fatalf("expected ShowSTT=false preset to receive 0 events, got %d (%+v)", gotChat, chatEvents)
		}
		if gotSTT != 2 || sttEvents[1].Kind != string(eventlog.LiveUpdateUpdate) {
			t.Fatalf("expected ShowSTT=true preset to receive append + update events, got %+v", sttEvents)
		}
	})

	t.Run("refine_worker_skips_commit_after_stopCh_closed", func(t *testing.T) {
		sqlStore, err := eventlog.NewSQLiteBackend(":memory:")
		if err != nil {
			t.Fatalf("NewSQLiteBackend: %v", err)
		}
		base := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)
		logMgr := eventlog.NewManager(eventlog.RetentionPolicy{Now: base}, sqlStore)
		defer func() { _ = logMgr.Close() }()

		if err := logMgr.Append(ctx, &eventlog.Entry{
			ID:             "refine-stop-1",
			SessionID:      1,
			CreatedAt:      base,
			UpdatedAt:      base,
			Platform:       "stt",
			Kind:           "stt",
			RawText:        "initial merged text",
			TranslatedText: "initial translation",
			SourceLang:     "en",
			Outcome:        eventlog.OutcomeSTT,
			OutcomeDetail:  "en • 40ms • 2 parts",
		}); err != nil {
			t.Fatalf("Append: %v", err)
		}

		trEntered := make(chan struct{})
		releaseHTTP := make(chan struct{})
		slowMT := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-trEntered:
			default:
				close(trEntered)
			}
			select {
			case <-releaseHTTP:
			case <-r.Context().Done():
			}
			w.WriteHeader(http.StatusGatewayTimeout)
		}))
		defer func() {
			close(releaseHTTP)
			slowMT.Close()
		}()

		cfg := config.DefaultConfig()
		cfg.Logging.Enabled = true
		cfg.SetVoiceDetectionEnabled(true)
		cfg.VoiceSubtitles.Enabled = true
		cfg.VoiceSubtitles.SpokenLanguages = []string{"en"}
		cfg.VoiceSubtitles.TargetLanguages = []string{"es"}
		cfg.Translation.Enabled = true
		cfg.Translation.Provider = "google_free"

		sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
		sess.SetEventLogger(logMgr)
		sess.Translator().SetHTTPClient(slowMT.Client())
		sess.Translator().SetCloudEndpoints(slowMT.URL, slowMT.URL, slowMT.URL)
		defer func() { _ = sess.Close() }()

		eng := &mockSTTCoalesceEngine{
			handler: func(_ []float32, _ int) stt.Transcript {
				return stt.Transcript{Text: "Refined text after stop", DetectedLang: "en", AudioDuration: 2 * time.Second, Latency: 80 * time.Millisecond}
			},
		}
		sess.sttMu.Lock()
		sess.sttEngine = eng
		sess.sttMu.Unlock()

		stopCh := make(chan struct{})
		c := sess.ensureSTTLogCoalescer()
		job := sttRefineJob{
			entryID:                "refine-stop-1",
			sessionID:              1,
			dbEpoch:                c.dbEpoch.Load(),
			samples:                makeTestPCM(16000, 0.1),
			spokenLangs:            []string{"en"},
			hasTranslation:         true,
			fragmentCount:          2,
			totalDecodeMs:          40,
			fallbackRawText:        "initial merged text",
			fallbackTranslatedText: "initial translation",
			fallbackLang:           "en",
		}

		sess.processSTTRefineJob(job, nil, stopCh)
		<-trEntered
		close(stopCh)
		sess.sttWg.Wait()

		res, err := logMgr.Query(ctx, eventlog.QueryFilter{ShowSTT: true, KindFilter: "stt"})
		if err != nil || res.TotalCount != 1 {
			t.Fatalf("Query: %+v (err=%v)", res, err)
		}
		if res.Entries[0].RawText != "initial merged text" {
			t.Fatalf("expected refine commit skipped after stopCh closed, got %q", res.Entries[0].RawText)
		}
	})
}

type mockPromptSTTEngine struct {
	mu          sync.Mutex
	seenPrompts []string
	nextText    string
	nextLang    string
}

func (m *mockPromptSTTEngine) Transcribe(samples []float32, sampleRate int, spokenLangs []string) (stt.Transcript, error) {
	return m.TranscribeWithOptions(samples, sampleRate, spokenLangs, stt.TranscribeOptions{})
}

func (m *mockPromptSTTEngine) TranscribeWithOptions(samples []float32, _ int, _ []string, opts stt.TranscribeOptions) (stt.Transcript, error) {
	m.mu.Lock()
	m.seenPrompts = append(m.seenPrompts, opts.Prompt)
	txt := m.nextText
	lang := m.nextLang
	m.mu.Unlock()
	if len(samples) == 0 {
		return stt.Transcript{}, nil
	}
	return stt.Transcript{
		Text:         txt,
		RawText:      txt,
		DetectedLang: lang,
		Latency:      40 * time.Millisecond,
	}, nil
}

func (m *mockPromptSTTEngine) ModelFamily() string        { return stt.ModelWhisperTurbo }
func (m *mockPromptSTTEngine) Provider() string           { return "cpu" }
func (m *mockPromptSTTEngine) SetIdleTimeout(time.Duration) {}
func (m *mockPromptSTTEngine) Close() error               { return nil }

func TestSessionSTTPromptAssemblyAliasesEchoGuardAndSilenceReset(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.SetVoiceDetectionEnabled(true)
	cfg.VoiceSubtitles.Enabled = true
	cfg.VoiceSubtitles.SpokenLanguages = []string{"en"}
	cfg.VoiceSubtitles.TargetLanguages = []string{"en"}
	cfg.VoiceSubtitles.VocabularyTerms = []string{"MrPoundsign", "CrowdDJ"}
	cfg.VoiceSubtitles.VocabularyAliases = []config.STTVocabularyAlias{
		{Spoken: "town cryer", Canonical: "TownCrier"},
	}
	cfg.VoiceSubtitles.SetAutoSeedChatters(true)
	cfg.VoiceSubtitles.SetAutoSeedVoiceCommands(true)
	cfg.VoiceSubtitles.RollingPromptContext = true
	cfg.VoiceDetection.WakeWord = "octo"

	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	curNow := time.Date(2026, 12, 15, 20, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	sess.sttMu.Lock()
	sess.sttNowFunc = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	}
	sess.sttMu.Unlock()

	eng := &mockPromptSTTEngine{
		nextText: "Shoutout to town cryer and CrowdDJ!",
		nextLang: "en",
	}
	sess.sttMu.Lock()
	sess.sttEngine = eng
	sess.sttMu.Unlock()

	sess.recordRecentSTTChatter("@activeViewer")

	var gotTranscripts []bot.VoiceTranscriptEvent
	var trMu sync.Mutex
	sess.AddOnVoiceTranscript(func(ev bot.VoiceTranscriptEvent) {
		trMu.Lock()
		gotTranscripts = append(gotTranscripts, ev)
		trMu.Unlock()
	})

	// 1. First utterance sends glossary (terms + alias canonical + wake phrase + active chatter) and applies alias replacement.
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "utt-1")

	eng.mu.Lock()
	p1 := eng.seenPrompts[0]
	eng.mu.Unlock()
	for _, want := range []string{"MrPoundsign", "CrowdDJ", "TownCrier", "octo", "activeViewer"} {
		if !strings.Contains(p1, want) {
			t.Fatalf("expected prompt %q to include %q", p1, want)
		}
	}
	trMu.Lock()
	if len(gotTranscripts) != 1 || gotTranscripts[0].RawText != "Shoutout to TownCrier and CrowdDJ!" {
		t.Fatalf("expected alias-corrected transcript, got %+v", gotTranscripts)
	}
	trMu.Unlock()

	// 2. Second utterance within 15s carries opt-in rolling speech tail.
	nowMu.Lock()
	curNow = curNow.Add(5 * time.Second)
	eng.mu.Lock()
	eng.nextText = "MrPoundsign, CrowdDJ, TownCrier."
	eng.mu.Unlock()
	nowMu.Unlock()
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "utt-2")

	eng.mu.Lock()
	p2 := eng.seenPrompts[1]
	eng.mu.Unlock()
	if !strings.Contains(p2, "Shoutout to TownCrier and CrowdDJ!") {
		t.Fatalf("expected second prompt to include rolling tail from utterance 1, got %q", p2)
	}
	// Verbatim prompt regurgitation must be rejected (no transcript appended) and must clear rolling tail.
	trMu.Lock()
	if len(gotTranscripts) != 1 {
		t.Fatalf("expected prompt echo utterance to be rejected, got %d transcripts", len(gotTranscripts))
	}
	trMu.Unlock()

	// 3. Normal utterance populates rolling speech tail again, then >15s silence clears it.
	eng.mu.Lock()
	eng.nextText = "Testing one two three"
	eng.mu.Unlock()
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "utt-3")

	nowMu.Lock()
	curNow = curNow.Add(20 * time.Second)
	nowMu.Unlock()
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "utt-4")

	eng.mu.Lock()
	p4 := eng.seenPrompts[3]
	eng.mu.Unlock()
	if strings.Contains(p4, "Testing one two three") {
		t.Fatalf("expected rolling speech tail cleared after >15s silence, got %q", p4)
	}

	// 4. Setting RollingPromptContext resets tail when mic mutes.
	eng.mu.Lock()
	eng.nextText = "Still active speech"
	eng.mu.Unlock()
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "utt-5")
	sess.SetMicMuted(true)
	sess.SetMicMuted(false)
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "utt-6")
	eng.mu.Lock()
	p6 := eng.seenPrompts[5]
	eng.mu.Unlock()
	if strings.Contains(p6, "Still active speech") {
		t.Fatalf("expected rolling speech tail cleared on mic mute, got %q", p6)
	}
}

func TestSessionCamelCaseVocabularyAutoNormalizationAndChatterIsolation(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.SetVoiceDetectionEnabled(true)
	cfg.VoiceSubtitles.Enabled = true
	cfg.VoiceSubtitles.SpokenLanguages = []string{"en"}
	cfg.VoiceSubtitles.TargetLanguages = []string{"en"}
	cfg.VoiceSubtitles.VocabularyTerms = []string{"TownCrier", "MrPoundsign", "Go"}
	cfg.VoiceSubtitles.SetAutoSeedChatters(true)

	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	eng := &mockPromptSTTEngine{
		nextText: "Welcome to town crier with Mr. Poundsign, thank you and go!",
		nextLang: "en",
	}
	sess.sttMu.Lock()
	sess.sttEngine = eng
	sess.sttMu.Unlock()

	sess.recordRecentSTTChatter("@ThankYou")

	var gotTranscripts []bot.VoiceTranscriptEvent
	var trMu sync.Mutex
	sess.AddOnVoiceTranscript(func(ev bot.VoiceTranscriptEvent) {
		trMu.Lock()
		gotTranscripts = append(gotTranscripts, ev)
		trMu.Unlock()
	})

	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "camel-1")
	trMu.Lock()
	if len(gotTranscripts) != 1 || gotTranscripts[0].RawText != "Welcome to TownCrier with MrPoundsign, thank you and go!" {
		t.Fatalf("unexpected CamelCase auto-normalized transcript: %+v", gotTranscripts)
	}
	trMu.Unlock()

	// Spaced multi-term regurgitation that normalizes to multiple glossary terms must be rejected by IsPromptEcho.
	eng.mu.Lock()
	eng.nextText = "Mr. Poundsign, Town Crier."
	eng.mu.Unlock()
	sess.processUtteranceSamplesWithID([]float32{0.1, -0.1, 0.2}, "camel-2")
	trMu.Lock()
	if len(gotTranscripts) != 1 {
		t.Fatalf("expected aliased multi-term prompt regurgitation suppressed, got %+v", gotTranscripts)
	}
	trMu.Unlock()
}

func TestSessionOBSMuteSyncLateConnectingAndInFlightSupersede(t *testing.T) {
	var (
		obsMu        sync.Mutex
		wsWriteMu    sync.Mutex
		activeConn   *websocket.Conn
		muteGate     chan struct{}
		muteEntered  = make(chan struct{}, 8)
		muteResponse = true
		connReady    = make(chan struct{}, 4)
	)
	setMuteGate := func(block bool) chan struct{} {
		obsMu.Lock()
		defer obsMu.Unlock()
		if block {
			muteGate = make(chan struct{})
			return muteGate
		}
		muteGate = nil
		return nil
	}

	sendWS := func(c *websocket.Conn, op int, d any) {
		rawD, _ := json.Marshal(d)
		env, _ := json.Marshal(map[string]any{"op": op, "d": json.RawMessage(rawD)})
		wsWriteMu.Lock()
		_ = websocket.Message.Send(c, string(env))
		wsWriteMu.Unlock()
	}
	pushOBSEvent := func(evType string, data map[string]any) {
		obsMu.Lock()
		c := activeConn
		obsMu.Unlock()
		if c != nil {
			sendWS(c, 5, map[string]any{"eventType": evType, "eventData": data})
		}
	}

	obsSrv := httptest.NewServer(websocket.Handler(func(conn *websocket.Conn) {
		defer func() {
			obsMu.Lock()
			if activeConn == conn {
				activeConn = nil
			}
			obsMu.Unlock()
			_ = conn.Close()
		}()
		sendWS(conn, 0, map[string]any{"obsWebSocketVersion": "5.4.2", "rpcVersion": 1})
		var idRaw string
		if err := websocket.Message.Receive(conn, &idRaw); err != nil {
			return
		}
		sendWS(conn, 2, map[string]any{"negotiatedRpcVersion": 1})
		obsMu.Lock()
		activeConn = conn
		obsMu.Unlock()
		select {
		case connReady <- struct{}{}:
		default:
		}

		for {
			var raw string
			if err := websocket.Message.Receive(conn, &raw); err != nil {
				return
			}
			var env struct {
				Op int             `json:"op"`
				D  json.RawMessage `json:"d"`
			}
			_ = json.Unmarshal([]byte(raw), &env)
			if env.Op != 6 {
				continue
			}
			var req struct {
				RequestType string `json:"requestType"`
				RequestID   string `json:"requestId"`
			}
			_ = json.Unmarshal(env.D, &req)
			switch req.RequestType {
			case "GetVersion":
				sendWS(conn, 7, map[string]any{
					"requestType":   req.RequestType,
					"requestId":     req.RequestID,
					"requestStatus": map[string]any{"result": true, "code": 100},
					"responseData":  map[string]any{"obsVersion": "30.2.3", "obsWebSocketVersion": "5.4.2"},
				})
			case "GetInputMute":
				obsMu.Lock()
				gate := muteGate
				muted := muteResponse
				obsMu.Unlock()
				go func(reqType, reqID string, g chan struct{}, m bool) {
					if g != nil {
						select {
						case muteEntered <- struct{}{}:
						default:
						}
						<-g
					}
					sendWS(conn, 7, map[string]any{
						"requestType":   reqType,
						"requestId":     reqID,
						"requestStatus": map[string]any{"result": true, "code": 100},
						"responseData":  map[string]any{"inputMuted": m},
					})
				}(req.RequestType, req.RequestID, gate, muted)
			case "GetInputList":
				sendWS(conn, 7, map[string]any{
					"requestType":   req.RequestType,
					"requestId":     req.RequestID,
					"requestStatus": map[string]any{"result": true, "code": 100},
					"responseData":  map[string]any{"inputs": []any{map[string]any{"inputName": "Mic/Aux", "inputKind": "wasapi_input_capture"}}},
				})
			case "GetSceneList":
				sendWS(conn, 7, map[string]any{
					"requestType":   req.RequestType,
					"requestId":     req.RequestID,
					"requestStatus": map[string]any{"result": true, "code": 100},
					"responseData":  map[string]any{"currentProgramSceneName": "Main", "scenes": []any{map[string]any{"sceneName": "Main"}}},
				})
			case "GetSceneTransitionList":
				sendWS(conn, 7, map[string]any{
					"requestType":   req.RequestType,
					"requestId":     req.RequestID,
					"requestStatus": map[string]any{"result": true, "code": 100},
					"responseData":  map[string]any{"transitions": []any{map[string]any{"transitionName": "Fade"}}},
				})
			default:
				sendWS(conn, 7, map[string]any{
					"requestType":   req.RequestType,
					"requestId":     req.RequestID,
					"requestStatus": map[string]any{"result": true, "code": 100},
					"responseData":  map[string]any{},
				})
			}
		}
	}))
	defer obsSrv.Close()

	u, err := url.Parse(obsSrv.URL)
	if err != nil {
		t.Fatalf("parse obs url: %v", err)
	}
	obsHost, obsPortStr, _ := strings.Cut(u.Host, ":")
	obsPort, _ := strconv.Atoi(obsPortStr)

	cfg := config.DefaultConfig()
	cfg.VoiceSubtitles.Enabled = true
	cfg.Audio.OBSMicMuteSyncEnabled = true
	cfg.Audio.OBSMicMuteSyncInput = "Mic/Aux"
	cfg.Bot.Enabled = false
	cfg.Bot.OBS.Enabled = true
	cfg.Bot.OBS.AutoReconnect = true
	cfg.Bot.OBS.Host = obsHost
	cfg.Bot.OBS.Port = obsPort

	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	// 1. Block the initial GetInputMute(true) RPC on auto-connect, verify unrelated UpdateConfig does not abort it.
	gate1 := setMuteGate(true)
	defer func() {
		select {
		case <-gate1:
		default:
			close(gate1)
		}
	}()
	if err := sess.Start(); err != nil {
		t.Fatalf("Session.Start() failed: %v", err)
	}
	select {
	case <-connReady:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OBS auto-connect")
	}

	select {
	case <-muteEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first in-flight GetInputMute RPC")
	}

	if err := sess.UpdateConfig(func(c *config.Config) {
		c.Audio.MicThresholdDB = -31
	}); err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}

	setMuteGate(false)
	close(gate1)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !sess.IsOBSMicMuted() {
		time.Sleep(10 * time.Millisecond)
	}
	if !sess.IsOBSMicMuted() {
		t.Fatal("expected unrelated UpdateConfig not to abort in-flight GetInputMute=true hydration")
	}

	// 2. Block a second GetInputMute(true) RPC and send a live InputMuteStateChanged(false) while it is in flight;
	// live unmute must win immediately and releasing the stale RPC must NOT re-mute.
	obsMu.Lock()
	muteResponse = true
	obsMu.Unlock()
	gate2 := setMuteGate(true)
	defer func() {
		select {
		case <-gate2:
		default:
			close(gate2)
		}
	}()
	sess.syncOBSMuteSyncForce(sess.Config(), true)
	select {
	case <-muteEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for second in-flight GetInputMute RPC")
	}

	pushOBSEvent("InputMuteStateChanged", map[string]any{"inputName": "Mic/Aux", "inputMuted": false})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && sess.IsOBSMicMuted() {
		time.Sleep(10 * time.Millisecond)
	}
	if sess.IsOBSMicMuted() {
		t.Fatal("expected live InputMuteStateChanged(false) to clear mute while GetInputMute was in flight")
	}

	setMuteGate(false)
	close(gate2)
	time.Sleep(40 * time.Millisecond)
	if sess.IsOBSMicMuted() {
		t.Fatal("expected superseded in-flight GetInputMute=true response not to re-mute after live unmute")
	}
}

func TestSessionEventDispatchedCallbacksAreStrictlyOrdered(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.TTS.Enabled = false
	sess := NewSession(cfg, secrets.NewMemoryStore(), config.NewMemoryStore(cfg))
	defer func() { _ = sess.Close() }()

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var firstOnce sync.Once
	var mu sync.Mutex
	var got []string
	done := make(chan struct{})
	var doneOnce sync.Once

	sess.SetOnEventDispatched(func(ev *chat.Event, _ string) {
		if ev.ID == "ev-1" {
			firstOnce.Do(func() { close(firstEntered) })
			<-releaseFirst
		}
		mu.Lock()
		got = append(got, ev.ID)
		n := len(got)
		mu.Unlock()
		if n == 2 {
			doneOnce.Do(func() { close(done) })
		}
	})

	if err := sess.DispatchEvent(&chat.Event{ID: "ev-1", Platform: "twitch", Kind: chat.EventKindMessage, UserName: "alice", Text: "first"}); err != nil {
		t.Fatalf("DispatchEvent ev-1: %v", err)
	}
	select {
	case <-firstEntered:
	case <-time.After(2 * time.Second):
		close(releaseFirst)
		t.Fatal("timed out waiting for ev-1 callback")
	}
	if err := sess.DispatchEvent(&chat.Event{ID: "ev-2", Platform: "twitch", Kind: chat.EventKindMessage, UserName: "bob", Text: "second"}); err != nil {
		t.Fatalf("DispatchEvent ev-2: %v", err)
	}
	// Yield so an unordered ev-2 goroutine overtakes ev-1.
	time.Sleep(25 * time.Millisecond)
	close(releaseFirst)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for both dispatched callbacks")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || got[0] != "ev-1" || got[1] != "ev-2" {
		t.Fatalf("onEventDispatched order = %v, want [ev-1 ev-2]", got)
	}
}

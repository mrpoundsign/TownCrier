package app

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/mrpoundsign/TownCrier/internal/bot"
	"github.com/mrpoundsign/TownCrier/internal/ws"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
	"github.com/mrpoundsign/TownCrier/pkg/stt"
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

	sess.processUtteranceSamples([]float32{0.1, 0.2, 0.3})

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
	sess.processUtteranceSamples([]float32{0.1, 0.2, 0.3})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && player.playCount.Load() < 1 {
		time.Sleep(10 * time.Millisecond)
	}
	if got := player.playCount.Load(); got != 1 {
		t.Fatalf("expected wake beep on armed wake word (count=1), got %d", got)
	}

	// 2. Follow-up command in armed window does not play a second wake beep.
	eng.text = "Say hello."
	sess.processUtteranceSamples([]float32{0.1, 0.2, 0.3})
	time.Sleep(30 * time.Millisecond)
	if got := player.playCount.Load(); got != 1 {
		t.Fatalf("expected no extra wake beep on follow-up phrase, got %d", got)
	}

	// 3. Same-utterance wake alias triggering a command plays wake beep.
	eng.text = "Octothorpe, say hello."
	sess.processUtteranceSamples([]float32{0.1, 0.2, 0.3})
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
	sess.processUtteranceSamples([]float32{0.1, 0.2, 0.3})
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

	// 4. Enable Bot + Voice Commands -> muting OBS mic keeps Voice Commands running, preserves finalized caption, suppresses CC output.
	if err := sess.UpdateConfig(func(c *config.Config) {
		c.Bot.Enabled = true
		c.Bot.Actions = []config.BotActionDef{{ID: "act-unmute", Name: "Unmute", Enabled: true}}
		c.Bot.VoiceCommands = []config.BotVoiceCommandDef{{
			ID: "vc-1", Name: "Unmute Mic", Enabled: true, Phrase: "unmute mic", MatchMode: "contains", ActionID: "act-unmute",
		}}
	}); err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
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

	// While muted with voice commands active, captured mic samples STILL run Whisper & voice commands,
	// while CC output remains suppressed.
	beforeTx := transcriptCount.Load()
	eng.text = "please unmute mic"
	sess.handleCapturedMicSamples([]float32{0.4, -0.4})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && transcriptCount.Load() == beforeTx {
		time.Sleep(15 * time.Millisecond)
	}
	if transcriptCount.Load() == beforeTx {
		t.Fatal("expected Voice Commands to keep working while OBS mic is muted")
	}
	select {
	case extra := <-subCh:
		t.Fatalf("expected no subtitle emission while muted, got %+v", extra)
	case <-time.After(60 * time.Millisecond):
	}

	// Unmute -> emit finalized caption -> then mute again: finalized caption must NOT be cleared on mute!
	pushOBSEvent("InputMuteStateChanged", map[string]any{"inputName": "Mic/Aux", "inputMuted": false})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && sess.IsVoiceSubtitlesPaused() {
		time.Sleep(15 * time.Millisecond)
	}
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

	// 5. InputNameChanged updates OBSMuteSyncInput automatically.
	pushOBSEvent("InputNameChanged", map[string]any{"oldInputName": "Mic/Aux", "inputName": "Shure MV7"})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && sess.Config().VoiceSubtitles.OBSMuteSyncInput != "Shure MV7" {
		time.Sleep(15 * time.Millisecond)
	}
	if got := sess.Config().VoiceSubtitles.OBSMuteSyncInput; got != "Shure MV7" {
		t.Fatalf("expected InputNameChanged to update OBSMuteSyncInput to 'Shure MV7', got %q", got)
	}

	// 6. Disconnecting OBS fails open (resumes CC).
	sess.OBSClient().Disconnect()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && sess.IsOBSSubtitlesMuted() {
		time.Sleep(15 * time.Millisecond)
	}
	if sess.IsOBSSubtitlesMuted() || sess.IsVoiceSubtitlesPaused() {
		t.Fatal("expected fail-open (unmuted) when OBS disconnects")
	}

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

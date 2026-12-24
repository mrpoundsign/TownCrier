//go:build ignore

package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/mrpoundsign/TownCrier/internal/compat/streamerbot"
	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/internal/pluginhost"
	"github.com/mrpoundsign/TownCrier/internal/ws/controlv1"
	"github.com/mrpoundsign/TownCrier/pkg/audio"
	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
	"github.com/mrpoundsign/TownCrier/pkg/queue"
	"github.com/mrpoundsign/TownCrier/pkg/secrets"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

type ParityFixture struct {
	ConfigJSON        string            `json:"config_json"`
	ChimeB64          string            `json:"chime_b64"`
	TransChimeB64     string            `json:"trans_chime_b64"`
	PanB64            string            `json:"pan_b64"`
	SpatialB64        string            `json:"spatial_b64"`
	ChatCases         []ChatParityCase  `json:"chat_cases"`
	ChunkCases        []ChunkParityCase `json:"chunk_cases"`
	ControlProtoB64   string            `json:"control_proto_b64"`
	ControlJSON       string            `json:"control_json"`
	EventLogDBPath    string            `json:"eventlog_db_path"`
	EventLogFTSCount  int               `json:"eventlog_fts_count"`
	EventLogFirstID   string            `json:"eventlog_first_id"`
	SampleConfigVoice string            `json:"sample_config_voice"`
}

type ChatParityCase struct {
	Input         string   `json:"input"`
	BlockedWords  []string `json:"blocked_words"`
	ExpectedClean string   `json:"expected_clean"`
}

type ChunkParityCase struct {
	Input    string   `json:"input"`
	Expected []string `json:"expected"`
}

func f32ToB64(samples []float32) string {
	buf := make([]byte, len(samples)*4)
	for i, s := range samples {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(s))
	}
	return base64.StdEncoding.EncodeToString(buf)
}

func must(err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: parity_go <generate|verify-config|verify-db|verify-control|bench> ...")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "generate":
		outDir := os.Args[2]
		must(os.MkdirAll(outDir, 0o755))

		cfg := config.DefaultConfig()
		cfg.GlobalChatRules.SpeakNames = true
		cfg.GlobalChatRules.SpeakEmotes = false
		cfg.GlobalChatRules.DefaultVoice = "af_heart"
		cfg.GlobalChatRules.DefaultSpeed = 1.05
		cfg.Audio.Volume = 0.85
		cfg.Queue.MaxAgeSeconds = 30
		cfg.Queue.CatchupThreshold = 5
		cfg.Queue.CatchupSpeed = 1.3
		cfg.TTS.ModelFamily = "kokoro"
		cfg.Translation.Enabled = true
		cfg.Translation.TargetLang = "en"
		cfg.WebSocket.Enabled = true
		cfg.WebSocket.Port = 18080
		cfgBytes, err := json.Marshal(cfg)
		must(err)

		chime, sr := audio.DefaultChimeSamples()
		tchime, _ := audio.DefaultTranslationChimeSamples()
		tone := make([]float32, 2400)
		for i := range tone {
			tone[i] = float32(0.5 * math.Sin(2.0*math.Pi*440.0*float64(i)/float64(sr)))
		}
		_, _, pan := audio.PanMonoToStereo(tone, 1.0, 0.35)
		spatial := audio.SpatializeMonoToStereo(tone, sr, audio.SpatialOptions{
			Position:     audio.SpatialPosition{AzimuthDeg: -35, ElevationDeg: 10, DistanceM: 1.5},
			RoomAmbience: 0.25,
			Gain:         1.0,
		})

		sanitizer := chat.NewSanitizer(300)
		chatInputs := []struct {
			text    string
			blocked []string
		}{
			{"Heeeeeyyy!! Check out https://example.com awesomeeeee!!", nil},
			{"hello badword world", []string{"badword"}},
			{"æ—¥æœ¬èªžãƒ†ã‚¹ãƒˆ https://youtu.be/abc 123", nil},
			{"", nil},
			{"   spaces   and\ttabs   ", nil},
		}
		var chatCases []ChatParityCase
		for _, ci := range chatInputs {
			clean := sanitizer.SanitizeWithOptions(ci.text, chat.SanitizeOptions{
				SpeakEmotes:       false,
				DeduplicateEmotes: true,
				MaxDuplicateWords: 2,
				BlockedWords:      ci.blocked,
				StripZalgo:        true,
				StripASCIIArt:     true,
			})
			chatCases = append(chatCases, ChatParityCase{
				Input:         ci.text,
				BlockedWords:  ci.blocked,
				ExpectedClean: clean,
			})
		}

		chunkInputs := []string{
			"Hello world! How are you today? Great.",
			"First clause, second clause. Third sentence!",
			"Single line without punctuation",
		}
		var chunkCases []ChunkParityCase
		for _, t := range chunkInputs {
			chunkCases = append(chunkCases, ChunkParityCase{
				Input:    t,
				Expected: tts.SplitIntoSentences(t),
			})
		}

		env := &controlv1.ServerEnvelope{
			RequestId: "req-parity-1",
			Ok:        true,
			Payload: &controlv1.ServerEnvelope_State{
				State: &controlv1.StateSnapshot{
					TtsEnabled:         true,
					OutputMode:         controlv1.TTSOutputMode_TTS_OUTPUT_MODE_ALWAYS_ON,
					IdleSeconds:        42,
					IdleTimeoutSeconds: 300,
					SpeakingActive:     true,
					QueueDepth:         3,
					Volume:             0.75,
					CurrentVoice:       "af_heart",
					CurrentlySpeaking:  "Testing Go-Rust parity!",
				},
			},
		}
		pbBytes, err := proto.Marshal(env)
		must(err)
		pjBytes, err := (protojson.MarshalOptions{EmitUnpopulated: true}).Marshal(env)
		must(err)

		dbPath := filepath.Join(outDir, "eventlog_interop.db")
		_ = os.Remove(dbPath)
		backend, err := eventlog.NewSQLiteBackend(dbPath)
		must(err)
		mgr := eventlog.NewManager(eventlog.RetentionPolicy{}, backend)
		ctx := context.Background()
		sess, err := mgr.StartSession(ctx, time.Now(), "twitch", "mrpoundsign")
		must(err)
		for i := 0; i < 50; i++ {
			msg := fmt.Sprintf("Regular chat message number %d", i)
			if i%10 == 0 {
				msg = fmt.Sprintf("Special quantum banana rocket #%d", i)
			}
			must(mgr.Append(ctx, &eventlog.Entry{
				ID:          fmt.Sprintf("go-ev-%03d", i),
				SessionID:   sess.ID,
				Platform:    "twitch",
				Channel:     "mrpoundsign",
				Kind:        "message",
				UserID:      fmt.Sprintf("u-%d", i%5),
				UserName:    fmt.Sprintf("user_%d", i%5),
				DisplayName: fmt.Sprintf("User %d", i%5),
				RawText:     msg,
				SpokenText:  msg,
				Outcome:     eventlog.OutcomeSpoken,
			}))
		}
		res, err := mgr.Query(ctx, eventlog.QueryFilter{TextQuery: "quantum banana", Limit: 20})
		must(err)
		_ = mgr.Close()

		firstID := ""
		if len(res.Entries) > 0 {
			firstID = res.Entries[0].ID
		}

		fix := ParityFixture{
			ConfigJSON:        string(cfgBytes),
			ChimeB64:          f32ToB64(chime),
			TransChimeB64:     f32ToB64(tchime),
			PanB64:            f32ToB64(pan),
			SpatialB64:        f32ToB64(spatial),
			ChatCases:         chatCases,
			ChunkCases:        chunkCases,
			ControlProtoB64:   base64.StdEncoding.EncodeToString(pbBytes),
			ControlJSON:       string(pjBytes),
			EventLogDBPath:    dbPath,
			EventLogFTSCount:  len(res.Entries),
			EventLogFirstID:   firstID,
			SampleConfigVoice: cfg.GlobalChatRules.DefaultVoice,
		}
		fixBytes, err := json.MarshalIndent(fix, "", "  ")
		must(err)
		must(os.WriteFile(filepath.Join(outDir, "fixture.json"), fixBytes, 0o644))
		fmt.Println("generated parity fixture OK")

	case "verify-config":
		raw, err := os.ReadFile(os.Args[2])
		must(err)
		var cfg config.Config
		must(json.Unmarshal(raw, &cfg))
		if cfg.GlobalChatRules.DefaultVoice != "af_heart" || cfg.WebSocket.Port != 18080 || cfg.Audio.Volume != 0.85 {
			fmt.Fprintf(os.Stderr, "config mismatch: voice=%q port=%d vol=%v\n", cfg.GlobalChatRules.DefaultVoice, cfg.WebSocket.Port, cfg.Audio.Volume)
			os.Exit(1)
		}
		fmt.Println("verify-config OK")

	case "verify-db":
		dbPath := os.Args[2]
		backend, err := eventlog.NewSQLiteBackend(dbPath)
		must(err)
		mgr := eventlog.NewManager(eventlog.RetentionPolicy{}, backend)
		res, err := mgr.Query(context.Background(), eventlog.QueryFilter{TextQuery: "rust_inserted_marker", Limit: 10})
		must(err)
		_ = mgr.Close()
		if len(res.Entries) != 1 || res.Entries[0].ID != "rs-ev-001" {
			fmt.Fprintf(os.Stderr, "db interop mismatch: got %d entries\n", len(res.Entries))
			os.Exit(1)
		}
		fmt.Println("verify-db OK")

	case "verify-control":
		pbRaw, err := base64.StdEncoding.DecodeString(os.Args[2])
		must(err)
		var env1 controlv1.ServerEnvelope
		must(proto.Unmarshal(pbRaw, &env1))
		var env2 controlv1.ServerEnvelope
		must((protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal([]byte(os.Args[3]), &env2))
		if env1.RequestId != "rs-req-1" || env2.RequestId != "rs-req-1" {
			fmt.Fprintf(os.Stderr, "control mismatch: %q %q\n", env1.RequestId, env2.RequestId)
			os.Exit(1)
		}
		fmt.Println("verify-control OK")

	case "bench":
		benchOut := map[string]any{}

		// 1. chat_filter_and_route
		cfg := config.DefaultConfig()
		cfg.GlobalChatRules.DefaultVoice = "af_heart"
		cfg.GlobalChatRules.DefaultSpeed = 1.0
		cfg.Safety.BlockedWords = []string{"badword", "spamlink"}
		sanitizer := chat.NewSanitizer(300)
		router := chat.NewRouter()
		ev := &chat.Event{
			ID: "m1", Platform: "twitch", Channel: "streamer", Kind: chat.EventKindMessage,
			UserName: "alice_ttv", DisplayName: "AliceTTV",
			Text: "Heeeeeyyy!! Check out https://example.com PogChamp this is awesomeeeeee!!",
		}
		n := 50000
		t0 := time.Now()
		for i := 0; i < n; i++ {
			_ = sanitizer.SanitizeWithOptions(ev.Text, chat.SanitizeOptions{
				SpeakEmotes:       false,
				DeduplicateEmotes: true,
				MaxDuplicateWords: 2,
				BlockedWords:      cfg.Safety.BlockedWords,
				StripZalgo:        true,
				StripASCIIArt:     true,
			})
			_ = router.Resolve(ev, cfg)
		}
		benchOut["chat_filter_and_route_ns"] = float64(time.Since(t0).Nanoseconds()) / float64(n)

		// 2. audio pan & spatial 1s 24k
		_, sr := audio.DefaultChimeSamples()
		oneSec := make([]float32, sr)
		for i := range oneSec {
			oneSec[i] = float32(0.5 * math.Sin(2.0*math.Pi*440.0*float64(i)/float64(sr)))
		}
		nPan := 500
		t0 = time.Now()
		for i := 0; i < nPan; i++ {
			_, _, _ = audio.PanMonoToStereo(oneSec, 1.0, 0.35)
		}
		benchOut["audio_pan_1s_24k_ns"] = float64(time.Since(t0).Nanoseconds()) / float64(nPan)

		spOpts := audio.SpatialOptions{
			Position:     audio.SpatialPosition{AzimuthDeg: -35, ElevationDeg: 10, DistanceM: 1.5},
			RoomAmbience: 0.25,
			Gain:         1.0,
		}
		nSp := 100
		t0 = time.Now()
		for i := 0; i < nSp; i++ {
			_ = audio.SpatializeMonoToStereo(oneSec, sr, spOpts)
		}
		benchOut["audio_hrtf_spatial_1s_24k_ns"] = float64(time.Since(t0).Nanoseconds()) / float64(nSp)

		// 3. protobuf binary & protojson roundtrip
		env := &controlv1.ServerEnvelope{
			RequestId: "req-42", Ok: true,
			Payload: &controlv1.ServerEnvelope_State{
				State: &controlv1.StateSnapshot{
					TtsEnabled: true, OutputMode: controlv1.TTSOutputMode_TTS_OUTPUT_MODE_ALWAYS_ON,
					IdleSeconds: 123, IdleTimeoutSeconds: 300, SpeakingActive: true, QueueDepth: 7,
					Volume: 0.85, CurrentVoice: "af_heart", CurrentlySpeaking: "Hello from TownCrier Go benchmark!",
				},
			},
		}
		nPb := 100000
		t0 = time.Now()
		for i := 0; i < nPb; i++ {
			b, _ := proto.Marshal(env)
			var dec controlv1.ServerEnvelope
			_ = proto.Unmarshal(b, &dec)
		}
		benchOut["protobuf_binary_roundtrip_ns"] = float64(time.Since(t0).Nanoseconds()) / float64(nPb)

		nPj := 20000
		mo := protojson.MarshalOptions{EmitUnpopulated: true}
		uo := protojson.UnmarshalOptions{DiscardUnknown: true}
		t0 = time.Now()
		for i := 0; i < nPj; i++ {
			b, _ := mo.Marshal(env)
			var dec controlv1.ServerEnvelope
			_ = uo.Unmarshal(b, &dec)
		}
		benchOut["protojson_roundtrip_ns"] = float64(time.Since(t0).Nanoseconds()) / float64(nPj)

		// 4. config json roundtrip
		cfgBytes, _ := json.Marshal(cfg)
		nCfg := 10000
		t0 = time.Now()
		for i := 0; i < nCfg; i++ {
			var parsed config.Config
			_ = json.Unmarshal(cfgBytes, &parsed)
			_, _ = json.Marshal(&parsed)
		}
		benchOut["config_json_roundtrip_ns"] = float64(time.Since(t0).Nanoseconds()) / float64(nCfg)

		// 5. streamerbot decode & map
		sbPath := filepath.Join("examples", "streamerbot", "towncrier_sample.sb")
		if _, err := os.Stat(sbPath); err == nil {
			nSb := 2000
			t0 = time.Now()
			for i := 0; i < nSb; i++ {
				pkg, _ := streamerbot.DecodeFile(sbPath)
				_ = streamerbot.MapPackage(pkg, streamerbot.MapOptions{})
			}
			benchOut["streamerbot_decode_and_map_ns"] = float64(time.Since(t0).Nanoseconds()) / float64(nSb)
		}

		// 6. eventlog SQLite 10k bulk insert + FTS5 trigram search
		tmpDB := filepath.Join(os.TempDir(), "tc_go_bench_eventlog.db")
		_ = os.Remove(tmpDB)
		backend, err := eventlog.NewSQLiteBackend(tmpDB)
		must(err)
		mgr := eventlog.NewManager(eventlog.RetentionPolicy{}, backend)
		ctx := context.Background()
		t0 = time.Now()
		for i := 0; i < 10000; i++ {
			txt := fmt.Sprintf("Great stream today, love the go benchmark vibes #%d", i)
			if i%100 == 0 {
				txt = fmt.Sprintf("Hello streamer quantum banana rocket #%d!", i)
			}
			_ = mgr.Append(ctx, &eventlog.Entry{
				ID: fmt.Sprintf("ev-%06d", i), Platform: "twitch", Channel: "mrpoundsign",
				Kind: "message", UserID: fmt.Sprintf("u%d", i%250), UserName: fmt.Sprintf("viewer_%d", i%250),
				DisplayName: fmt.Sprintf("Viewer %d", i%250), RawText: txt, SpokenText: txt,
				Outcome: eventlog.OutcomeSpoken,
			})
		}
		benchOut["eventlog_insert_10k_ms"] = float64(time.Since(t0).Milliseconds())

		nFts := 200
		filter := eventlog.QueryFilter{TextQuery: "quantum banana", Limit: 50}
		t0 = time.Now()
		for i := 0; i < nFts; i++ {
			_, _ = mgr.Query(ctx, filter)
		}
		benchOut["eventlog_fts5_search_10k_us"] = float64(time.Since(t0).Microseconds()) / float64(nFts)
		_ = mgr.Close()
		_ = os.Remove(tmpDB)

		// 7. queue enqueue 1000 + clear
		q := queue.NewQueue(nil, nil, func() *config.Config { return cfg })
		nQ := 500
		t0 = time.Now()
		for r := 0; r < nQ; r++ {
			now := time.Now()
			for i := 0; i < 1000; i++ {
				ts := now
				if i%2 == 0 {
					ts = now.Add(-60 * time.Second)
				}
				_ = q.Enqueue(&queue.Item{ID: fmt.Sprintf("q-%d", i), Text: "hello chat", Priority: i % 5, EnqueuedAt: ts})
			}
			q.Clear()
		}
		benchOut["queue_enqueue_1000_clear_us"] = float64(time.Since(t0).Microseconds()) / float64(nQ)

		// 8. WASM plugin compile + dispatch (wazero on real wasm-greeter.wasm)
		wasmSrc := filepath.Join(os.Getenv("HOME"), ".cache", "towncrier-rust-fixtures", "wasm-greeter.wasm")
		if _, err := os.Stat(wasmSrc); err == nil {
			tmpDir, err := os.MkdirTemp("", "tc_go_wasm_bench_*")
			must(err)
			defer func() { _ = os.RemoveAll(tmpDir) }()
			pdir := filepath.Join(tmpDir, "plugins", "wasm")
			must(os.MkdirAll(pdir, 0o755))
			rawWasm, err := os.ReadFile(wasmSrc)
			must(err)
			must(os.WriteFile(filepath.Join(pdir, "wasm-greeter.wasm"), rawWasm, 0o644))
			pm := pluginhost.NewManager(pluginhost.Options{
				BaseDir:  filepath.Join(tmpDir, "plugins"),
				KVDBPath: filepath.Join(tmpDir, "plugin_kv.db"),
				Secrets:  secrets.NewMemoryStore(),
			})
			t0 = time.Now()
			must(pm.Start())
			benchOut["wasm_start_compile_ms"] = float64(time.Since(t0).Milliseconds())

			streamEv := &chat.Event{
				ID: "w1", Platform: "twitch", Channel: "mrpoundsign", Kind: chat.EventKindMessage,
				UserID: "u1", UserName: "alice", DisplayName: "Alice", Text: "hello wasm!",
			}
			nW := 200
			t0 = time.Now()
			for i := 0; i < nW; i++ {
				pm.DispatchStreamEvent(streamEv)
			}
			benchOut["wasm_dispatch_us"] = float64(time.Since(t0).Microseconds()) / float64(nW)
			_ = pm.Close()
		}

		enc, _ := json.MarshalIndent(benchOut, "", "  ")
		fmt.Println(string(enc))
	}
}

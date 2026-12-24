package bot

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/TownCrier/pkg/chat"
	"github.com/mrpoundsign/TownCrier/pkg/config"
)

func newVoiceMatchTestEngine(t *testing.T, cfg *config.Config, hitCount *atomic.Int32) *Engine {
	t.Helper()
	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		SpeakTTS: func(text, voiceID string, speed float32, priority int, username string) error {
			hitCount.Add(1)
			return nil
		},
	})
	eng.Start()
	t.Cleanup(func() { _ = eng.Close() })
	return eng
}

func TestVoiceCommandPunctuationAndPhoneticMatching(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-hello",
			Name:    "Say Hello",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "s1", Kind: "speak_tts", Enabled: true, Text: "Hello there"},
			},
		},
	}

	var hits atomic.Int32
	eng := newVoiceMatchTestEngine(t, cfg, &hits)

	// 1. Contains & Exact normalize Whisper punctuation and casing.
	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{ID: "vc-1", Name: "Octo Hello", Enabled: true, Phrase: "octo say hello", MatchMode: "contains", ActionID: "act-hello"},
	}
	ev := eng.OnVoiceTranscript("Octo, say hello.")
	require.Len(t, ev.Matches, 1)
	require.True(t, ev.Matches[0].Fired)
	require.Eventually(t, func() bool { return hits.Load() == 1 }, 2*time.Second, 20*time.Millisecond)

	cfg.Bot.VoiceCommands[0].MatchMode = "exact"
	ev = eng.OnVoiceTranscript("Octo. Say hello!")
	require.Len(t, ev.Matches, 1)
	require.True(t, ev.Matches[0].Fired)
	require.Eventually(t, func() bool { return hits.Load() == 2 }, 2*time.Second, 20*time.Millisecond)

	// 2. Phonetic mode handles common proper-noun STT drift and split tokens without false positives.
	cfg.Bot.VoiceCommands[0].MatchMode = "phonetic"
	for _, sample := range []string{
		"Auto, say hello.",
		"Otto say hello!",
		"Octa say hello",
		"Okto say hello",
		"Ock toe, say hello.",
	} {
		dry := eng.TestVoiceTranscript(sample, false)
		require.Len(t, dry.Matches, 1, "expected phonetic match for %q (note: %s)", sample, dry.Note)
		require.False(t, dry.Matches[0].Fired, "dry run should not fire")
	}

	for _, negative := range []string{
		"about say hello",
		"potato say hello",
		"hello there friend",
	} {
		dry := eng.TestVoiceTranscript(negative, false)
		require.Empty(t, dry.Matches, "expected no phonetic match for %q", negative)
	}
}

func TestVoiceCommandWakeWordSameUtteranceWindowAndIgnoreFlag(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.VoiceDetection.WakeWord = "octo"
	cfg.VoiceDetection.WakeWindowSec = 6
	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-hello",
			Name:    "Say Hello",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "s1", Kind: "speak_tts", Enabled: true, Text: "Hello"},
			},
		},
		{
			ID:      "act-panic",
			Name:    "Always Panic",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "s2", Kind: "speak_tts", Enabled: true, Text: "Emergency"},
			},
		},
	}
	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{ID: "vc-hello", Name: "Hello", Enabled: true, Phrase: "say hello", MatchMode: "contains", ActionID: "act-hello"},
		{ID: "vc-full", Name: "Legacy Octo Hello", Enabled: true, Phrase: "octo say hello", MatchMode: "phonetic", ActionID: "act-hello"},
		{ID: "vc-always", Name: "Always", Enabled: true, Phrase: "red alert", MatchMode: "contains", IgnoreWakeWord: true, ActionID: "act-panic"},
	}

	curTime := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	var hits atomic.Int32
	eng := newVoiceMatchTestEngine(t, cfg, &hits)
	eng.nowFunc = func() time.Time { return curTime }

	// Without wake word, gated command does not fire, while IgnoreWakeWord command does.
	ev := eng.OnVoiceTranscript("say hello")
	require.Equal(t, "waiting", ev.WakeState)
	require.Len(t, ev.Matches, 1)
	require.False(t, ev.Matches[0].Fired)
	require.Contains(t, ev.Matches[0].SkipReason, "wake phrase")

	evAlways := eng.OnVoiceTranscript("red alert!")
	require.Len(t, evAlways.Matches, 1)
	require.True(t, evAlways.Matches[0].Fired)
	require.Eventually(t, func() bool { return hits.Load() == 1 }, 2*time.Second, 20*time.Millisecond)

	// Same-utterance phonetic wake word strips wake word and triggers both stripped and legacy phrases cleanly.
	evSame := eng.OnVoiceTranscript("Otto, say hello!")
	require.Equal(t, "same_utterance", evSame.WakeState)
	require.Equal(t, "say hello", evSame.Effective)
	require.Len(t, evSame.Matches, 2)
	require.Eventually(t, func() bool { return hits.Load() == 3 }, 2*time.Second, 20*time.Millisecond)

	// Two-step wake word arms window; dry run does NOT mutate armed window!
	evDryArm := eng.TestVoiceTranscript("Auto.", false)
	require.Equal(t, "armed", evDryArm.WakeState)
	evAfterDry := eng.OnVoiceTranscript("say hello")
	require.Equal(t, "waiting", evAfterDry.WakeState)

	// Live standalone wake word arms the window for 6s.
	evArm := eng.OnVoiceTranscript("Auto.")
	require.Equal(t, "armed", evArm.WakeState)

	curTime = curTime.Add(3 * time.Second)
	evFollow := eng.OnVoiceTranscript("say hello")
	require.Equal(t, "armed_window", evFollow.WakeState)
	require.Eventually(t, func() bool { return hits.Load() == 4 }, 2*time.Second, 20*time.Millisecond)

	// Armed window is consumed once used.
	evSecond := eng.OnVoiceTranscript("say hello")
	require.Equal(t, "waiting", evSecond.WakeState)

	// Re-arm and let window expire after 6s.
	_ = eng.OnVoiceTranscript("Octo")
	curTime = curTime.Add(7 * time.Second)
	evExpired := eng.OnVoiceTranscript("say hello")
	require.Equal(t, "waiting", evExpired.WakeState)

	// Comma-separated wake word aliases match any listed trigger phrase.
	cfg.VoiceDetection.WakeWord = "octothorpe, hey octo, dr thorpe"
	evAliasSame := eng.OnVoiceTranscript("Dr. Thorpe, say hello.")
	require.Equal(t, "same_utterance", evAliasSame.WakeState)
	require.Equal(t, "say hello", evAliasSame.Effective)
	require.Len(t, evAliasSame.Matches, 1)
	require.Equal(t, "vc-hello", evAliasSame.Matches[0].CommandID)
	require.Eventually(t, func() bool { return hits.Load() == 5 }, 2*time.Second, 20*time.Millisecond)

	evAliasArm := eng.OnVoiceTranscript("Hey, Octo.")
	require.Equal(t, "armed", evAliasArm.WakeState)
}

func TestVoiceCommandResponseVoicePrecedence(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.VoiceDetection.ResponseVoiceID = "bm_lewis"
	cfg.VoiceDetection.ResponseSpeed = 1.25

	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-default-voice",
			Name:    "Say Hello Default Step",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "s1", Kind: "speak_tts", Enabled: true, Text: "Hello from bot"},
			},
		},
		{
			ID:      "act-override-voice",
			Name:    "Say Hello Explicit Step",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "s2", Kind: "speak_tts", Enabled: true, Text: "Override voice", VoiceID: "af_bella", Speed: 0.90},
			},
		},
	}
	cfg.Bot.Commands = []config.BotCommandDef{
		{ID: "cmd-1", Name: "Chat Hello", Enabled: true, Trigger: "!hello", MatchMode: "exact", ActionID: "act-default-voice"},
	}
	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{ID: "vc-default", Name: "Voice Default", Enabled: true, Phrase: "say hello", MatchMode: "contains", ActionID: "act-default-voice"},
		{ID: "vc-override", Name: "Voice Override", Enabled: true, Phrase: "use bella", MatchMode: "contains", ActionID: "act-override-voice"},
	}

	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	type spokenCall struct {
		text    string
		voiceID string
		speed   float32
	}
	var mu sync.Mutex
	var calls []spokenCall

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		SpeakTTS: func(text, voiceID string, speed float32, priority int, username string) error {
			mu.Lock()
			calls = append(calls, spokenCall{text: text, voiceID: voiceID, speed: speed})
			mu.Unlock()
			return nil
		},
	})
	eng.Start()
	defer func() { _ = eng.Close() }()

	// 1. Voice command with step left on Default uses VoiceDetection.ResponseVoiceID & ResponseSpeed.
	eng.OnVoiceTranscript("say hello")
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(calls) == 1
	}, 2*time.Second, 20*time.Millisecond)
	mu.Lock()
	require.Equal(t, spokenCall{text: "Hello from bot", voiceID: "bm_lewis", speed: 1.25}, calls[0])
	mu.Unlock()

	// 2. Voice command with explicit per-step VoiceID overrides ResponseVoiceID.
	eng.OnVoiceTranscript("use bella")
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(calls) == 2
	}, 2*time.Second, 20*time.Millisecond)
	mu.Lock()
	require.Equal(t, spokenCall{text: "Override voice", voiceID: "af_bella", speed: 0.90}, calls[1])
	mu.Unlock()

	// 3. Chat !command using the exact same action does NOT use ResponseVoiceID (keeps "" -> Global Default).
	eng.OnEvent(&chat.Event{ID: "msg-1", Platform: "twitch", Kind: chat.EventKindMessage, UserName: "alice", Text: "!hello"})
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(calls) == 3
	}, 2*time.Second, 20*time.Millisecond)
	mu.Lock()
	require.Equal(t, spokenCall{text: "Hello from bot", voiceID: "", speed: 0}, calls[2])
	mu.Unlock()
}

func TestSpeakTTSExplicitVoiceModesAndBotOutputRouting(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Bot.Enabled = true
	cfg.VoiceDetection.ResponseVoiceID = "bm_lewis"
	cfg.VoiceDetection.ResponseSpeed = 1.25
	cfg.VoiceDetection.ResponseOutputID = "hp"

	cfg.Bot.Actions = []config.BotActionDef{
		{
			ID:      "act-bot-mode",
			Name:    "Bot Mode",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "s-bot", Kind: "speak_tts", Enabled: true, Text: "Bot mode", VoiceMode: config.TTSVoiceModeBot, AudioOutputID: config.BotVoiceAudioOutputSentinel},
			},
		},
		{
			ID:      "act-bot-primary",
			Name:    "Bot Mode Primary Output",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "s-bot-prim", Kind: "speak_tts", Enabled: true, Text: "Bot primary", VoiceMode: config.TTSVoiceModeBot, AudioOutputID: ""},
			},
		},
		{
			ID:      "act-default-mode",
			Name:    "Default Mode",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "s-def", Kind: "speak_tts", Enabled: true, Text: "Default mode", VoiceMode: config.TTSVoiceModeDefault},
			},
		},
		{
			ID:      "act-custom-mode",
			Name:    "Custom Mode",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "s-cust", Kind: "speak_tts", Enabled: true, Text: "Custom mode", VoiceMode: config.TTSVoiceModeCustom, VoiceID: "af_bella", Speed: 0.9, AudioOutputID: "obs"},
			},
		},
		{
			ID:      "act-legacy",
			Name:    "Legacy Unset",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "s-leg", Kind: "speak_tts", Enabled: true, Text: "Legacy mode"},
			},
		},
		{
			ID:      "act-legacy-speed",
			Name:    "Legacy Speed Only",
			Enabled: true,
			QueueID: "concurrent",
			SubActions: []config.BotSubActionDef{
				{ID: "s-leg-spd", Kind: "speak_tts", Enabled: true, Text: "Legacy speed", Speed: 0.9},
			},
		},
	}
	cfg.Bot.Commands = []config.BotCommandDef{
		{ID: "cmd-bot", Name: "Chat Bot", Enabled: true, Trigger: "!bot", MatchMode: "exact", ActionID: "act-bot-mode"},
		{ID: "cmd-bot-prim", Name: "Chat Bot Prim", Enabled: true, Trigger: "!botprim", MatchMode: "exact", ActionID: "act-bot-primary"},
		{ID: "cmd-custom", Name: "Chat Custom", Enabled: true, Trigger: "!custom", MatchMode: "exact", ActionID: "act-custom-mode"},
		{ID: "cmd-legacy", Name: "Chat Legacy", Enabled: true, Trigger: "!legacy", MatchMode: "exact", ActionID: "act-legacy"},
		{ID: "cmd-legacy-speed", Name: "Chat Legacy Speed", Enabled: true, Trigger: "!legspd", MatchMode: "exact", ActionID: "act-legacy-speed"},
	}
	cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
		{ID: "vc-default", Name: "Voice Default", Enabled: true, Phrase: "force default", MatchMode: "contains", ActionID: "act-default-mode"},
		{ID: "vc-custom", Name: "Voice Custom", Enabled: true, Phrase: "force custom", MatchMode: "contains", ActionID: "act-custom-mode"},
		{ID: "vc-legacy", Name: "Voice Legacy", Enabled: true, Phrase: "run legacy", MatchMode: "contains", ActionID: "act-legacy"},
	}

	st, err := OpenStore(":memory:")
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	type spokenCall struct {
		text     string
		voiceID  string
		speed    float32
		outputID string
	}
	var mu sync.Mutex
	var calls []spokenCall

	eng := NewEngine(st, HostBridge{
		GetConfig: func() *config.Config { return cfg },
		SpeakTTSOnOutput: func(text, voiceID string, speed float32, _ int, _ string, outputID string) error {
			mu.Lock()
			calls = append(calls, spokenCall{text: text, voiceID: voiceID, speed: speed, outputID: outputID})
			mu.Unlock()
			return nil
		},
	})
	eng.Start()
	defer func() { _ = eng.Close() }()

	waitCalls := func(n int) spokenCall {
		require.Eventually(t, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(calls) == n
		}, 2*time.Second, 20*time.Millisecond)
		mu.Lock()
		defer mu.Unlock()
		return calls[n-1]
	}

	// 1. VoiceMode="bot" + AudioOutputID="@bot" works on chat command (not just voice commands).
	eng.OnEvent(&chat.Event{ID: "m1", Platform: "twitch", Kind: chat.EventKindMessage, UserName: "alice", Text: "!bot"})
	require.Equal(t, spokenCall{text: "Bot mode", voiceID: "bm_lewis", speed: 1.25, outputID: "hp"}, waitCalls(1))

	// 2. VoiceMode="bot" + AudioOutputID="" stays on primary output ("").
	eng.OnEvent(&chat.Event{ID: "m2", Platform: "twitch", Kind: chat.EventKindMessage, UserName: "alice", Text: "!botprim"})
	require.Equal(t, spokenCall{text: "Bot primary", voiceID: "bm_lewis", speed: 1.25, outputID: ""}, waitCalls(2))

	// 3. VoiceMode="default" ignores ResponseVoiceID/ResponseSpeed/ResponseOutputID even when triggered by voice command.
	eng.OnVoiceTranscript("force default")
	require.Equal(t, spokenCall{text: "Default mode", voiceID: "", speed: 0, outputID: ""}, waitCalls(3))

	// 4. VoiceMode="custom" uses explicit VoiceID, Speed, and AudioOutputID across both chat and voice triggers.
	eng.OnEvent(&chat.Event{ID: "m3", Platform: "twitch", Kind: chat.EventKindMessage, UserName: "alice", Text: "!custom"})
	require.Equal(t, spokenCall{text: "Custom mode", voiceID: "af_bella", speed: 0.9, outputID: "obs"}, waitCalls(4))
	eng.OnVoiceTranscript("force custom")
	require.Equal(t, spokenCall{text: "Custom mode", voiceID: "af_bella", speed: 0.9, outputID: "obs"}, waitCalls(5))

	// 5. Legacy unset (VoiceMode="", VoiceID="", AudioOutputID="") inherits Bot voice+output on voice commands, keeps "" on chat.
	eng.OnVoiceTranscript("run legacy")
	require.Equal(t, spokenCall{text: "Legacy mode", voiceID: "bm_lewis", speed: 1.25, outputID: "hp"}, waitCalls(6))
	eng.OnEvent(&chat.Event{ID: "m4", Platform: "twitch", Kind: chat.EventKindMessage, UserName: "alice", Text: "!legacy"})
	require.Equal(t, spokenCall{text: "Legacy mode", voiceID: "", speed: 0, outputID: ""}, waitCalls(7))

	// 6. Legacy unset with Speed=0.9 preserves configured speed on chat triggers.
	eng.OnEvent(&chat.Event{ID: "m4b", Platform: "twitch", Kind: chat.EventKindMessage, UserName: "alice", Text: "!legspd"})
	require.Equal(t, spokenCall{text: "Legacy speed", voiceID: "", speed: 0.9, outputID: ""}, waitCalls(8))

	// 7. VoiceMode="bot" + AudioOutputID="@bot" falls back to "" when ResponseVoiceID and ResponseOutputID are cleared.
	cfg.VoiceDetection.ResponseVoiceID = ""
	cfg.VoiceDetection.ResponseSpeed = 0
	cfg.VoiceDetection.ResponseOutputID = ""
	eng.OnEvent(&chat.Event{ID: "m5", Platform: "twitch", Kind: chat.EventKindMessage, UserName: "alice", Text: "!bot"})
	require.Equal(t, spokenCall{text: "Bot mode", voiceID: "", speed: 0, outputID: ""}, waitCalls(9))
}

func TestVoiceCommandPhraseChoiceGroupExpansion(t *testing.T) {
	t.Run("contains matches either expansion", func(t *testing.T) {
		vc := config.BotVoiceCommandDef{Phrase: "(activate, switch to) desktop", MatchMode: "contains"}
		ok, _ := matchVoicePhrase(vc, "please activate desktop now")
		require.True(t, ok)
		ok, _ = matchVoicePhrase(vc, "could you switch to desktop")
		require.True(t, ok)
		ok, _ = matchVoicePhrase(vc, "activate laptop")
		require.False(t, ok)
	})

	t.Run("exact requires full transcript", func(t *testing.T) {
		vc := config.BotVoiceCommandDef{Phrase: "(activate, switch to) desktop", MatchMode: "exact"}
		ok, _ := matchVoicePhrase(vc, "Switch to desktop!")
		require.True(t, ok)
		ok, _ = matchVoicePhrase(vc, "please switch to desktop")
		require.False(t, ok)
	})

	t.Run("phonetic tolerates split tokens per expansion", func(t *testing.T) {
		vc := config.BotVoiceCommandDef{Phrase: "(activate, switch to) desktop", MatchMode: "phonetic"}
		ok, _ := matchVoicePhrase(vc, "switch to desk top")
		require.True(t, ok)
		ok, _ = matchVoicePhrase(vc, "switch to laptop")
		require.False(t, ok)
	})

	t.Run("nested groups expand", func(t *testing.T) {
		vc := config.BotVoiceCommandDef{Phrase: "(turn, switch) (on, off) the lights", MatchMode: "contains"}
		for _, sample := range []string{"turn on the lights", "switch off the lights please"} {
			ok, _ := matchVoicePhrase(vc, sample)
			require.True(t, ok, "expected match for %q", sample)
		}
	})

	t.Run("regex keeps raw phrase", func(t *testing.T) {
		vc := config.BotVoiceCommandDef{Phrase: "(activate, switch to) desktop", MatchMode: "regex"}
		ok, _ := matchVoicePhrase(vc, "activate desktop")
		require.False(t, ok, "choice-group syntax must not expand in regex mode")
		vc.Phrase = "(activate|switch) desktop"
		ok, _ = matchVoicePhrase(vc, "switch desktop")
		require.True(t, ok)
	})

	t.Run("unbalanced parens stay literal", func(t *testing.T) {
		vc := config.BotVoiceCommandDef{Phrase: "(activate desktop", MatchMode: "contains"}
		ok, _ := matchVoicePhrase(vc, "activate desktop")
		require.True(t, ok)
	})

	t.Run("engine fires expanded phrase end to end", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.Bot.Enabled = true
		cfg.Bot.Actions = []config.BotActionDef{
			{
				ID: "act-hello", Name: "Say Hello", Enabled: true, QueueID: "concurrent",
				SubActions: []config.BotSubActionDef{
					{ID: "s1", Kind: "speak_tts", Enabled: true, Text: "Hello there"},
				},
			},
		}
		cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
			{ID: "vc-1", Name: "Greet", Enabled: true, Phrase: "(say, shout) hello", MatchMode: "contains", ActionID: "act-hello"},
		}
		var hits atomic.Int32
		eng := newVoiceMatchTestEngine(t, cfg, &hits)
		ev := eng.OnVoiceTranscript("shout hello")
		require.Len(t, ev.Matches, 1)
		require.True(t, ev.Matches[0].Fired)
		require.Eventually(t, func() bool { return hits.Load() == 1 }, 2*time.Second, 20*time.Millisecond)
	})
}

func TestWakeWordChoiceGroupExpansion(t *testing.T) {
	t.Run("groups expand within aliases", func(t *testing.T) {
		matched, rest := stripWakeWord("hey buddy say hello", "octo, (hey, ok) buddy")
		require.True(t, matched)
		require.Equal(t, "say hello", rest)

		matched, rest = stripWakeWord("ok buddy say hello", "octo, (hey, ok) buddy")
		require.True(t, matched)
		require.Equal(t, "say hello", rest)

		matched, _ = stripWakeWord("hey pal say hello", "octo, (hey, ok) buddy")
		require.False(t, matched)
	})

	t.Run("nested groups and top-level commas", func(t *testing.T) {
		matched, rest := stripWakeWord("ok thingy say hello", "(hey,ok (thing,thingy)), computer")
		require.True(t, matched)
		require.Equal(t, "say hello", rest)

		matched, rest = stripWakeWord("computer say hello", "(hey,ok (thing,thingy)), computer")
		require.True(t, matched)
		require.Equal(t, "say hello", rest)
	})

	t.Run("plain aliases unchanged", func(t *testing.T) {
		matched, rest := stripWakeWord("Dr. Thorpe, say hello.", "octothorpe, hey octo, dr thorpe")
		require.True(t, matched)
		require.Equal(t, "say hello", rest)
	})

	t.Run("engine arms on expanded wake phrase", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.Bot.Enabled = true
		cfg.VoiceDetection.WakeWord = "(hey, ok) computer"
		cfg.VoiceDetection.WakeWindowSec = 6
		cfg.Bot.Actions = []config.BotActionDef{
			{
				ID: "act-hello", Name: "Say Hello", Enabled: true, QueueID: "concurrent",
				SubActions: []config.BotSubActionDef{
					{ID: "s1", Kind: "speak_tts", Enabled: true, Text: "Hello"},
				},
			},
		}
		cfg.Bot.VoiceCommands = []config.BotVoiceCommandDef{
			{ID: "vc-hello", Name: "Hello", Enabled: true, Phrase: "say hello", MatchMode: "contains", ActionID: "act-hello"},
		}
		var hits atomic.Int32
		eng := newVoiceMatchTestEngine(t, cfg, &hits)
		ev := eng.OnVoiceTranscript("Ok, computer, say hello!")
		require.Equal(t, "same_utterance", ev.WakeState)
		require.Len(t, ev.Matches, 1)
		require.True(t, ev.Matches[0].Fired)
	})
}

package app

import "testing"

func TestIsTownCrierExePath(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{path: "TownCrier.exe", want: true},
		{path: "towncrier-core.exe", want: true},
		{path: `C:\Users\mrpou\AppData\Local\Programs\TownCrier\TownCrier.exe`, want: true},
		{path: `C:\Users\mrpou\AppData\Local\com.github.mrpoundsign.towncrier\app\0.4.3-dev\towncrier-core.exe`, want: true},
		{path: `C:/Projects/TownCrier/build/bin/TownCrier.exe`, want: true},
		{path: `  c:/bin/TOWNCRIER-CORE.EXE  `, want: true},
		{path: `C:\Users\mrpou\Downloads\TownCrier-Setup.exe`, want: false},
		{path: `C:\Users\mrpou\AppData\Local\Programs\TownCrier\towncrier-whisper.exe`, want: false},
		{path: `C:\Program Files\Microsoft VS Code\Code.exe`, want: false},
		{path: `C:\Program Files\BraveSoftware\Brave-Browser\Application\brave.exe`, want: false},
		{path: "", want: false},
		{path: "   ", want: false},
	}

	for _, tc := range tests {
		if got := isTownCrierExePath(tc.path); got != tc.want {
			t.Errorf("isTownCrierExePath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestTownCrierWindowPriority(t *testing.T) {
	tests := []struct {
		title string
		want  int
	}{
		{title: "TownCrier v0.4.3-dev — Streamer Neural TTS", want: 3},
		{title: "TownCrier v0.4.3-dev — Launching", want: 2},
		{title: "TownCrier — Main Chat", want: 1},
		{title: "TownCrier v0.4.3-dev — Setup", want: 0},
		{title: "TownCrier v0.4.3-dev — Uninstall", want: 0},
		{title: "TownCrier — Visual Studio Code", want: 1},
		{title: "Google Chrome", want: 0},
		{title: "TownCrier", want: 0},
		{title: "", want: 0},
	}

	for _, tc := range tests {
		if got := townCrierWindowPriority(tc.title); got != tc.want {
			t.Errorf("townCrierWindowPriority(%q) = %d, want %d", tc.title, got, tc.want)
		}
	}

	mainPrio := townCrierWindowPriority("TownCrier v0.4.3-dev — Streamer Neural TTS")
	launchPrio := townCrierWindowPriority("TownCrier v0.4.3-dev — Launching")
	popoutPrio := townCrierWindowPriority("TownCrier — Main Chat")
	if mainPrio <= launchPrio || launchPrio <= popoutPrio || popoutPrio <= 0 {
		t.Fatalf("expected strict priority ordering Main (%d) > Launch (%d) > Popout (%d) > 0", mainPrio, launchPrio, popoutPrio)
	}
}

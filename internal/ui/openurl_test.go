package ui

import (
	"net/url"
	"testing"
)

func TestResolveWindowsShellTarget(t *testing.T) {
	tests := []struct {
		name    string
		rawURL  string
		want    string
		wantErr bool
	}{
		{
			name:   "tiktok profile",
			rawURL: "https://www.tiktok.com/@dance_queen",
			want:   "https://www.tiktok.com/@dance_queen",
		},
		{
			name:   "twitch activate",
			rawURL: "https://www.twitch.tv/activate",
			want:   "https://www.twitch.tv/activate",
		},
		{
			name:   "overlay designer localhost",
			rawURL: "http://127.0.0.1:8765/overlay/designer?tab=chat_tts",
			want:   "http://127.0.0.1:8765/overlay/designer?tab=chat_tts",
		},
		{
			name:   "rfc 8089 file url",
			rawURL: "file:///C:/Users/alice/plugins",
			want:   `C:\Users\alice\plugins`,
		},
		{
			name:   "drive host file url",
			rawURL: "file://C:/Users/alice/plugins",
			want:   `C:\Users\alice\plugins`,
		},
		{
			name:    "empty file url",
			rawURL:  "file://",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			u, err := url.Parse(tc.rawURL)
			if err != nil {
				t.Fatalf("url.Parse(%q): %v", tc.rawURL, err)
			}
			got, err := resolveWindowsShellTarget(u)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("resolveWindowsShellTarget(%q) expected error, got %q", tc.rawURL, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveWindowsShellTarget(%q) unexpected error: %v", tc.rawURL, err)
			}
			if got != tc.want {
				t.Errorf("resolveWindowsShellTarget(%q) = %q, want %q", tc.rawURL, got, tc.want)
			}
		})
	}

	if _, err := resolveWindowsShellTarget(nil); err == nil {
		t.Fatal("resolveWindowsShellTarget(nil) expected error")
	}
}

func TestOpenExternalURLAndLocalPathValidation(t *testing.T) {
	origURLFn := openExternalURLFn
	origPathFn := openLocalPathFn
	t.Cleanup(func() {
		openExternalURLFn = origURLFn
		openLocalPathFn = origPathFn
	})

	var gotURL *url.URL
	openExternalURLFn = func(u *url.URL) error {
		gotURL = u
		return nil
	}
	var gotPath string
	openLocalPathFn = func(p string) error {
		gotPath = p
		return nil
	}

	if err := openExternalURL(nil); err == nil {
		t.Fatal("openExternalURL(nil) expected error")
	}
	if err := openExternalURL(&url.URL{}); err == nil {
		t.Fatal("openExternalURL(empty) expected error")
	}
	wantURL, _ := url.Parse("https://www.tiktok.com/@dance_queen")
	if err := openExternalURL(wantURL); err != nil {
		t.Fatalf("openExternalURL(valid) unexpected error: %v", err)
	}
	if gotURL != wantURL {
		t.Errorf("openExternalURL delegated %v, want %v", gotURL, wantURL)
	}

	if err := openLocalPath("   "); err == nil {
		t.Fatal("openLocalPath(blank) expected error")
	}
	if err := openLocalPath("  C:\\Plugins\\TownCrier  "); err != nil {
		t.Fatalf("openLocalPath(valid) unexpected error: %v", err)
	}
	if gotPath != `C:\Plugins\TownCrier` {
		t.Errorf("openLocalPath delegated %q, want %q", gotPath, `C:\Plugins\TownCrier`)
	}
}

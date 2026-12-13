package chat

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNormalizeTwitchEmoteURL(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "legacy static dark 1.0",
			in:   "https://static-cdn.jtvnw.net/emoticons/v2/25/static/dark/1.0",
			want: "https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/1.0",
		},
		{
			name: "legacy static light 2.0",
			in:   "  https://static-cdn.jtvnw.net/emoticons/v2/emotesv2_abc123/static/light/2.0  ",
			want: "https://static-cdn.jtvnw.net/emoticons/v2/emotesv2_abc123/default/light/2.0",
		},
		{
			name: "already default",
			in:   "https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/1.0",
			want: "https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/1.0",
		},
		{
			name: "non-twitch url untouched",
			in:   "https://files.kick.com/emotes/12345/fullsize",
			want: "https://files.kick.com/emotes/12345/fullsize",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeTwitchEmoteURL(tc.in); got != tc.want {
				t.Fatalf("NormalizeTwitchEmoteURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestEmoteSpanImageURL(t *testing.T) {
	spanFallback := EmoteSpan{ID: "25", Name: "Kappa"}
	if got, want := spanFallback.ImageURL("twitch"), "https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/1.0"; got != want {
		t.Fatalf("twitch fallback = %q, want %q", got, want)
	}

	spanLegacy := EmoteSpan{ID: "25", Name: "Kappa", URL: "https://static-cdn.jtvnw.net/emoticons/v2/25/static/dark/1.0"}
	if got, want := spanLegacy.ImageURL("twitch"), "https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/1.0"; got != want {
		t.Fatalf("twitch legacy = %q, want %q", got, want)
	}

	spanKick := EmoteSpan{ID: "42", Name: "KEKW"}
	if got, want := spanKick.ImageURL("kick"), "https://files.kick.com/emotes/42/fullsize"; got != want {
		t.Fatalf("kick fallback = %q, want %q", got, want)
	}
}

func TestEmoteSpanCheermoteJSONRoundTrip(t *testing.T) {
	orig := EmoteSpan{
		Start:   6,
		End:     14,
		ID:      "cheermote:cheer",
		Name:    "Cheer100",
		OwnerID: "1001",
		URL:     "https://d3aqoihi2n8ty8.cloudfront.net/actions/cheer/dark/animated/100/2.gif",
		Bits:    100,
		Color:   "#9c3ee8",
	}
	raw, err := json.Marshal(orig)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if strings.Contains(string(raw), "1001") || strings.Contains(string(raw), "owner_id") {
		t.Fatalf("expected OwnerID to be omitted from JSON, got %s", raw)
	}
	var decoded EmoteSpan
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	want := orig
	want.OwnerID = ""
	if decoded != want {
		t.Fatalf("round-trip mismatch: got %+v, want %+v", decoded, want)
	}
}

func TestIsPaidOrEventLikeReturnsFalse(t *testing.T) {
	likeEv := &Event{Kind: EventKindLike, Platform: "tiktok", Count: 25, Amount: 25, Currency: "likes"}
	if likeEv.IsPaidOrEvent() {
		t.Fatal("expected EventKindLike.IsPaidOrEvent() to return false")
	}
	cheerEv := &Event{Kind: EventKindCheer, Platform: "twitch", Amount: 100}
	if !cheerEv.IsPaidOrEvent() {
		t.Fatal("expected EventKindCheer.IsPaidOrEvent() to return true")
	}
	redempEv := &Event{Kind: EventKindRedemption, Platform: "twitch", RewardTitle: "Hydrate"}
	if !redempEv.IsPaidOrEvent() {
		t.Fatal("expected EventKindRedemption.IsPaidOrEvent() to return true")
	}
}

func TestNormalizeHexColor(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"#53FC18", "#53fc18"},
		{"  #9146ff  ", "#9146ff"},
		{"FF0033", "#ff0033"},
		{"#fff", ""},
		{"#GGGGGG", ""},
		{"#123456; background:red", ""},
		{"", ""},
	}
	for _, tc := range tests {
		if got := NormalizeHexColor(tc.in); got != tc.want {
			t.Errorf("NormalizeHexColor(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestStripCTCPActionAndShiftEmoteSpans(t *testing.T) {
	tests := []struct {
		name       string
		in         string
		wantText   string
		wantAction bool
		wantRunes  int
	}{
		{name: "plain message", in: "hello world", wantText: "hello world", wantAction: false, wantRunes: 0},
		{name: "wrapped action", in: "\x01ACTION says \"Hello everyone!\"\x01", wantText: "says \"Hello everyone!\"", wantAction: true, wantRunes: 8},
		{name: "unterminated action", in: "\x01ACTION waves", wantText: "waves", wantAction: true, wantRunes: 8},
		{name: "empty action", in: "\x01ACTION \x01", wantText: "", wantAction: true, wantRunes: 8},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotText, gotAction, gotRunes := StripCTCPAction(tc.in)
			if gotText != tc.wantText || gotAction != tc.wantAction || gotRunes != tc.wantRunes {
				t.Fatalf("StripCTCPAction(%q) = (%q, %v, %d), want (%q, %v, %d)",
					tc.in, gotText, gotAction, gotRunes, tc.wantText, tc.wantAction, tc.wantRunes)
			}
		})
	}

	spans := []EmoteSpan{
		{Start: 0, End: 7, Name: "bad"},
		{Start: 8, End: 13, ID: "25", Name: "Kappa"},
		{Start: 14, End: 25, Name: "out-of-bounds"},
	}
	shifted := ShiftEmoteSpans(spans, -8, 10)
	if len(shifted) != 1 || shifted[0].Start != 0 || shifted[0].End != 5 || shifted[0].ID != "25" {
		t.Fatalf("ShiftEmoteSpans = %+v, want single span [0,5] ID=25", shifted)
	}
}

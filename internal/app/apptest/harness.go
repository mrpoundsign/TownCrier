// Package apptest provides httptest-style local platform harnesses for internal/app and UI tests
// so Session instances exercise real connector and OAuth flows without dialing live remote APIs.
package apptest

import (
	"github.com/mrpoundsign/TownCrier/pkg/platform/kick"
	"github.com/mrpoundsign/TownCrier/pkg/platform/kick/kicktest"
	"github.com/mrpoundsign/TownCrier/pkg/platform/tiktok"
	"github.com/mrpoundsign/TownCrier/pkg/platform/tiktok/tiktoktest"
	"github.com/mrpoundsign/TownCrier/pkg/platform/twitch"
	"github.com/mrpoundsign/TownCrier/pkg/platform/twitch/twitchtest"
	"github.com/mrpoundsign/TownCrier/pkg/platform/youtube"
	"github.com/mrpoundsign/TownCrier/pkg/platform/youtube/youtubetest"
)

// PlatformHost is the minimal Session surface required to bind local test platform servers.
type PlatformHost interface {
	TwitchConnector() *twitch.Connector
	KickConnector() *kick.Connector
	YouTubeConnector() *youtube.Connector
	TikTokConnector() *tiktok.Connector
	TwitchOAuth() *twitch.OAuthManager
	TwitchBotOAuth() *twitch.OAuthManager
	KickOAuth() *kick.OAuthManager
	YouTubeOAuth() *youtube.OAuthManager
}

// PlatformHarness owns local loopback test servers for Twitch, Kick, YouTube, and TikTok.
type PlatformHarness struct {
	Twitch  *twitchtest.Server
	Kick    *kicktest.Server
	YouTube *youtubetest.Server
	TikTok  *tiktoktest.Server
}

// NewPlatformHarness starts local test servers for all four supported streaming platforms.
// All channels/users default to offline until explicitly toggled via SetLive.
func NewPlatformHarness() *PlatformHarness {
	return &PlatformHarness{
		Twitch:  twitchtest.NewServer(),
		Kick:    kicktest.NewServer(),
		YouTube: youtubetest.NewServer(),
		TikTok:  tiktoktest.NewServer(),
	}
}

// Bind wires every connector and OAuth manager on host to the local test servers.
func (h *PlatformHarness) Bind(host PlatformHost) {
	if h == nil || host == nil {
		return
	}
	h.Twitch.Bind(host.TwitchConnector())
	h.Twitch.BindOAuth(host.TwitchOAuth())
	h.Twitch.BindOAuth(host.TwitchBotOAuth())

	h.Kick.Bind(host.KickConnector())
	h.Kick.BindOAuth(host.KickOAuth())

	h.YouTube.Bind(host.YouTubeConnector())
	h.YouTube.BindOAuth(host.YouTubeOAuth())

	h.TikTok.Bind(host.TikTokConnector())
}

// Close shuts down all underlying platform test servers.
func (h *PlatformHarness) Close() {
	if h == nil {
		return
	}
	h.Twitch.Close()
	h.Kick.Close()
	h.YouTube.Close()
	h.TikTok.Close()
}

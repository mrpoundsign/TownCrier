//! Local `httptest`-style platform harnesses so `Session` instances exercise real
//! connector and OAuth flows without dialing live remote APIs.
//!
//! Ported from Go `internal/app/apptest/harness.go`.

use tc_platform_kick::{kicktest, Connector as KickConnector, OAuthManager as KickOAuth};
use tc_platform_tiktok::{tiktoktest, Connector as TikTokConnector};
use tc_platform_twitch::{twitchtest, Connector as TwitchConnector, OAuthManager as TwitchOAuth};
use tc_platform_youtube::{
    youtubetest, Connector as YouTubeConnector, OAuthManager as YouTubeOAuth,
};

/// Minimal `Session` surface required to bind local test platform servers.
pub trait PlatformHost {
    fn twitch_connector(&self) -> TwitchConnector;
    fn kick_connector(&self) -> KickConnector;
    fn youtube_connector(&self) -> YouTubeConnector;
    fn tiktok_connector(&self) -> TikTokConnector;
    fn twitch_oauth(&self) -> TwitchOAuth;
    fn twitch_bot_oauth(&self) -> TwitchOAuth;
    fn kick_oauth(&self) -> KickOAuth;
    fn youtube_oauth(&self) -> YouTubeOAuth;
}

/// Owns local loopback test servers for Twitch, Kick, YouTube, and TikTok.
pub struct PlatformHarness {
    pub twitch: twitchtest::Server,
    pub kick: kicktest::Server,
    pub youtube: youtubetest::Server,
    pub tiktok: tiktoktest::Server,
}

impl PlatformHarness {
    /// Starts local test servers for all four supported streaming platforms.
    /// All channels/users default to offline until explicitly toggled via `set_live`.
    pub async fn start() -> Self {
        Self {
            twitch: twitchtest::Server::start().await,
            kick: kicktest::Server::start().await,
            youtube: youtubetest::Server::start().await,
            tiktok: tiktoktest::Server::new(),
        }
    }

    /// Wires every connector and OAuth manager on `host` to the local test servers.
    pub fn bind<H: PlatformHost>(&self, host: &H) {
        self.twitch.bind(&host.twitch_connector());
        self.twitch.bind_oauth(&host.twitch_oauth());
        self.twitch.bind_oauth(&host.twitch_bot_oauth());

        self.kick.bind(&host.kick_connector());
        self.kick.bind_oauth(&host.kick_oauth());

        self.youtube.bind(&host.youtube_connector());
        self.youtube.bind_oauth(&host.youtube_oauth());

        self.tiktok.bind(&host.tiktok_connector());
    }

    /// Shuts down all underlying platform test servers synchronously.
    /// `kicktest::Server` aborts its axum task and sends shutdown on `Drop`.
    pub fn close(&self) {
        self.twitch.close();
        self.tiktok.close();
        // `kicktest::Server` and `youtubetest::Server` abort their axum tasks on Drop.
    }

    /// Gracefully closes all underlying platform test servers from an async context.
    pub async fn close_async(&self) {
        self.twitch.close();
        self.kick.close().await;
        self.tiktok.close();
    }
}

impl Drop for PlatformHarness {
    fn drop(&mut self) {
        self.close();
    }
}

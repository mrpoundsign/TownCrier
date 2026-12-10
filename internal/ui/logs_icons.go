package ui

import (
	"fmt"
	"image/color"
	"maps"
	"math"
	"strings"
	"sync"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/mrpoundsign/TownCrier/internal/eventlog"
	"github.com/mrpoundsign/TownCrier/pkg/phrase"
	"github.com/mrpoundsign/TownCrier/pkg/tts"
)

// Vector SVG resources for platform badges, user role tags, filter status, spoken status, and voice.
var (
	resPlatformTwitch = fyne.NewStaticResource("plat_twitch.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="2" y="2" width="20" height="20" rx="4" fill="#9146FF"/>`+
			`<path d="M7 5L5 8v10h4v3l3-3h3l4-4V5H7zm10 8l-2 2h-3l-2 2v-2H7V7h10v6z" fill="#FFFFFF"/>`+
			`<rect x="11" y="9" width="1.8" height="4" fill="#FFFFFF"/>`+
			`<rect x="14" y="9" width="1.8" height="4" fill="#FFFFFF"/>`+
			`</svg>`))

	resPlatformYouTube = fyne.NewStaticResource("plat_youtube.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="2" y="4" width="20" height="16" rx="4" fill="#EF4444"/>`+
			`<polygon points="10,8 16.5,12 10,16" fill="#FFFFFF"/>`+
			`</svg>`))

	resPlatformTikTok = fyne.NewStaticResource("plat_tiktok.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="2" y="2" width="20" height="20" rx="4" fill="#1E293B" stroke="#475569" stroke-width="1"/>`+
			`<path d="M16 8.2c-1.3-.3-2.3-1.3-2.6-2.6V5h-2.5v9.2c0 1.2-1 2.2-2.2 2.2s-2.2-1-2.2-2.2 1-2.2 2.2-2.2c.3 0 .5 0 .8.1V9.5c-.3 0-.5-.1-.8-.1-2.6 0-4.7 2.1-4.7 4.7S6.1 18.8 8.7 18.8s4.7-2.1 4.7-4.7V9.8c.8.6 1.8.9 2.9.9V8.2H16z" fill="#38BDF8"/>`+
			`</svg>`))

	resTabVoiceSubtitles = fyne.NewStaticResource("tab_voice_subtitles.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="2.5" y="4.5" width="19" height="15" rx="3" fill="none" stroke="#F8FAFC" stroke-width="2"/>`+
			`<path d="M9.8 10.2c-.4-.4-.9-.6-1.5-.6-1.2 0-2 .9-2 2.4s.8 2.4 2 2.4c.6 0 1.1-.2 1.5-.6l1 1c-.6.7-1.5 1.1-2.5 1.1-2.1 0-3.6-1.5-3.6-3.9s1.5-3.9 3.6-3.9c1 0 1.9.4 2.5 1.1l-1 1zm7 0c-.4-.4-.9-.6-1.5-.6-1.2 0-2 .9-2 2.4s.8 2.4 2 2.4c.6 0 1.1-.2 1.5-.6l1 1c-.6.7-1.5 1.1-2.5 1.1-2.1 0-3.6-1.5-3.6-3.9s1.5-3.9 3.6-3.9c1 0 1.9.4 2.5 1.1l-1 1z" fill="#F8FAFC"/>`+
			`</svg>`))

	resTabTranslation = fyne.NewStaticResource("tab_translation.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="2.5" y="4.5" width="19" height="15" rx="3" fill="none" stroke="#F8FAFC" stroke-width="2"/>`+
			`<path d="M7.2 6.8h1.3v1.4h3.6v1.2H11c-.3 1.4-1 2.6-1.9 3.6.9.8 1.9 1.3 3.1 1.7l-.6 1.2c-1.3-.4-2.5-1.1-3.4-2-1 .9-2.2 1.6-3.6 2L4 14.7c1.3-.4 2.4-1 3.3-1.8-.8-.8-1.4-1.9-1.7-3.1l1.1-.3c.3.9.7 1.7 1.3 2.4.6-.8 1.1-1.7 1.3-2.7H4.8V8.2h2.4V6.8z" fill="#F8FAFC"/>`+
			`<path d="M15.4 10.6h1.5l2.8 7.4h-1.4l-.6-1.7h-3l-.6 1.7h-1.4l2.7-7.4zm-.4 4.5h2.2l-1.1-3.1-1.1 3.1z" fill="#F8FAFC"/>`+
			`</svg>`))

	resTabBot = theme.NewThemedResource(fyne.NewStaticResource("tab_bot.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<circle cx="12" cy="2.6" r="1.4" fill="#000000"/>`+
			`<rect x="11" y="3.2" width="2" height="3.2" fill="#000000"/>`+
			`<rect x="1.5" y="10.5" width="2" height="4" rx="1" fill="#000000"/>`+
			`<rect x="20.5" y="10.5" width="2" height="4" rx="1" fill="#000000"/>`+
			`<path fill-rule="evenodd" d="M7.5 6h9A3.5 3.5 0 0 1 20 9.5v6.5A3.5 3.5 0 0 1 16.5 19.5h-9A3.5 3.5 0 0 1 4 16V9.5A3.5 3.5 0 0 1 7.5 6zm0 2A1.5 1.5 0 0 0 6 9.5V16a1.5 1.5 0 0 0 1.5 1.5h9A1.5 1.5 0 0 0 18 16V9.5A1.5 1.5 0 0 0 16.5 8h-9z" fill="#000000"/>`+
			`<circle cx="9.3" cy="11.5" r="1.4" fill="#000000"/>`+
			`<circle cx="14.7" cy="11.5" r="1.4" fill="#000000"/>`+
			`<rect x="8.5" y="14.7" width="7" height="1.7" rx="0.85" fill="#000000"/>`+
			`</svg>`)))

	resTabRulesSafety = fyne.NewStaticResource("tab_rules_safety.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<path d="M12 2.5L4.5 5.8v5.6c0 4.9 3.2 9.4 7.5 10.6 4.3-1.2 7.5-5.7 7.5-10.6V5.8L12 2.5zm0 2.1l5.5 2.4v4.4c0 3.9-2.4 7.5-5.5 8.6-3.1-1.1-5.5-4.7-5.5-8.6V7L12 4.6z" fill="#F8FAFC"/>`+
			`<path d="M10.4 15.2L7.7 12.5l1.3-1.3 1.4 1.4 4.3-4.3 1.3 1.3-5.6 5.6z" fill="#F8FAFC"/>`+
			`</svg>`))

	resIconExternalLink = theme.NewThemedResource(fyne.NewStaticResource("icon_external_link.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<path d="M5 4h6v2H6v12h12v-5h2v5a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2z" fill="#000000"/>`+
			`<path d="M14 4h6v6h-2V7.4l-6.3 6.3-1.4-1.4L16.6 6H14V4z" fill="#000000"/>`+
			`</svg>`)))

	resIconClock = theme.NewThemedResource(fyne.NewStaticResource("icon_clock.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<path fill-rule="evenodd" d="M12 2.5a9.5 9.5 0 1 1 0 19 9.5 9.5 0 0 1 0-19zm0 2a7.5 7.5 0 1 0 0 15 7.5 7.5 0 0 0 0-15z" fill="#000000"/>`+
			`<path d="M11 7h2v5.2l3.4 2-1 1.7L11 13.3V7z" fill="#000000"/>`+
			`</svg>`)))

	resIconMic = theme.NewThemedResource(fyne.NewStaticResource("icon_mic.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="9" y="3" width="6" height="10" rx="3" fill="#000000"/>`+
			`<path d="M6.5 11a5.5 5.5 0 0 0 11 0h2a7.5 7.5 0 0 1-6.5 7.4V20h3v2H8v-2h3v-1.6A7.5 7.5 0 0 1 4.5 11h2z" fill="#000000"/>`+
			`</svg>`)))

	resIconBan = theme.NewThemedResource(fyne.NewStaticResource("icon_ban.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<path fill-rule="evenodd" d="M12 2.5a9.5 9.5 0 1 1 0 19 9.5 9.5 0 0 1 0-19zm-5.9 4.8A7.5 7.5 0 0 0 16.7 17.9L6.1 7.3zm1.4-1.4L18.1 16.5A7.5 7.5 0 0 0 7.5 5.9z" fill="#000000"/>`+
			`</svg>`)))

	resIconVolumeSlash = theme.NewThemedResource(fyne.NewStaticResource("icon_volume_slash.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<path d="M3 9v6h4l5 4V5L7 9H3z" fill="#000000"/>`+
			`<path d="M16.4 9.5L15 10.9 17.1 13 15 15.1l1.4 1.4 2.1-2.1 2.1 2.1 1.4-1.4-2.1-2.1 2.1-2.1-1.4-1.4-2.1 2.1-2.1-2.1z" fill="#000000"/>`+
			`</svg>`)))

	resIconTrashMuted = fyne.NewStaticResource("icon_trash_muted.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<path d="M9 3.5h6l1 1.5h4v2H4V5h4l1-1.5zM6 8.5h12l-1 11a1.5 1.5 0 0 1-1.5 1.5h-7A1.5 1.5 0 0 1 7 19.5l-1-11zm3.5 2.5v7h1.8v-7H9.5zm3.2 0v7h1.8v-7h-1.8z" fill="#94A3B8"/>`+
			`</svg>`))

	resTabOverlays = fyne.NewStaticResource("tab_overlays.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="3" y="4" width="14" height="11" rx="2.5" fill="none" stroke="#F8FAFC" stroke-width="2"/>`+
			`<path d="M7 18.5h12.5a2 2 0 0 0 2-2V8.5" fill="none" stroke="#F8FAFC" stroke-width="2" stroke-linecap="round"/>`+
			`<path d="M6.5 9h7M6.5 12h4.5" stroke="#F8FAFC" stroke-width="1.8" stroke-linecap="round"/>`+
			`</svg>`))

	resTabLogStorage = fyne.NewStaticResource("tab_log_storage.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<ellipse cx="12" cy="6.2" rx="7.5" ry="2.8" fill="none" stroke="#F8FAFC" stroke-width="2"/>`+
			`<path d="M4.5 6.2v11.6c0 1.55 3.36 2.8 7.5 2.8s7.5-1.25 7.5-2.8V6.2" fill="none" stroke="#F8FAFC" stroke-width="2"/>`+
			`<path d="M4.5 12c0 1.55 3.36 2.8 7.5 2.8s7.5-1.25 7.5-2.8" fill="none" stroke="#F8FAFC" stroke-width="2"/>`+
			`</svg>`))

	resTabPlugins = fyne.NewStaticResource("tab_plugins.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<path d="M9.5 4.5a2 2 0 0 1 4 0v1h3.5a1.5 1.5 0 0 1 1.5 1.5v3.5h1a2 2 0 0 1 0 4h-1V18a1.5 1.5 0 0 1-1.5 1.5H13.5v-1a2 2 0 0 0-4 0v1H6A1.5 1.5 0 0 1 4.5 18v-3.5h1a2 2 0 0 0 0-4h-1V7A1.5 1.5 0 0 1 6 5.5h3.5v-1z" fill="none" stroke="#F8FAFC" stroke-width="1.9" stroke-linejoin="round"/>`+
			`</svg>`))

	resTabAudioDevices = fyne.NewStaticResource("tab_audio_devices.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<path d="M6 4v16M12 4v16M18 4v16" stroke="#F8FAFC" stroke-width="1.9" stroke-linecap="round"/>`+
			`<circle cx="6" cy="9" r="2.2" fill="#0F172A" stroke="#38BDF8" stroke-width="1.9"/>`+
			`<circle cx="12" cy="15" r="2.2" fill="#0F172A" stroke="#38BDF8" stroke-width="1.9"/>`+
			`<circle cx="18" cy="10" r="2.2" fill="#0F172A" stroke="#38BDF8" stroke-width="1.9"/>`+
			`</svg>`))

	resTabSpeechRec = fyne.NewStaticResource("tab_speech_rec.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="9" y="3" width="6" height="10" rx="3" fill="none" stroke="#F8FAFC" stroke-width="1.9"/>`+
			`<path d="M6 11a6 6 0 0 0 12 0M12 17v4M8.5 21h7" fill="none" stroke="#F8FAFC" stroke-width="1.9" stroke-linecap="round"/>`+
			`</svg>`))

	resStatusDotAmber = fyne.NewStaticResource("status_dot_amber.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" width="16" height="16">`+
			`<circle cx="8" cy="8" r="5" fill="#F59E0B"/>`+
			`</svg>`))

	resStatusDotSlate = fyne.NewStaticResource("status_dot_slate.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" width="16" height="16">`+
			`<circle cx="8" cy="8" r="4.8" fill="none" stroke="#94A3B8" stroke-width="2.2"/>`+
			`</svg>`))

	resPlatformKick = fyne.NewStaticResource("plat_kick.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="2" y="2" width="20" height="20" rx="4" fill="#53FC18"/>`+
			`<path d="M7 6h3v4.5L14 6h3.5l-5 5.5L17.8 18H14l-4-5v5H7V6z" fill="#0F172A"/>`+
			`</svg>`))

	resPlatformGeneric = fyne.NewStaticResource("plat_generic.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="2" y="2" width="20" height="20" rx="4" fill="#334155"/>`+
			`<circle cx="12" cy="12" r="6" fill="#38BDF8"/>`+
			`</svg>`))

	resPlatformAll = fyne.NewStaticResource("plat_all.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="2" y="2" width="20" height="20" rx="4" fill="#1E293B" stroke="#38BDF8" stroke-width="1.2"/>`+
			`<circle cx="12" cy="12" r="6.5" fill="none" stroke="#38BDF8" stroke-width="1.6"/>`+
			`<ellipse cx="12" cy="12" rx="3" ry="6.5" fill="none" stroke="#38BDF8" stroke-width="1.4"/>`+
			`<line x1="5.5" y1="12" x2="18.5" y2="12" stroke="#38BDF8" stroke-width="1.4"/>`+
			`</svg>`))

	resPlatformSTT = fyne.NewStaticResource("plat_stt.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="2" y="2" width="20" height="20" rx="4" fill="#0284C7"/>`+
			`<rect x="9.5" y="4.5" width="5" height="8.5" rx="2.5" fill="#FFFFFF"/>`+
			`<path d="M7 11a5 5 0 0 0 10 0h1.8a6.8 6.8 0 0 1-5.9 6.7V19.5h2.6V21H8.5v-1.5h2.6v-1.8A6.8 6.8 0 0 1 5.2 11H7z" fill="#FFFFFF"/>`+
			`</svg>`))

	// User Role / Tag Icons
	resRoleBroadcaster = fyne.NewStaticResource("role_broadcaster.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="2" y="2" width="20" height="20" rx="4" fill="#EF4444"/>`+
			`<polygon points="4,17 6,8 10,12 12,6 14,12 18,8 20,17" fill="#FDE047"/>`+
			`</svg>`))

	resRoleModerator = fyne.NewStaticResource("role_moderator.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="2" y="2" width="20" height="20" rx="4" fill="#22C55E"/>`+
			`<path d="M12 4L5 7v5c0 4.5 3 8.5 7 9.8 4-1.3 7-5.3 7-9.8V7l-7-3zm-1.2 12.2L7.3 12.7l1.4-1.4 2.1 2.1 4.5-4.5 1.4 1.4-5.9 5.9z" fill="#FFFFFF"/>`+
			`</svg>`))

	resRoleVIP = fyne.NewStaticResource("role_vip.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="2" y="2" width="20" height="20" rx="4" fill="#EC4899"/>`+
			`<polygon points="12,4 19,10 12,20 5,10" fill="#FFFFFF"/>`+
			`</svg>`))

	resRoleSubscriber = fyne.NewStaticResource("role_subscriber.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="2" y="2" width="20" height="20" rx="4" fill="#8B5CF6"/>`+
			`<polygon points="12,4 14.5,9.2 20,10 16,14 17,19.5 12,16.8 7,19.5 8,14 4,10 9.5,9.2" fill="#FDE047"/>`+
			`</svg>`))

	resRoleFollower = fyne.NewStaticResource("role_follower.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="2" y="2" width="20" height="20" rx="4" fill="#0EA5E9"/>`+
			`<path d="M12 18.5l-1.1-1C6.8 13.8 4.5 11.7 4.5 9.1 4.5 7 6.2 5.5 8.3 5.5c1.2 0 2.4.6 3.7 1.8 1.3-1.2 2.5-1.8 3.7-1.8 2.1 0 3.8 1.5 3.8 3.6 0 2.6-2.3 4.7-6.4 8.4l-1.1 1z" fill="#FFFFFF"/>`+
			`</svg>`))

	resRolePaidEvent = fyne.NewStaticResource("role_paid.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="2" y="2" width="20" height="20" rx="4" fill="#F59E0B"/>`+
			`<circle cx="12" cy="12" r="6" fill="#FEF08A"/>`+
			`<rect x="11" y="8" width="2" height="8" fill="#B45309"/>`+
			`</svg>`))

	resEventFollow = fyne.NewStaticResource("event_follow.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="2" y="2" width="20" height="20" rx="4" fill="#F43F5E"/>`+
			`<path d="M12 18.5l-1.1-1C6.8 13.8 4.5 11.7 4.5 9.1 4.5 7 6.2 5.5 8.3 5.5c1.2 0 2.4.6 3.7 1.8 1.3-1.2 2.5-1.8 3.7-1.8 2.1 0 3.8 1.5 3.8 3.6 0 2.6-2.3 4.7-6.4 8.4l-1.1 1z" fill="#FFFFFF"/>`+
			`</svg>`))

	resEventSub = fyne.NewStaticResource("event_sub.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="2" y="2" width="20" height="20" rx="4" fill="#7C3AED"/>`+
			`<path d="M5 16.5L6.5 8.5L10.5 12L12 7L13.5 12L17.5 8.5L19 16.5H5ZM5 18H19V19.5H5V18Z" fill="#FDE047"/>`+
			`</svg>`))

	resEventCheer = fyne.NewStaticResource("event_cheer.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="2" y="2" width="20" height="20" rx="4" fill="#F59E0B"/>`+
			`<polygon points="12,4 19,11 12,20 5,11" fill="#FEF08A"/>`+
			`</svg>`))

	resEventJewel = fyne.NewStaticResource("event_jewel.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="2" y="2" width="20" height="20" rx="4" fill="#7F1D1D"/>`+
			`<polygon points="7,5 17,5 20,10 12,20 4,10" fill="#EF4444"/>`+
			`<polygon points="7,5 17,5 15,10 9,10" fill="#FCA5A5"/>`+
			`<polygon points="4,10 9,10 12,20" fill="#DC2626"/>`+
			`<polygon points="15,10 20,10 12,20" fill="#B91C1C"/>`+
			`</svg>`))

	resEventRaid = fyne.NewStaticResource("event_raid.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="2" y="2" width="20" height="20" rx="4" fill="#0284C7"/>`+
			`<polygon points="13,4 6,13 11,13 10,20 18,11 13,11" fill="#FDE047"/>`+
			`</svg>`))

	resEventRedemption = fyne.NewStaticResource("event_redemption.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="2" y="2" width="20" height="20" rx="4" fill="#10B981"/>`+
			`<circle cx="12" cy="12" r="6" fill="#FFFFFF"/>`+
			`<circle cx="12" cy="12" r="3" fill="#10B981"/>`+
			`</svg>`))

	resEventStreak = fyne.NewStaticResource("event_streak.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="2" y="2" width="20" height="20" rx="4" fill="#EA580C"/>`+
			`<path d="M13.5 4.5c.3 2.3-1 3.8-2.2 5.2-1.2 1.4-2 2.8-2 4.5 0 2.6 2.1 4.8 4.7 4.8s4.7-2.2 4.7-4.8c0-2.5-1.5-4.8-3.2-6.2-.4 1.3-1.2 2-2 2.2.5-1.5.5-3.7 0-5.7z" fill="#FDE047"/>`+
			`</svg>`))

	// Passed Filters Icons
	resFilterPassed = fyne.NewStaticResource("filter_passed.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<circle cx="12" cy="12" r="10" fill="#22C55E"/>`+
			`<path d="M9.5 16.2L5.8 12.5l1.4-1.4 2.3 2.3 6.3-6.3 1.4 1.4-7.7 7.7z" fill="#FFFFFF"/>`+
			`</svg>`))

	resFilterBlocked = fyne.NewStaticResource("filter_blocked.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<circle cx="12" cy="12" r="10" fill="#EF4444"/>`+
			`<path d="M16.2 9.2L13.4 12l2.8 2.8-1.4 1.4L12 13.4l-2.8 2.8-1.4-1.4L10.6 12 7.8 9.2l1.4-1.4L12 10.6l2.8-2.8 1.4 1.4z" fill="#FFFFFF"/>`+
			`</svg>`))

	resFilterMod = fyne.NewStaticResource("filter_mod.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<path d="M12 2L4 5v6.1c0 5 3.4 9.7 8 10.9 4.6-1.2 8-5.9 8-10.9V5l-8-3z" fill="#38BDF8"/>`+
			`</svg>`))

	// Spoken / Queue Outcome Icons
	resSpokenYes = fyne.NewStaticResource("spoken_yes.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<path d="M3 9v6h4l5 5V4L7 9H3zm13.5 3c0-1.77-1.02-3.29-2.5-4.03v8.05c1.48-.73 2.5-2.25 2.5-4.02zM14 3.23v2.06c2.89.86 5 3.54 5 6.71s-2.11 5.85-5 6.71v2.06c4.01-.91 7-4.49 7-8.77s-2.99-7.86-7-8.77z" fill="#22C55E"/>`+
			`</svg>`))

	resSpokenQueued = fyne.NewStaticResource("spoken_queued.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<circle cx="12" cy="12" r="10" fill="#0284C7"/>`+
			`<path d="M11 6h2v6l4.2 2.5-1 1.7L11 13V6z" fill="#FFFFFF"/>`+
			`</svg>`))

	resSpokenStale = fyne.NewStaticResource("spoken_stale.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<circle cx="12" cy="12" r="10" fill="#F59E0B"/>`+
			`<path d="M11 6h2v6l4 2.4-1 1.6L11 13V6z" fill="#0F172A"/>`+
			`</svg>`))

	resSpokenPanic = fyne.NewStaticResource("spoken_panic.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<path d="M16.5 12c0-1.77-1.02-3.29-2.5-4.03v2.21l2.45 2.45c.03-.2.05-.41.05-.63zm2.5 0c0 .94-.2 1.82-.54 2.64l1.51 1.51C20.63 14.91 21 13.5 21 12c0-4.28-2.99-7.86-7-8.77v2.06c2.89.86 5 3.54 5 6.71zM4.27 3L3 4.27 7.73 9H3v6h4l5 5v-6.73l4.25 4.25c-.67.52-1.42.93-2.25 1.18v2.06c1.38-.31 2.63-.95 3.69-1.81L19.73 21 21 19.73l-9-9L4.27 3zM12 4L9.91 6.09 12 8.18V4z" fill="#EF4444"/>`+
			`</svg>`))

	resSpokenSkipped = fyne.NewStaticResource("spoken_skipped.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<path d="M6 18l8.5-6L6 6v12zM16 6v12h2V6h-2z" fill="#F59E0B"/>`+
			`</svg>`))

	resSpokenNo = fyne.NewStaticResource("spoken_no.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<circle cx="12" cy="12" r="8" fill="#334155"/>`+
			`<rect x="7" y="11" width="10" height="2" fill="#94A3B8"/>`+
			`</svg>`))

	// Voice Icons
	resVoiceActive = fyne.NewStaticResource("voice_active.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<path d="M12 14c1.66 0 3-1.34 3-3V5c0-1.66-1.34-3-3-3S9 3.34 9 5v6c0 1.66 1.34 3 3 3zm5.91-3c-.49 0-.9.36-.98.85C16.52 14.2 14.47 16 12 16s-4.52-1.8-4.93-4.15c-.08-.49-.49-.85-.98-.85-.61 0-1.09.54-1 1.14.49 3 2.89 5.35 5.91 5.78V20c0 .55.45 1 1 1s1-.45 1-1v-2.08c3.02-.43 5.42-2.78 5.91-5.78.1-.6-.39-1.14-1-1.14z" fill="#38BDF8"/>`+
			`</svg>`))

	resVoiceUnassigned = fyne.NewStaticResource("voice_unassigned.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<path d="M12 14c1.66 0 3-1.34 3-3V5c0-1.66-1.34-3-3-3S9 3.34 9 5v6c0 1.66 1.34 3 3 3zm5.91-3c-.49 0-.9.36-.98.85C16.52 14.2 14.47 16 12 16s-4.52-1.8-4.93-4.15c-.08-.49-.49-.85-.98-.85-.61 0-1.09.54-1 1.14.49 3 2.89 5.35 5.91 5.78V20c0 .55.45 1 1 1s1-.45 1-1v-2.08c3.02-.43 5.42-2.78 5.91-5.78.1-.6-.39-1.14-1-1.14z" fill="#64748B"/>`+
			`</svg>`))

	// Moderation & AutoMod Held-for-Review Icons
	resBtnHeldAllow = fyne.NewStaticResource("btn_held_allow.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 24" width="64" height="24">`+
			`<rect x="1" y="1" width="62" height="22" rx="4" fill="#16A34A"/>`+
			`<path d="M12.5 16.2L8.8 12.5l1.4-1.4 2.3 2.3 5.3-5.3 1.4 1.4-6.7 6.7z" fill="#FFFFFF"/>`+
			`<text x="23" y="16" font-family="Segoe UI, Arial, sans-serif" font-size="11" font-weight="bold" fill="#FFFFFF">Allow</text>`+
			`</svg>`))

	resBtnHeldDeny = fyne.NewStaticResource("btn_held_deny.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 62 24" width="62" height="24">`+
			`<rect x="1" y="1" width="60" height="22" rx="4" fill="#E11D48"/>`+
			`<path d="M17.2 9.2L14.4 12l2.8 2.8-1.4 1.4L13 13.4l-2.8 2.8-1.4-1.4L11.6 12 8.8 9.2l1.4-1.4L13 10.6l2.8-2.8 1.4 1.4z" fill="#FFFFFF"/>`+
			`<text x="22" y="16" font-family="Segoe UI, Arial, sans-serif" font-size="11" font-weight="bold" fill="#FFFFFF">Deny</text>`+
			`</svg>`))

	resModTimeout = fyne.NewStaticResource("mod_timeout.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="1.5" y="1.5" width="21" height="21" rx="4" fill="#1E293B" stroke="#475569" stroke-width="1.2"/>`+
			`<rect x="9.5" y="4.2" width="5" height="1.6" rx="0.8" fill="#E2E8F0"/>`+
			`<path d="M12 7a6.5 6.5 0 1 0 6.5 6.5A6.5 6.5 0 0 0 12 7zm0 11.2a4.7 4.7 0 1 1 4.7-4.7 4.7 4.7 0 0 1-4.7 4.7zm-.8-7.7h1.6v3.4l2.4 1.4-.8 1.3-3.2-1.9V10.5z" fill="#E2E8F0"/>`+
			`</svg>`))

	resModBan = fyne.NewStaticResource("mod_ban.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<rect x="1.5" y="1.5" width="21" height="21" rx="4" fill="#2A1620" stroke="#7F293B" stroke-width="1.2"/>`+
			`<circle cx="12" cy="12" r="6.2" fill="none" stroke="#F87171" stroke-width="2.1"/>`+
			`<line x1="7.7" y1="16.3" x2="16.3" y2="7.7" stroke="#F87171" stroke-width="2.1" stroke-linecap="round"/>`+
			`</svg>`))

	resFilterHeld = fyne.NewStaticResource("filter_held.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<path d="M12 2L4 5v6.1c0 5 3.4 9.7 8 10.9 4.6-1.2 8-5.9 8-10.9V5l-8-3z" fill="#F59E0B"/>`+
			`<rect x="11" y="7" width="2" height="6" rx="1" fill="#0F172A"/>`+
			`<circle cx="12" cy="16" r="1.3" fill="#0F172A"/>`+
			`</svg>`))

	// Translation Node Health Icons
	resNodeHealthy = fyne.NewStaticResource("node_healthy.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<circle cx="12" cy="12" r="10" fill="#10B981"/>`+
			`<path d="M9.5 16.2L5.8 12.5l1.4-1.4 2.3 2.3 6.3-6.3 1.4 1.4-7.7 7.7z" fill="#FFFFFF"/>`+
			`</svg>`))

	resNodeBackoff = fyne.NewStaticResource("node_backoff.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<circle cx="12" cy="12" r="10" fill="#F59E0B"/>`+
			`<path d="M11 6h2v6l4.2 2.5-1 1.7L11 13V6z" fill="#0F172A"/>`+
			`</svg>`))

	resNodeDisabled = fyne.NewStaticResource("node_disabled.svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`+
			`<circle cx="12" cy="12" r="9" fill="#334155" stroke="#64748B" stroke-width="1.5"/>`+
			`<rect x="7.5" y="11" width="9" height="2" rx="1" fill="#94A3B8"/>`+
			`</svg>`))
)

// platformIconAndTip returns the SVG icon resource and tooltip description for a platform.
func platformIconAndTip(platform string) (fyne.Resource, string) {
	var name string
	var res fyne.Resource
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "twitch":
		name = "Twitch"
		res = resPlatformTwitch
	case "youtube":
		name = "YouTube"
		res = resPlatformYouTube
	case "tiktok":
		name = "TikTok"
		res = resPlatformTikTok
	case "kick":
		name = "Kick"
		res = resPlatformKick
	case "stt":
		name = "Voice (STT)"
		res = resPlatformSTT
	default:
		if platform == "" {
			name = "Unknown Platform"
		} else {
			name = strings.ToUpper(platform)
		}
		res = resPlatformGeneric
	}

	return res, "Service: " + name
}

// platformIconResource returns the platform SVG icon resource for the given platform identifier.
func platformIconResource(platform string) fyne.Resource {
	res, _ := platformIconAndTip(platform)
	return res
}

// entryPlatformIconAndTip returns the platform SVG icon and an enriched hover tooltip
// that includes stream orientation (Vertical/Horizontal), title, and video ID when present.
func entryPlatformIconAndTip(e eventlog.Entry) (fyne.Resource, string) {
	res, tip := platformIconAndTip(e.Platform)
	orient := strings.ToLower(strings.TrimSpace(e.StreamOrientation))
	switch orient {
	case "vertical":
		tip += " (Vertical)"
	case "horizontal":
		tip += " (Horizontal)"
	}
	title := strings.TrimSpace(e.StreamTitle)
	sid := strings.TrimSpace(e.StreamID)
	switch {
	case title != "" && sid != "":
		tip += "\nStream: " + title + " (" + sid + ")"
	case title != "":
		tip += "\nStream: " + title
	case sid != "":
		tip += "\nStream: " + sid
	}
	return res, tip
}

// userRoleIcons returns compact hoverable role/tag icons for a log entry at the active chat scale.
func (v *LogsView) userRoleIcons(e eventlog.Entry) []fyne.CanvasObject {
	return v.userRoleIconsAtScale(e, v.chatScaleFactor())
}

// userRoleIconsAtScale returns compact hoverable role/tag icons for a log entry at an explicit scale.
func (v *LogsView) userRoleIconsAtScale(e eventlog.Entry, scale float32) []fyne.CanvasObject {
	var icons []fyne.CanvasObject
	seen := make(map[string]bool)
	icS := chatIconScale(scale)
	iconSz := fyne.NewSize(16*icS, 16*icS)

	for _, rawRole := range e.Roles {
		r := strings.ToLower(strings.TrimSpace(rawRole))
		switch r {
		case "broadcaster", "streamer", "owner":
			if !seen["broadcaster"] {
				seen["broadcaster"] = true
				icons = append(icons, v.newHoverIcon(resRoleBroadcaster, iconSz, "Tag: Broadcaster / Streamer", nil))
			}
		case "moderator", "mod":
			if !seen["moderator"] {
				seen["moderator"] = true
				icons = append(icons, v.newHoverIcon(resRoleModerator, iconSz, "Tag: Moderator", nil))
			}
		case "vip":
			if !seen["vip"] {
				seen["vip"] = true
				icons = append(icons, v.newHoverIcon(resRoleVIP, iconSz, "Tag: VIP", nil))
			}
		case "subscriber", "sub", "founder", "member":
			if !seen["subscriber"] {
				seen["subscriber"] = true
				icons = append(icons, v.newHoverIcon(resRoleSubscriber, iconSz, "Tag: Subscriber / Member", nil))
			}
		case "follower":
			if !seen["follower"] {
				seen["follower"] = true
				icons = append(icons, v.newHoverIcon(resRoleFollower, iconSz, "Tag: Follower", nil))
			}
		}
	}

	kindLower := strings.ToLower(strings.TrimSpace(e.Kind))
	if e.IsPaidOrEvent || (kindLower != "" && kindLower != "message" && kindLower != "chat" && kindLower != "moderation" && kindLower != "stt") {
		evIcon := resRolePaidEvent
		switch kindLower {
		case "follow", "share":
			evIcon = resEventFollow
		case "sub", "resub", "gift_sub", "gift_redemption", "sub_upgrade", "membership", "gift_membership":
			evIcon = resEventSub
		case "gift":
			if strings.EqualFold(e.Platform, "youtube") || strings.EqualFold(e.Currency, "Jewels") || strings.EqualFold(e.Currency, "Jewel") {
				evIcon = resEventJewel
			} else {
				evIcon = resEventCheer
			}
		case "cheer", "bits_badge_tier", "superchat", "supersticker", "super_chat", "super_sticker", "charity_donation":
			evIcon = resEventCheer
		case "raid", "announcement":
			evIcon = resEventRaid
		case "redemption":
			evIcon = resEventRedemption
		case "watch_streak":
			evIcon = resEventStreak
		}
		tip := "Stream Event: " + strings.ToUpper(e.Kind)
		if e.Recipient != "" {
			tip += fmt.Sprintf(" (to @%s)", e.Recipient)
		}
		if e.SubTier != "" {
			tip += fmt.Sprintf(" [%s]", e.SubTier)
		}
		if e.Amount > 0 {
			if e.Currency != "" {
				tip += fmt.Sprintf(" (%.0f %s)", e.Amount, e.Currency)
			} else {
				tip += fmt.Sprintf(" (%.0f)", e.Amount)
			}
		}
		if e.Months > 0 {
			tip += fmt.Sprintf(" (%d months)", e.Months)
		}
		if e.Count > 0 {
			tip += fmt.Sprintf(" (x%d)", e.Count)
		}
		icons = append(icons, v.newHoverIcon(evIcon, iconSz, tip, nil))
	}

	return icons
}

// filterStatusIconAndTip returns the icon and mouse-over tooltip for the Passed Filters column.
func filterStatusIconAndTip(e eventlog.Entry) (fyne.Resource, string) {
	if e.Kind == "stt" || e.Outcome == eventlog.OutcomeSTT {
		tip := "Speech-to-Text (Microphone)"
		if e.OutcomeDetail != "" {
			tip += ": " + e.OutcomeDetail
		}
		return resFilterMod, tip
	}
	if e.Kind == "moderation" || e.Outcome == eventlog.OutcomeModerationEvent {
		tip := "Moderation Sync Event"
		if e.OutcomeDetail != "" {
			tip += ": " + e.OutcomeDetail
		}
		return resFilterMod, tip
	}
	if e.Outcome == eventlog.OutcomeHeldForReview {
		tip := "Held for Review (Twitch AutoMod / Blocked Term)"
		if e.OutcomeDetail != "" {
			tip += ": " + e.OutcomeDetail
		}
		return resFilterHeld, tip
	}
	if e.PassedFilters {
		return resFilterPassed, "Passed Filters: Yes (Eligible for TTS Queue)"
	}
	tip := "Passed Filters: No — " + eventlog.OutcomeDisplayLabel(e.Outcome)
	if e.OutcomeDetail != "" {
		tip += " (" + e.OutcomeDetail + ")"
	}
	return resFilterBlocked, tip
}

// spokenStatusIconAndTip returns the icon and mouse-over tooltip for the Spoken / Queue Fate column.
func spokenStatusIconAndTip(e eventlog.Entry) (fyne.Resource, string) {
	if e.Spoken || e.Outcome == eventlog.OutcomeSpoken {
		tip := "Spoken: Yes"
		if e.Speed > 0 {
			tip += fmt.Sprintf(" (%.2fx speed)", e.Speed)
		}
		return resSpokenYes, tip
	}

	switch e.Outcome {
	case eventlog.OutcomeQueued:
		return resSpokenQueued, "Spoken: Pending in Speech Queue"
	case eventlog.OutcomeDroppedStale:
		tip := "Spoken: No — Catch-Up Dropped (>30s stale TTL in queue)"
		if e.OutcomeDetail != "" {
			tip += ": " + e.OutcomeDetail
		}
		return resSpokenStale, tip
	case eventlog.OutcomeDroppedPanic:
		return resSpokenPanic, "Spoken: No — Aborted by Emergency Panic Mute"
	case eventlog.OutcomeErrorTTS:
		tip := "Spoken: No — TTS / Audio Playback Error"
		if e.OutcomeDetail != "" {
			tip += ": " + e.OutcomeDetail
		}
		return resSpokenPanic, tip
	case eventlog.OutcomeDroppedModeration, eventlog.OutcomeSkipped:
		tip := "Spoken: No — " + eventlog.OutcomeDisplayLabel(e.Outcome)
		if e.OutcomeDetail != "" {
			tip += " (" + e.OutcomeDetail + ")"
		}
		return resSpokenSkipped, tip
	case eventlog.OutcomeTTSDisabled:
		tip := "Spoken: No — Text-to-Speech (TTS) Disabled in Settings"
		if e.OutcomeDetail != "" {
			tip += ": " + e.OutcomeDetail
		}
		return resSpokenNo, tip
	case eventlog.OutcomeSTT:
		tip := "Microphone Speech-to-Text (Not queued for TTS)"
		if e.OutcomeDetail != "" {
			tip += " — " + e.OutcomeDetail
		}
		return resSpokenNo, tip
	default:
		return resSpokenNo, "Spoken: No (Filtered before reaching queue)"
	}
}

// voiceStatusIconAndTip returns the icon and mouse-over tooltip for the Voice column.
func voiceStatusIconAndTip(e eventlog.Entry) (fyne.Resource, string) {
	if e.Kind == "stt" || e.Outcome == eventlog.OutcomeSTT {
		return resVoiceActive, "Speech-to-Text (Microphone)"
	}
	canAssign := e.UserName != "" && e.Kind != "moderation" && e.Kind != "stt"
	if e.VoiceID != "" {
		voiceName := tts.VoiceDisplayName(e.VoiceID)
		tip := "Voice: " + voiceName
		if e.Speed > 0 {
			tip += fmt.Sprintf(" @ %.2fx", e.Speed)
		}
		if canAssign {
			tip += " — Click to assign chatter voice"
		}
		return resVoiceActive, tip
	}
	if canAssign {
		return resVoiceUnassigned, "Voice: None (Filtered) — Click to assign chatter voice"
	}
	return resVoiceUnassigned, "Voice: N/A"
}

// hoverIconWidget is a fixed-size SVG icon widget with mouse-over tooltip and optional click handler.
type hoverIconWidget struct {
	widget.BaseWidget
	res     fyne.Resource
	minSize fyne.Size
	tooltip string
	onHover func(obj fyne.CanvasObject, tip string, hovered bool)
	onTap   func()
}

var (
	_ fyne.Widget        = (*hoverIconWidget)(nil)
	_ desktop.Hoverable  = (*hoverIconWidget)(nil)
	_ desktop.Cursorable = (*hoverIconWidget)(nil)
	_ fyne.Tappable      = (*hoverIconWidget)(nil)
)

func (v *LogsView) newHoverIcon(res fyne.Resource, size fyne.Size, tooltip string, onTap func()) *hoverIconWidget {
	w := &hoverIconWidget{
		res:     res,
		minSize: size,
		tooltip: tooltip,
		onHover: v.showTooltipForObject,
		onTap:   onTap,
	}
	w.ExtendBaseWidget(w)
	return w
}

func (w *hoverIconWidget) CreateRenderer() fyne.WidgetRenderer {
	img := canvas.NewImageFromResource(w.res)
	img.FillMode = canvas.ImageFillContain
	img.SetMinSize(w.minSize)
	return &hoverIconRenderer{w: w, img: img}
}

func (w *hoverIconWidget) MouseIn(*desktop.MouseEvent) {
	if w.onHover != nil && w.tooltip != "" {
		w.onHover(w, w.tooltip, true)
	}
}

func (w *hoverIconWidget) MouseMoved(*desktop.MouseEvent) {}

func (w *hoverIconWidget) MouseOut() {
	if w.onHover != nil {
		w.onHover(w, "", false)
	}
}

func (w *hoverIconWidget) Cursor() desktop.Cursor {
	if w.onTap != nil {
		return desktop.PointerCursor
	}
	return desktop.DefaultCursor
}

func (w *hoverIconWidget) Tapped(*fyne.PointEvent) {
	if w.onTap != nil {
		w.onTap()
	}
}

type hoverIconRenderer struct {
	w   *hoverIconWidget
	img *canvas.Image
}

func (r *hoverIconRenderer) Destroy() {}

func (r *hoverIconRenderer) Layout(size fyne.Size) {
	w := r.w.minSize.Width
	h := r.w.minSize.Height
	x := (size.Width - w) / 2
	y := (size.Height - h) / 2
	if x < 0 {
		x = 0
	}
	if y < 0 {
		y = 0
	}
	r.img.Move(fyne.NewPos(x, y))
	r.img.Resize(fyne.NewSize(w, h))
}

func (r *hoverIconRenderer) MinSize() fyne.Size {
	return r.w.minSize
}

func (r *hoverIconRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.img}
}

func (r *hoverIconRenderer) Refresh() {
	r.img.Resource = r.w.res
	r.img.Refresh()
}

type hoverStatusPillWidget struct {
	widget.BaseWidget
	pill    fyne.CanvasObject
	tooltip string
	onHover func(obj fyne.CanvasObject, tip string, hovered bool)
	onTap   func()
}

var (
	_ fyne.Widget        = (*hoverStatusPillWidget)(nil)
	_ desktop.Hoverable  = (*hoverStatusPillWidget)(nil)
	_ desktop.Cursorable = (*hoverStatusPillWidget)(nil)
	_ fyne.Tappable      = (*hoverStatusPillWidget)(nil)
)

func (v *LogsView) newHoverStatusPill(label string, tone badgeTone, tooltip string, onTap func()) *hoverStatusPillWidget {
	w := &hoverStatusPillWidget{
		pill:    NewScaledBadgePill(label, tone, v.chatScaleFactor()),
		tooltip: tooltip,
		onHover: v.showTooltipForObject,
		onTap:   onTap,
	}
	w.ExtendBaseWidget(w)
	return w
}

func (v *LogsView) newHoverMutedStatus(text string, textCol color.Color, tooltip string, onTap func()) *hoverStatusPillWidget {
	s := v.chatScaleFactor()
	padS := chatPaddingScale(s)
	lbl := canvas.NewText(text, textCol)
	lbl.TextSize = 12.5 * s
	w := &hoverStatusPillWidget{
		pill:    newPaddingBox(8*padS, 3*padS, 8*padS, 3*padS, lbl),
		tooltip: tooltip,
		onHover: v.showTooltipForObject,
		onTap:   onTap,
	}
	w.ExtendBaseWidget(w)
	return w
}

// newHoverText renders plain text that reports hover to onHover for tooltip display.
func newHoverText(text string, textCol color.Color, size float32, tooltip string, onHover func(obj fyne.CanvasObject, tip string, hovered bool)) *hoverStatusPillWidget {
	lbl := canvas.NewText(text, textCol)
	lbl.TextSize = size
	w := &hoverStatusPillWidget{
		pill:    lbl,
		tooltip: tooltip,
		onHover: onHover,
	}
	w.ExtendBaseWidget(w)
	return w
}

// newHoverIconWithShower builds a hoverIconWidget wired to any tooltip presenter.
func newHoverIconWithShower(res fyne.Resource, size fyne.Size, tooltip string, shower func(obj fyne.CanvasObject, tip string, hovered bool), onTap func()) *hoverIconWidget {
	w := &hoverIconWidget{
		res:     res,
		minSize: size,
		tooltip: tooltip,
		onHover: shower,
		onTap:   onTap,
	}
	w.ExtendBaseWidget(w)
	return w
}

// wakePhraseHoverTip renders the single-line hover text listing the expanded wake triggers
// for raw wake field text. ASCII-only: canvas.Text tooltips cannot render newlines or bullets.
func wakePhraseHoverTip(raw string) string {
	expanded := phrase.ExpandList(phrase.SplitTopLevel(raw, ','))
	if len(expanded) == 0 {
		return "No wake phrase set - voice commands listen directly."
	}
	const maxTipPhrases = 6
	limit := min(len(expanded), maxTipPhrases)
	quoted := make([]string, limit)
	for i := range limit {
		quoted[i] = fmt.Sprintf("%q", expanded[i])
	}
	suffix := ""
	if len(expanded) > limit {
		suffix = fmt.Sprintf(", ...plus %d more", len(expanded)-limit)
	}
	name := "phrases"
	if len(expanded) == 1 {
		name = "phrase"
	}
	return fmt.Sprintf("Listens for %d wake %s: %s%s", len(expanded), name, strings.Join(quoted, ", "), suffix)
}

func (w *hoverStatusPillWidget) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(w.pill)
}

func (w *hoverStatusPillWidget) MouseIn(*desktop.MouseEvent) {
	if w.onHover != nil && w.tooltip != "" {
		w.onHover(w, w.tooltip, true)
	}
}

func (w *hoverStatusPillWidget) MouseMoved(*desktop.MouseEvent) {}

func (w *hoverStatusPillWidget) MouseOut() {
	if w.onHover != nil {
		w.onHover(w, "", false)
	}
}

func (w *hoverStatusPillWidget) Cursor() desktop.Cursor {
	if w.onTap != nil {
		return desktop.PointerCursor
	}
	return desktop.DefaultCursor
}

func (w *hoverStatusPillWidget) Tapped(*fyne.PointEvent) {
	if w.onTap != nil {
		w.onTap()
	}
}

// hoverCellLabel is a single-line truncated table cell label rendered directly via canvas.Text
// (avoiding widget.Label/RichText and container.ThemeOverride cache clears) that displays a tooltip
// on mouse hover without expanding its minimum width to the full un-truncated text length.
// When onTap is non-nil, it displays a pointer cursor, underlines on hover, and executes onTap on click.
type hoverCellLabel struct {
	widget.BaseWidget
	Text       string
	TextStyle  fyne.TextStyle
	Alignment  fyne.TextAlign
	Wrapping   fyne.TextWrap
	Truncation fyne.TextTruncation
	tooltip    string
	onHover    func(obj fyne.CanvasObject, tip string, hovered bool)
	onTap      func()
	hovered    bool
	baseStyle  fyne.TextStyle
	fullWidth  bool
	textColor  color.Color
	textSize   float32
	innerPad   float32
}

var (
	_ fyne.Widget        = (*hoverCellLabel)(nil)
	_ desktop.Hoverable  = (*hoverCellLabel)(nil)
	_ desktop.Cursorable = (*hoverCellLabel)(nil)
	_ fyne.Tappable      = (*hoverCellLabel)(nil)
)

func (l *hoverCellLabel) effectiveColor() color.Color {
	if l != nil && l.textColor != nil {
		return l.textColor
	}
	return colorChromeWhite
}

func (l *hoverCellLabel) effectiveTextSize() float32 {
	if l != nil && l.textSize > 0 {
		return l.textSize
	}
	return chatBaseTextSize()
}

func (l *hoverCellLabel) effectiveInnerPad() float32 {
	if l != nil && l.innerPad > 0 {
		return l.innerPad
	}
	return chatBaseInnerPadding()
}

func (l *hoverCellLabel) SetText(text string) {
	if l == nil {
		return
	}
	if l.Text == text {
		return
	}
	l.Text = text
	l.Refresh()
}

func (l *hoverCellLabel) SetTextColor(col color.Color) {
	if l == nil {
		return
	}
	l.textColor = col
	l.Refresh()
}

func truncateSingleLineText(text string, maxW, textSz float32, style fyne.TextStyle) string {
	if text == "" || maxW <= 0 {
		return text
	}
	if fyne.MeasureText(text, textSz, style).Width <= maxW {
		return text
	}
	const ellipsis = "…"
	if fyne.MeasureText(ellipsis, textSz, style).Width > maxW {
		return ""
	}
	runes := []rune(text)
	lo, hi := 0, len(runes)
	best := 0
	for lo <= hi {
		mid := lo + (hi-lo)/2
		if fyne.MeasureText(string(runes[:mid])+ellipsis, textSz, style).Width <= maxW {
			best = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return string(runes[:best]) + ellipsis
}

type hoverCellLabelRenderer struct {
	l         *hoverCellLabel
	txt       *canvas.Text
	lastText  string
	lastW     float32
	lastSize  float32
	lastStyle fyne.TextStyle
	lastTrunc fyne.TextTruncation
	lastShown string
	lastLineH float32
}

func (l *hoverCellLabel) CreateRenderer() fyne.WidgetRenderer {
	txt := canvas.NewText(l.Text, l.effectiveColor())
	txt.TextSize = l.effectiveTextSize()
	txt.TextStyle = l.TextStyle
	txt.Alignment = l.Alignment
	return &hoverCellLabelRenderer{
		l:   l,
		txt: txt,
	}
}

func (r *hoverCellLabelRenderer) Destroy() {}

func (r *hoverCellLabelRenderer) syncText(availW float32) float32 {
	sz := r.l.effectiveTextSize()
	style := r.l.TextStyle
	trunc := r.l.Truncation
	sizeOrStyleChanged := r.lastSize != sz || r.lastStyle != style
	if r.lastText != r.l.Text || sizeOrStyleChanged || r.lastTrunc != trunc || math.Abs(float64(availW-r.lastW)) > 0.5 {
		shown := r.l.Text
		if trunc == fyne.TextTruncateEllipsis && availW > 0 {
			shown = truncateSingleLineText(r.l.Text, availW, sz, style)
		}
		r.lastText = r.l.Text
		r.lastSize = sz
		r.lastStyle = style
		r.lastTrunc = trunc
		r.lastW = availW
		r.lastShown = shown
		if r.txt.Text != shown {
			r.txt.Text = shown
		}
		if r.lastLineH <= 0 || sizeOrStyleChanged {
			r.lastLineH = fyne.MeasureText("Ay", sz, style).Height
		}
	}
	if r.lastLineH <= 0 {
		r.lastLineH = fyne.MeasureText("Ay", sz, style).Height
	}
	r.txt.Color = r.l.effectiveColor()
	r.txt.TextSize = sz
	r.txt.TextStyle = style
	r.txt.Alignment = r.l.Alignment
	return r.lastLineH
}

func (r *hoverCellLabelRenderer) Layout(size fyne.Size) {
	pad := r.l.effectiveInnerPad()
	availW := max(size.Width-2*pad, 0)
	lineH := r.syncText(availW)
	y := pad
	if r.l.Alignment == fyne.TextAlignCenter && size.Height > lineH {
		y = (size.Height - lineH) / 2
	}
	r.txt.Move(fyne.NewPos(pad, y))
	r.txt.Resize(fyne.NewSize(availW, lineH))
}

func (r *hoverCellLabelRenderer) MinSize() fyne.Size {
	return r.l.MinSize()
}

func (r *hoverCellLabelRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.txt}
}

func (r *hoverCellLabelRenderer) Refresh() {
	r.lastW = -1
	r.Layout(r.l.Size())
	r.txt.Refresh()
}

func (v *LogsView) newHoverCellLabel(text, tooltip string, style fyne.TextStyle) *hoverCellLabel {
	return v.newClickableHoverCellLabel(text, tooltip, style, nil)
}

func (v *LogsView) newClickableWrappedUserLabel(text, tooltip string, style fyne.TextStyle, onTap func()) *hoverCellLabel {
	s := float32(1.0)
	if v != nil {
		s = v.chatScaleFactor()
	}
	l := &hoverCellLabel{
		tooltip:   tooltip,
		onHover:   v.showTooltipForObject,
		onTap:     onTap,
		baseStyle: style,
		textColor: color.NRGBA{R: 0xBA, G: 0xE6, B: 0xFD, A: 0xFF},
		textSize:  chatBaseTextSize() * s,
		innerPad:  chatBaseInnerPadding() * chatPaddingScale(s),
	}
	l.Text = text
	l.TextStyle = style
	l.Wrapping = fyne.TextWrapOff
	l.Truncation = fyne.TextTruncateEllipsis
	l.ExtendBaseWidget(l)
	return l
}

// userBadgeCellLayout pins the username (and optional circular avatar) at x=0 across every row
// while positioning role/event badges immediately after the username's rendered text width,
// wrapping badges onto a second line when tight.
// Objects[0] is always the username label/ThemeOverride so test helpers and accessibility traversal remain stable.
type userBadgeCellLayout struct {
	scale          float32
	lastWidth      float32
	avatarObj      fyne.CanvasObject
	cachedText     string
	cachedStyle    fyne.TextStyle
	cachedNaturalW float32
	cachedLineH    float32
}

func (l *userBadgeCellLayout) measureLabelWidth(userLbl fyne.CanvasObject, s, innerPad, padS float32) float32 {
	hc, _ := userLbl.(*hoverCellLabel)
	if hc == nil {
		if ov, ok := userLbl.(*container.ThemeOverride); ok {
			hc, _ = ov.Content.(*hoverCellLabel)
		}
	}
	if hc != nil {
		if l.cachedNaturalW > 0 && l.cachedText == hc.Text && l.cachedStyle == hc.TextStyle {
			return l.cachedNaturalW
		}
		w := fyne.MeasureText(hc.Text, chatBaseTextSize()*s, hc.TextStyle).Width + 2*innerPad + 2*padS
		l.cachedText = hc.Text
		l.cachedStyle = hc.TextStyle
		l.cachedNaturalW = w
		return w
	}
	return userLbl.MinSize().Width
}

func (l *userBadgeCellLayout) measureLineH(s, innerPad float32) float32 {
	if l.cachedLineH > 0 {
		return l.cachedLineH
	}
	l.cachedLineH = fyne.MeasureText("Ay", chatBaseTextSize()*s, fyne.TextStyle{Bold: true}).Height + 2*innerPad
	return l.cachedLineH
}

func (l *userBadgeCellLayout) findBadgeObject(objects []fyne.CanvasObject) fyne.CanvasObject {
	for _, obj := range objects[1:] {
		if obj != nil && obj != l.avatarObj && obj.Visible() {
			return obj
		}
	}
	return nil
}

func (l *userBadgeCellLayout) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	if len(objects) == 0 || objects[0] == nil {
		return
	}
	if size.Width > 0 {
		l.lastWidth = size.Width
	}
	s := l.scale
	if s <= 0 {
		s = 1.0
	}
	padS := chatPaddingScale(s)
	innerPad := chatBaseInnerPadding() * padS
	gap := 6 * padS

	userLbl := objects[0]
	badgeObj := l.findBadgeObject(objects)
	var badgeSz fyne.Size
	if badgeObj != nil {
		badgeSz = badgeObj.MinSize()
	}

	naturalW := l.measureLabelWidth(userLbl, s, innerPad, padS)
	lineH := l.measureLineH(s, innerPad)

	xOffset := float32(0)
	availW := size.Width
	if l.avatarObj != nil && l.avatarObj.Visible() {
		avSz := l.avatarObj.MinSize()
		avY := max((lineH-avSz.Height)/2, 0)
		l.avatarObj.Move(fyne.NewPos(0, avY))
		l.avatarObj.Resize(avSz)
		xOffset = avSz.Width + 5*padS
		availW = max(size.Width-xOffset, 0)
	}

	if badgeObj == nil {
		userLbl.Move(fyne.NewPos(xOffset, 0))
		userLbl.Resize(fyne.NewSize(min(naturalW, availW), lineH))
		return
	}

	remainForLbl := availW - badgeSz.Width - gap
	if remainForLbl < min(naturalW, 96*padS) {
		// Stack badges cleanly below the username so neither overlaps nor truncates to 2 chars.
		lblW := min(naturalW, availW)
		userLbl.Move(fyne.NewPos(xOffset, 0))
		userLbl.Resize(fyne.NewSize(lblW, lineH))
		badgeX := xOffset + max(innerPad-2*padS, 0)
		badgeY := lineH + 2*padS
		badgeObj.Move(fyne.NewPos(badgeX, badgeY))
		badgeObj.Resize(fyne.NewSize(min(badgeSz.Width, max(size.Width-badgeX, 0)), badgeSz.Height))
		return
	}

	lblW := min(naturalW, remainForLbl)
	userLbl.Move(fyne.NewPos(xOffset, 0))
	userLbl.Resize(fyne.NewSize(lblW, lineH))
	badgeY := max((lineH-badgeSz.Height)/2, 0)
	badgeX := xOffset + max(lblW-innerPad+5*padS, 0)
	if badgeX+badgeSz.Width > size.Width {
		badgeX = max(size.Width-badgeSz.Width, 0)
	}
	badgeObj.Move(fyne.NewPos(badgeX, badgeY))
	badgeObj.Resize(badgeSz)
}

func (l *userBadgeCellLayout) MinSize(objects []fyne.CanvasObject) fyne.Size {
	s := l.scale
	if s <= 0 {
		s = 1.0
	}
	padS := chatPaddingScale(s)
	innerPad := chatBaseInnerPadding() * padS
	gap := 6 * padS

	var w, h float32
	for _, obj := range objects {
		if obj != nil && obj.Visible() {
			ms := obj.MinSize()
			w += ms.Width
			h = max(h, ms.Height)
		}
	}
	var avShift float32
	if l.avatarObj != nil && l.avatarObj.Visible() {
		avShift = l.avatarObj.MinSize().Width + 5*padS
	}
	badgeObj := l.findBadgeObject(objects)
	if len(objects) > 0 && objects[0] != nil && badgeObj != nil && l.lastWidth > 0 {
		availW := max(l.lastWidth-avShift, 0)
		naturalW := l.measureLabelWidth(objects[0], s, innerPad, padS)
		badgeSz := badgeObj.MinSize()
		if availW-badgeSz.Width-gap < min(naturalW, 96*padS) {
			lineH := l.measureLineH(s, innerPad)
			h = max(h, lineH+2*padS+badgeSz.Height)
		}
	}
	return fyne.NewSize(min(w, 120*s), h)
}

func (v *LogsView) newClickableHoverCellLabel(text, tooltip string, style fyne.TextStyle, onTap func()) *hoverCellLabel {
	s := float32(1.0)
	if v != nil {
		s = v.chatScaleFactor()
	}
	l := &hoverCellLabel{
		tooltip:   tooltip,
		onHover:   v.showTooltipForObject,
		onTap:     onTap,
		baseStyle: style,
		textColor: colorChromeWhite,
		textSize:  chatBaseTextSize() * s,
		innerPad:  chatBaseInnerPadding() * chatPaddingScale(s),
	}
	l.Text = text
	l.TextStyle = style
	l.Truncation = fyne.TextTruncateEllipsis
	l.ExtendBaseWidget(l)
	return l
}

func (v *LogsView) newTimeCellLabel(text, tooltip string) *hoverCellLabel {
	s := float32(1.0)
	if v != nil {
		s = v.chatScaleFactor()
	}
	l := &hoverCellLabel{
		tooltip:   tooltip,
		onHover:   v.showTooltipForObject,
		baseStyle: fyne.TextStyle{Monospace: true},
		fullWidth: true,
		textColor: color.NRGBA{R: 0xCB, G: 0xD5, B: 0xE1, A: 0xFF},
		textSize:  13 * s,
		innerPad:  4 * chatPaddingScale(s),
	}
	l.Text = text
	l.TextStyle = l.baseStyle
	l.Truncation = fyne.TextTruncateOff
	l.ExtendBaseWidget(l)
	return l
}

func (l *hoverCellLabel) MinSize() fyne.Size {
	l.ExtendBaseWidget(l)
	pad := l.effectiveInnerPad()
	sz := l.effectiveTextSize()
	sample := l.Text
	if sample == "" {
		sample = "Ay"
	}
	ms := fyne.MeasureText(sample, sz, l.TextStyle)
	h := ms.Height + 2*pad
	if l.fullWidth {
		return fyne.NewSize(ms.Width+2*pad, h)
	}
	return fyne.NewSize(24, h)
}

func (l *hoverCellLabel) Cursor() desktop.Cursor {
	if l.onTap != nil {
		return desktop.PointerCursor
	}
	return desktop.DefaultCursor
}

func (l *hoverCellLabel) Tapped(*fyne.PointEvent) {
	if l.onTap != nil {
		l.onTap()
	}
}

func (l *hoverCellLabel) MouseIn(*desktop.MouseEvent) {
	l.hovered = true
	if l.onHover != nil && l.tooltip != "" {
		l.onHover(l, l.tooltip, true)
	}
	if l.onTap != nil {
		s := l.baseStyle
		s.Underline = true
		l.TextStyle = s
		l.Refresh()
	}
}

func (l *hoverCellLabel) MouseMoved(*desktop.MouseEvent) {}

func (l *hoverCellLabel) MouseOut() {
	l.hovered = false
	if l.onHover != nil {
		l.onHover(l, "", false)
	}
	if l.onTap != nil {
		l.TextStyle = l.baseStyle
		l.Refresh()
	}
}

// wrapLongTokensForWidth preserves normal whitespace-delimited words for Fyne's word wrapper,
// while breaking any single unbroken token wider than maxW (e.g., long URLs or spam) into
// space-separated chunks that fit within maxW.
func wrapLongTokensForWidth(text string, maxW, fontSize float32, style fyne.TextStyle) string {
	if maxW <= 20 || text == "" {
		return text
	}
	lines := strings.Split(text, "\n")
	changed := false
	for li, line := range lines {
		if line == "" || fyne.MeasureText(line, fontSize, style).Width <= maxW {
			continue
		}
		parts := strings.Split(line, " ")
		lineChanged := false
		outParts := make([]string, 0, len(parts))
		for _, tok := range parts {
			if tok == "" || fyne.MeasureText(tok, fontSize, style).Width <= maxW {
				outParts = append(outParts, tok)
				continue
			}
			lineChanged = true
			runes := []rune(tok)
			for len(runes) > 0 {
				lo, hi := 1, len(runes)
				best := 1
				for lo <= hi {
					mid := lo + (hi-lo)/2
					if fyne.MeasureText(string(runes[:mid]), fontSize, style).Width <= maxW {
						best = mid
						lo = mid + 1
					} else {
						hi = mid - 1
					}
				}
				outParts = append(outParts, string(runes[:best]))
				runes = runes[best:]
			}
		}
		if lineChanged {
			lines[li] = strings.Join(outParts, " ")
			changed = true
		}
	}
	if !changed {
		return text
	}
	return strings.Join(lines, "\n")
}

func wrapLinesForWidth(text string, availW, textSz float32, style fyne.TextStyle) []string {
	if text == "" {
		return []string{""}
	}
	if availW <= 20 {
		return strings.Split(text, "\n")
	}
	if !strings.Contains(text, "\n") && fyne.MeasureText(text, textSz, style).Width <= availW {
		return []string{text}
	}
	safeText := wrapLongTokensForWidth(text, availW, textSz, style)
	paras := strings.Split(safeText, "\n")
	lines := make([]string, 0, len(paras))
	for _, para := range paras {
		if para == "" || fyne.MeasureText(para, textSz, style).Width <= availW {
			lines = append(lines, para)
			continue
		}
		words := strings.Split(para, " ")
		cur := ""
		for _, w := range words {
			if cur == "" {
				cur = w
				continue
			}
			cand := cur + " " + w
			if fyne.MeasureText(cand, textSz, style).Width <= availW {
				cur = cand
			} else {
				lines = append(lines, cur)
				cur = w
			}
		}
		if cur != "" {
			lines = append(lines, cur)
		}
	}
	if len(lines) == 0 {
		return []string{""}
	}
	return lines
}

// wrappedCellLabel is a multi-line word-wrapping table cell label rendered directly via canvas.Text
// (avoiding widget.Label/RichText and container.ThemeOverride cache clears) whose MinSize width is clamped
// so long messages wrap vertically inside their column instead of expanding the window horizontally.
type wrappedCellLabel struct {
	widget.BaseWidget
	Text        string
	TextStyle   fyne.TextStyle
	Wrapping    fyne.TextWrap
	tooltip     string
	onHover     func(obj fyne.CanvasObject, tip string, hovered bool)
	rawText     string
	scale       float32
	lastWrapW   float32
	textColor   color.Color
	cachedAvail float32
	cachedRaw   string
	cachedStyle fyne.TextStyle
	cachedScale float32
	cachedLines []string
	cachedLineH float32
	cachedMinH  float32
}

var (
	_ fyne.Widget       = (*wrappedCellLabel)(nil)
	_ desktop.Hoverable = (*wrappedCellLabel)(nil)
)

func newClampedWrapLabel(text string, style fyne.TextStyle) *wrappedCellLabel {
	return newScaledWrappedCellLabel(text, "", style, 1.0)
}

func newScaledWrappedCellLabel(text, tooltip string, style fyne.TextStyle, scale float32) *wrappedCellLabel {
	if scale <= 0 {
		scale = 1.0
	}
	l := &wrappedCellLabel{
		tooltip:   tooltip,
		rawText:   text,
		scale:     scale,
		textColor: colorChromeWhite,
	}
	l.Text = text
	l.TextStyle = style
	l.Wrapping = fyne.TextWrapWord
	l.ExtendBaseWidget(l)
	return l
}

func (v *LogsView) newWrappedCellLabel(text, tooltip string, style fyne.TextStyle) *wrappedCellLabel {
	s := float32(1.0)
	if v != nil {
		s = v.chatScaleFactor()
	}
	l := newScaledWrappedCellLabel(text, tooltip, style, s)
	l.onHover = v.showTooltipForObject
	return l
}

func (l *wrappedCellLabel) effectiveColor() color.Color {
	if l != nil && l.textColor != nil {
		return l.textColor
	}
	return colorChromeWhite
}

func (l *wrappedCellLabel) effectiveScale() float32 {
	if l != nil && l.scale > 0 {
		return l.scale
	}
	return 1.0
}

func (l *wrappedCellLabel) SetText(text string) {
	if l == nil {
		return
	}
	if l.rawText == text && l.cachedLines != nil {
		return
	}
	l.rawText = text
	l.Text = text
	l.cachedLines = nil
	if l.lastWrapW > 0 {
		l.applyWrappedText(l.lastWrapW)
	}
	l.Refresh()
}

func (l *wrappedCellLabel) SetTextColor(col color.Color) {
	if l == nil {
		return
	}
	l.textColor = col
	l.Refresh()
}

func (l *wrappedCellLabel) SetTextStyle(style fyne.TextStyle) {
	if l == nil {
		return
	}
	if l.TextStyle == style && l.cachedLines != nil {
		return
	}
	l.TextStyle = style
	l.cachedLines = nil
	if l.lastWrapW > 0 {
		l.applyWrappedText(l.lastWrapW)
	}
	l.Refresh()
}

func (l *wrappedCellLabel) ensureLines(availW float32) ([]string, float32, float32, float32) {
	s := l.effectiveScale()
	padS := chatPaddingScale(s)
	innerPad := chatBaseInnerPadding() * padS
	textSz := chatBaseTextSize() * s

	if l.cachedLines != nil && l.cachedRaw == l.rawText && l.cachedStyle == l.TextStyle && l.cachedScale == s && math.Abs(float64(availW-l.cachedAvail)) <= 0.5 {
		return l.cachedLines, l.cachedLineH, innerPad, l.cachedMinH
	}

	lineH := fyne.MeasureText("Ay", textSz, l.TextStyle).Height
	lines := wrapLinesForWidth(l.rawText, availW, textSz, l.TextStyle)
	l.Text = strings.Join(lines, "\n")

	lineGap := 4 * padS
	nLines := max(len(lines), 1)
	minH := float32(nLines)*lineH + float32(nLines-1)*lineGap + 2*innerPad

	l.cachedLines = lines
	l.cachedRaw = l.rawText
	l.cachedStyle = l.TextStyle
	l.cachedScale = s
	l.cachedAvail = availW
	l.cachedLineH = lineH
	l.cachedMinH = minH
	return lines, lineH, innerPad, minH
}

func (l *wrappedCellLabel) applyWrappedText(width float32) {
	s := l.effectiveScale()
	availW := width - 2*chatBaseInnerPadding()*chatPaddingScale(s) - 2
	l.ensureLines(availW)
}

func (l *wrappedCellLabel) Resize(size fyne.Size) {
	if size.Width > 0 && math.Abs(float64(size.Width-l.lastWrapW)) > 0.5 {
		l.lastWrapW = size.Width
		l.applyWrappedText(size.Width)
	}
	l.BaseWidget.Resize(size)
}

func (l *wrappedCellLabel) MinSize() fyne.Size {
	l.ExtendBaseWidget(l)
	availW := float32(0)
	if l.lastWrapW > 0 {
		availW = l.lastWrapW - 2*chatBaseInnerPadding()*chatPaddingScale(l.effectiveScale()) - 2
	}
	_, _, _, minH := l.ensureLines(availW)
	return fyne.NewSize(80, minH)
}

type wrappedCellLabelRenderer struct {
	l     *wrappedCellLabel
	texts []*canvas.Text
	objs  []fyne.CanvasObject
}

func (l *wrappedCellLabel) CreateRenderer() fyne.WidgetRenderer {
	r := &wrappedCellLabelRenderer{l: l}
	r.syncObjects()
	return r
}

func (r *wrappedCellLabelRenderer) syncObjects() ([]string, float32, float32) {
	availW := float32(0)
	if r.l.lastWrapW > 0 {
		availW = r.l.lastWrapW - 2*chatBaseInnerPadding()*chatPaddingScale(r.l.effectiveScale()) - 2
	} else if r.l.Size().Width > 0 {
		availW = r.l.Size().Width - 2*chatBaseInnerPadding()*chatPaddingScale(r.l.effectiveScale()) - 2
	}
	lines, lineH, innerPad, _ := r.l.ensureLines(availW)
	s := r.l.effectiveScale()
	textSz := chatBaseTextSize() * s
	col := r.l.effectiveColor()
	style := r.l.TextStyle

	for len(r.texts) < len(lines) {
		t := canvas.NewText("", col)
		r.texts = append(r.texts, t)
		r.objs = append(r.objs, t)
	}
	for i, line := range lines {
		t := r.texts[i]
		t.Text = line
		t.Color = col
		t.TextSize = textSz
		t.TextStyle = style
		t.Show()
	}
	for i := len(lines); i < len(r.texts); i++ {
		r.texts[i].Text = ""
		r.texts[i].Hide()
	}
	return lines, lineH, innerPad
}

func (r *wrappedCellLabelRenderer) Destroy() {}

func (r *wrappedCellLabelRenderer) Layout(size fyne.Size) {
	lines, lineH, innerPad := r.syncObjects()
	s := r.l.effectiveScale()
	lineStep := lineH + 4*chatPaddingScale(s)
	w := max(size.Width-2*innerPad, 0)
	for i := range lines {
		t := r.texts[i]
		t.Move(fyne.NewPos(innerPad, innerPad+float32(i)*lineStep))
		t.Resize(fyne.NewSize(w, lineH))
	}
}

func (r *wrappedCellLabelRenderer) MinSize() fyne.Size {
	return r.l.MinSize()
}

func (r *wrappedCellLabelRenderer) Objects() []fyne.CanvasObject {
	return r.objs
}

func (r *wrappedCellLabelRenderer) Refresh() {
	r.syncObjects()
	r.Layout(r.l.Size())
	for _, t := range r.texts {
		if t.Visible() {
			t.Refresh()
		}
	}
}

func (l *wrappedCellLabel) MouseIn(*desktop.MouseEvent) {
	if l.onHover != nil && l.tooltip != "" {
		l.onHover(l, l.tooltip, true)
	}
}

func (l *wrappedCellLabel) MouseMoved(*desktop.MouseEvent) {}

func (l *wrappedCellLabel) MouseOut() {
	if l.onHover != nil {
		l.onHover(l, "", false)
	}
}

// logTableColumnOpts configures optional column modes (Service badge mode and TTS Status visibility).
type logTableColumnOpts struct {
	serviceMode string
	hideTTS     bool
}

// logTableLayout aligns the 5 columns of the Event Logs table across the sticky header and all rows:
// [0] Time | [1] Service | [2] User & Tags | [3] Message (flex) | [4] TTS Status
type logTableLayout struct {
	getWidth        func() float32
	getScale        func() float32
	getOpts         func() logTableColumnOpts
	isHeader        bool
	lastLayout      fyne.Size
	lastLayoutScale float32
	lastLayoutOpts  logTableColumnOpts
	lastObjects     [5]fyne.CanvasObject
	cachedMin       fyne.Size
	cachedMinScale  float32
	cachedMinOpts   logTableColumnOpts
	cachedTotalW    float32
	cachedMsgW      float32
}

type logTableColumns struct {
	timeW    float32
	serviceW float32
	userW    float32
	msgW     float32
	ttsW     float32
	gap      float32
	rightPad float32
}

const (
	colWidthTime        float32 = 74
	colWidthService     float32 = 68
	colWidthUser        float32 = 264
	colWidthUserCompact float32 = 248
	colWidthTTSStatus   float32 = 104
	colGap              float32 = 10
	colRightPad         float32 = 10
	rowMinHeight        float32 = 30
)

func computeLogTableColumnsWithOpts(totalWidth, scale float32, opts logTableColumnOpts) logTableColumns {
	if scale <= 0 {
		scale = 1.0
	}
	if totalWidth <= 0 {
		totalWidth = 860
	}
	padS := chatPaddingScale(scale)

	gap := max(min(colGap*scale, 12), 4)
	rightPad := max(min(colRightPad*scale, 12), 4)

	timeW := 64*scale + 10*padS
	timeFloor := min(timeW, 60*scale+12*padS)

	var svcW, svcFloor float32
	svcMode := strings.ToLower(strings.TrimSpace(opts.serviceMode))
	switch svcMode {
	case "off":
		svcW = 0
		svcFloor = 0
	case "tag":
		svcW = 76 * scale
		svcFloor = min(svcW, 64*padS)
	case "both":
		svcW = 104 * scale
		svcFloor = min(svcW, 84*padS)
	default: // "icon"
		svcW = min(colWidthService*scale, 20*chatIconScale(scale)+48*padS)
		svcFloor = min(svcW, max(20*chatIconScale(scale)+16, 68))
	}

	rawUser := colWidthUser * scale
	if totalWidth < 1000*scale {
		rawUser = colWidthUserCompact * scale
	}
	userCap := max(totalWidth*0.29, 110*padS)
	userW := min(rawUser, userCap)
	userFloor := min(userW, max(totalWidth*0.21, 104))

	var ttsW, ttsFloor float32
	if !opts.hideTTS {
		ttsW = min(colWidthTTSStatus*scale, 76*scale+28*padS)
		ttsFloor = min(ttsW, 56*scale+24*padS)
	}

	numGaps := 2
	if svcW > 0 {
		numGaps++
	}
	if ttsW > 0 {
		numGaps++
	}

	minMsgW := min(max(totalWidth*0.24, 160), 320)
	if totalWidth < 500 {
		minMsgW = min(max(totalWidth*0.25, 96), totalWidth*0.4)
	}
	availFixed := max(totalWidth-minMsgW, 80)

	fixedSum := func() float32 {
		return timeW + svcW + userW + ttsW + float32(numGaps)*gap + rightPad
	}

	shrinkPair := func(a *float32, aFloor float32, b *float32, bFloor float32, excess float32) float32 {
		slackA := max(*a-aFloor, 0)
		slackB := max(*b-bFloor, 0)
		totalSlack := slackA + slackB
		if totalSlack <= 0 || excess <= 0 {
			return excess
		}
		take := min(excess, totalSlack)
		*a -= take * (slackA / totalSlack)
		*b -= take * (slackB / totalSlack)
		return excess - take
	}

	if excess := fixedSum() - availFixed; excess > 0 {
		// Stage A1: shrink horizontal gutters toward 4px floor.
		gapTotal := float32(numGaps) * gap
		gapFloorTotal := float32(numGaps * 4)
		excess = shrinkPair(&gapTotal, gapFloorTotal, &rightPad, 4, excess)
		gap = gapTotal / float32(numGaps)
		// Stage A2: shrink User and Service columns toward their floors.
		if excess > 0 {
			if svcW > 0 {
				excess = shrinkPair(&userW, userFloor, &svcW, svcFloor, excess)
			} else {
				excess = shrinkPair(&userW, userFloor, &userW, userFloor, excess)
			}
		}
		// Stage B: shrink TTS Status and Time columns toward their floors.
		if excess > 0 {
			if ttsW > 0 {
				excess = shrinkPair(&ttsW, ttsFloor, &timeW, timeFloor, excess)
			} else {
				excess = shrinkPair(&timeW, timeFloor, &timeW, timeFloor, excess)
			}
		}
		// Stage C: tiny-viewport guarantee so rows never overflow horizontally.
		if excess > 0 {
			colSum := timeW + svcW + userW + ttsW
			availCols := max(availFixed-float32(numGaps)*gap-rightPad, 40)
			if colSum > availCols && colSum > 0 {
				ratio := availCols / colSum
				timeW *= ratio
				svcW *= ratio
				userW *= ratio
				ttsW *= ratio
			}
		}
	}

	msgW := max(totalWidth-fixedSum(), 80)
	return logTableColumns{
		timeW:    timeW,
		serviceW: svcW,
		userW:    userW,
		msgW:     msgW,
		ttsW:     ttsW,
		gap:      gap,
		rightPad: rightPad,
	}
}

func (l *logTableLayout) Invalidate() {
	l.cachedMsgW = 0
	l.cachedTotalW = 0
	l.cachedMin = fyne.Size{}
	l.cachedMinScale = 0
	l.cachedMinOpts = logTableColumnOpts{}
	l.lastLayout = fyne.Size{}
	l.lastLayoutScale = 0
	l.lastLayoutOpts = logTableColumnOpts{}
	l.lastObjects = [5]fyne.CanvasObject{}
}

func (l *logTableLayout) effectiveScale() float32 {
	if l.getScale != nil {
		if s := l.getScale(); s > 0 {
			return s
		}
	}
	return 1.0
}

func (l *logTableLayout) effectiveOpts() logTableColumnOpts {
	if l.getOpts != nil {
		o := l.getOpts()
		if o.serviceMode == "" {
			o.serviceMode = "icon"
		}
		return o
	}
	return logTableColumnOpts{serviceMode: "icon"}
}

func (l *logTableLayout) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	if len(objects) < 5 {
		return
	}

	s := l.effectiveScale()
	opts := l.effectiveOpts()
	objs := [5]fyne.CanvasObject{objects[0], objects[1], objects[2], objects[3], objects[4]}
	if l.lastLayout == size && l.lastLayoutScale == s && l.lastLayoutOpts == opts && l.lastObjects == objs {
		return
	}
	l.lastLayout = size
	l.lastLayoutScale = s
	l.lastLayoutOpts = opts
	l.lastObjects = objs

	cols := computeLogTableColumnsWithOpts(size.Width, s, opts)
	widths := [5]float32{
		cols.timeW,
		cols.serviceW,
		cols.userW,
		cols.msgW,
		cols.ttsW,
	}

	var x float32
	for i := range 5 {
		obj := objects[i]
		w := widths[i]
		if w <= 0 {
			if obj.Visible() {
				obj.Hide()
			}
			pos := fyne.NewPos(x, 0)
			if obj.Position() != pos {
				obj.Move(pos)
			}
			targetSz := fyne.NewSize(0, size.Height)
			if obj.Size() != targetSz {
				obj.Resize(targetSz)
			}
			continue
		}
		if !obj.Visible() {
			obj.Show()
		}
		pos := fyne.NewPos(x, 0)
		if obj.Position() != pos {
			obj.Move(pos)
		}
		targetSz := fyne.NewSize(w, size.Height)
		if obj.Size() != targetSz {
			obj.Resize(targetSz)
		}
		x += w + cols.gap
	}
}

func (l *logTableLayout) MinSize(objects []fyne.CanvasObject) fyne.Size {
	s := l.effectiveScale()
	opts := l.effectiveOpts()
	var totalW float32
	if l.getWidth != nil {
		totalW = l.getWidth()
	}
	if totalW <= 0 {
		totalW = l.lastLayout.Width
	}
	cols := computeLogTableColumnsWithOpts(totalW, s, opts)

	if l.cachedMsgW == cols.msgW && l.cachedTotalW == totalW && l.cachedMinScale == s && l.cachedMinOpts == opts && l.cachedMin.Height > 0 {
		return l.cachedMin
	}

	if len(objects) >= 3 && objects[2] != nil {
		cur := objects[2].Size()
		if cur.Width != cols.userW {
			objects[2].Resize(fyne.NewSize(cols.userW, cur.Height))
		}
	}
	if len(objects) >= 4 && objects[3] != nil {
		cur := objects[3].Size()
		if cur.Width != cols.msgW {
			objects[3].Resize(fyne.NewSize(cols.msgW, cur.Height))
		}
	}

	minHScale := s
	if l.isHeader {
		minHScale = min(s, 1.0)
	}
	maxH := rowMinHeight * minHScale
	for i, obj := range objects {
		if obj == nil || i == 1 && cols.serviceW <= 0 || i == 4 && cols.ttsW <= 0 {
			continue
		}
		ms := obj.MinSize()
		if ms.Height > maxH {
			maxH = ms.Height
		}
	}
	minW := float32(480)
	l.cachedMsgW = cols.msgW
	l.cachedTotalW = totalW
	l.cachedMinScale = s
	l.cachedMinOpts = opts
	l.cachedMin = fyne.NewSize(minW, maxH)
	return l.cachedMin
}

// pillFlowLayout wraps horizontal pill/label badges across multiple lines when narrow.
type pillFlowLayout struct {
	getWidth  func() float32
	getScale  func() float32
	lastWidth float32
}

func (l *pillFlowLayout) effectiveScale() float32 {
	if l.getScale != nil {
		if s := l.getScale(); s > 0 {
			return s
		}
	}
	return 1.0
}

func (l *pillFlowLayout) effectiveWidth(sizeW float32) float32 {
	if sizeW > 40 {
		return sizeW
	}
	if l.lastWidth > 40 {
		return l.lastWidth
	}
	if l.getWidth != nil {
		if w := l.getWidth(); w > 40 {
			return w
		}
	}
	return 600
}

func (l *pillFlowLayout) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	if size.Width > 0 {
		l.lastWidth = size.Width
	}
	s := l.effectiveScale()
	padS := chatPaddingScale(s)
	hGap := 6 * padS
	vGap := 4 * padS
	maxW := l.effectiveWidth(size.Width)

	type lineItem struct {
		obj fyne.CanvasObject
		sz  fyne.Size
		x   float32
	}
	var lines [][]lineItem
	var lineHeights []float32

	var curLine []lineItem
	var x, lineH float32

	flushLine := func() {
		if len(curLine) == 0 {
			return
		}
		lines = append(lines, curLine)
		lineHeights = append(lineHeights, lineH)
		curLine = nil
		x = 0
		lineH = 0
	}

	for _, obj := range objects {
		if obj == nil || !obj.Visible() {
			continue
		}
		sz := obj.MinSize()
		if len(curLine) > 0 && x+sz.Width > maxW {
			flushLine()
		}
		curLine = append(curLine, lineItem{obj: obj, sz: sz, x: x})
		x += sz.Width + hGap
		lineH = max(lineH, sz.Height)
	}
	flushLine()

	y := float32(0)
	for idx, ln := range lines {
		lh := lineHeights[idx]
		for _, it := range ln {
			yOff := max((lh-it.sz.Height)/2, 0)
			it.obj.Move(fyne.NewPos(it.x, y+yOff))
			it.obj.Resize(it.sz)
		}
		y += lh + vGap
	}
}

func (l *pillFlowLayout) MinSize(objects []fyne.CanvasObject) fyne.Size {
	s := l.effectiveScale()
	padS := chatPaddingScale(s)
	hGap := 6 * padS
	vGap := 4 * padS
	maxW := l.effectiveWidth(0)

	var x, y, lineH, maxItemW float32
	hasVisible := false
	for _, obj := range objects {
		if obj == nil || !obj.Visible() {
			continue
		}
		hasVisible = true
		sz := obj.MinSize()
		maxItemW = max(maxItemW, sz.Width)
		if x > 0 && x+sz.Width > maxW {
			y += lineH + vGap
			x = 0
			lineH = 0
		}
		x += sz.Width + hGap
		lineH = max(lineH, sz.Height)
	}
	if !hasVisible {
		return fyne.NewSize(0, 0)
	}
	return fyne.NewSize(min(maxItemW, 120), y+lineH)
}

// msgPillBodyLayout places leading alert/translation pills next to message text on wide columns,
// and stacks them cleanly above the message text when horizontal space is tight.
type msgPillBodyLayout struct {
	scale     float32
	lastWidth float32
}

func (l *msgPillBodyLayout) effectiveScale() float32 {
	if l.scale <= 0 {
		return 1.0
	}
	return l.scale
}

func (l *msgPillBodyLayout) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	if len(objects) < 2 || objects[0] == nil || objects[1] == nil {
		return
	}
	if size.Width > 0 {
		l.lastWidth = size.Width
	}
	s := l.effectiveScale()
	padS := chatPaddingScale(s)
	pillObj, bodyObj := objects[0], objects[1]
	pillMin := pillObj.MinSize()

	gap := 4 * padS
	if size.Width-pillMin.Width >= 140*padS {
		pillW := pillMin.Width
		bodyW := max(size.Width-pillW-gap, 40)
		pillObj.Move(fyne.NewPos(0, 0))
		pillObj.Resize(fyne.NewSize(pillW, size.Height))
		bodyObj.Move(fyne.NewPos(pillW+gap, 0))
		bodyObj.Resize(fyne.NewSize(bodyW, size.Height))
		return
	}

	pillW := min(pillMin.Width, size.Width)
	pillH := pillMin.Height
	pillObj.Move(fyne.NewPos(0, 0))
	pillObj.Resize(fyne.NewSize(pillW, pillH))
	bodyObj.Move(fyne.NewPos(0, pillH))
	bodyObj.Resize(fyne.NewSize(size.Width, max(size.Height-pillH, 0)))
}

func (l *msgPillBodyLayout) MinSize(objects []fyne.CanvasObject) fyne.Size {
	if len(objects) < 2 || objects[0] == nil || objects[1] == nil {
		return fyne.NewSize(0, 0)
	}
	s := l.effectiveScale()
	padS := chatPaddingScale(s)
	pillObj, bodyObj := objects[0], objects[1]
	pillMin := pillObj.MinSize()

	availW := l.lastWidth
	if availW <= 0 {
		availW = pillMin.Width + bodyObj.Size().Width
	}
	gap := 4 * padS
	stacked := availW > 0 && availW-pillMin.Width < 140*padS
	if availW > 0 {
		targetBodyW := availW
		if !stacked {
			targetBodyW = max(availW-pillMin.Width-gap, 40)
		}
		if math.Abs(float64(bodyObj.Size().Width-targetBodyW)) > 0.5 {
			bodyObj.Resize(fyne.NewSize(targetBodyW, bodyObj.Size().Height))
		}
	}

	bodyMin := bodyObj.MinSize()
	if !stacked {
		return fyne.NewSize(80, max(pillMin.Height, bodyMin.Height))
	}
	return fyne.NewSize(80, pillMin.Height+bodyMin.Height)
}

// ttsStatusIcons builds a single self-explanatory status indicator for the "TTS Status" column
// with a combined filter + delivery + voice hover tooltip and click-to-assign-voice action.
// Active playback states (Speaking / Queued / Muted) render as high-emphasis pills while completed
// Spoken / Filtered rows render cleanly recessive.
func (v *LogsView) ttsStatusIcons(e eventlog.Entry) *fyne.Container {
	_, filterTip := filterStatusIconAndTip(e)
	_, spokenTip := spokenStatusIconAndTip(e)
	_, voiceTip := voiceStatusIconAndTip(e)

	tip := filterTip + "  •  " + spokenTip + "  •  " + voiceTip

	var onVoiceTap func()
	if e.UserName != "" && e.Kind != "moderation" {
		plat := e.Platform
		uName := e.UserName
		tip += " (Click to assign voice)"
		onVoiceTap = func() {
			v.showAssignVoiceDialog(plat, uName)
		}
	}

	v.mu.Lock()
	activeID := v.activeSpeakingID
	v.mu.Unlock()

	s := v.chatScaleFactor()
	padS := chatPaddingScale(s)
	topAlign := func(obj fyne.CanvasObject) *fyne.Container {
		return container.NewVBox(newPaddingBox(0, 3*padS, 0, 0, container.NewCenter(obj)))
	}
	mutedSpoken := color.NRGBA{R: 0x94, G: 0xA3, B: 0xB8, A: 0xFF}
	mutedFiltered := color.NRGBA{R: 0xD4, G: 0xA3, B: 0x59, A: 0xFF}

	if e.Kind == "stt" || e.Outcome == eventlog.OutcomeSTT {
		sttTip := "Microphone Speech-to-Text"
		if e.OutcomeDetail != "" {
			sttTip += "  •  " + e.OutcomeDetail
		}
		if strings.Contains(e.OutcomeDetail, "Fired:") {
			return topAlign(v.newHoverStatusPill("Voice Cmd", badgeSky, sttTip, nil))
		}
		return topAlign(v.newHoverMutedStatus("STT", mutedSpoken, sttTip, nil))
	}

	if e.ID != "" && activeID != "" && e.ID == activeID {
		return topAlign(v.newHoverStatusPill("Speaking", badgeEmerald, tip, onVoiceTap))
	}

	switch e.Outcome {
	case eventlog.OutcomeQueued:
		return topAlign(v.newHoverStatusPill("Queued", badgeSky, tip, onVoiceTap))
	case eventlog.OutcomeDroppedPanic, eventlog.OutcomeDroppedModeration:
		return topAlign(v.newHoverStatusPill("Muted", badgeRose, tip, onVoiceTap))
	case eventlog.OutcomeDroppedStale,
		eventlog.OutcomeSkipped,
		eventlog.OutcomeErrorTTS,
		eventlog.OutcomeTTSDisabled,
		eventlog.OutcomeDroppedBot,
		eventlog.OutcomeDroppedBotCommand,
		eventlog.OutcomeDroppedReadRules,
		eventlog.OutcomeDroppedDisabled,
		eventlog.OutcomeDroppedThreshold,
		eventlog.OutcomeDroppedSanitized:
		return topAlign(v.newHoverMutedStatus("Filtered", mutedFiltered, tip, onVoiceTap))
	default:
		if !e.PassedFilters {
			return topAlign(v.newHoverMutedStatus("Filtered", mutedFiltered, tip, onVoiceTap))
		}
		return topAlign(v.newHoverMutedStatus("Spoken", mutedSpoken, tip, onVoiceTap))
	}
}

// buildTooltipBubble constructs the floating non-interactive tooltip box and returns its container and text element.
func buildTooltipBubble() (*fyne.Container, *canvas.Text) {
	bg := canvas.NewRectangle(color.NRGBA{R: 0x0F, G: 0x17, B: 0x2A, A: 0xF8})
	bg.StrokeColor = colorSkyBlue
	bg.StrokeWidth = 1
	bg.CornerRadius = 4

	txt := canvas.NewText("", colorChromeWhite)
	txt.TextSize = 12
	txt.TextStyle = fyne.TextStyle{Bold: true}

	box := container.NewStack(
		bg,
		container.NewPadded(txt),
	)
	box.Hide()
	return box, txt
}

func newStatusDotIcon(res fyne.Resource) *canvas.Image {
	if res == nil {
		res = resStatusDotSlate
	}
	img := canvas.NewImageFromResource(res)
	img.FillMode = canvas.ImageFillContain
	img.SetMinSize(fyne.NewSize(12, 12))
	return img
}

func newStatusIndicatorRow(dot *canvas.Image, lbl *widget.Label) *fyne.Container {
	return container.NewBorder(nil, nil, container.NewCenter(dot), nil, lbl)
}

func setStatusIndicator(dot *canvas.Image, lbl *widget.Label, res fyne.Resource, text string) {
	if dot != nil && res != nil {
		dot.Resource = res
		dot.Refresh()
	}
	if lbl != nil {
		lbl.SetText(text)
	}
}

func cleanVoiceDisplayName(voiceID string) string {
	name := tts.VoiceDisplayName(voiceID)
	if idx := strings.LastIndex(name, " ("); idx > 0 && strings.HasSuffix(name, ")") {
		return strings.TrimSpace(name[:idx])
	}
	return name
}

// logListLayout stacks log table rows vertically like a VBox while omitting the
// vertical padding gap before rows marked flushWithPrev so consecutive grouped
// messages from the same user sit together as a single visual card.
type logListLayout struct {
	mu            sync.RWMutex
	flushWithPrev map[fyne.CanvasObject]bool
	onLayout      func()
}

func (l *logListLayout) SetFlushRows(flush map[fyne.CanvasObject]bool) {
	if l == nil {
		return
	}
	var cp map[fyne.CanvasObject]bool
	if len(flush) > 0 {
		cp = make(map[fyne.CanvasObject]bool, len(flush))
		maps.Copy(cp, flush)
	}
	l.mu.Lock()
	l.flushWithPrev = cp
	l.mu.Unlock()
}

func (l *logListLayout) flushMap() map[fyne.CanvasObject]bool {
	if l == nil {
		return nil
	}
	l.mu.RLock()
	m := l.flushWithPrev
	l.mu.RUnlock()
	return m
}

func (l *logListLayout) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	pad := theme.Padding()
	flush := l.flushMap()
	var y float32
	first := true
	for _, obj := range objects {
		if obj == nil || !obj.Visible() {
			continue
		}
		if !first && !flush[obj] {
			y += pad
		}
		first = false
		h := obj.MinSize().Height
		pos := fyne.NewPos(0, y)
		if obj.Position() != pos {
			obj.Move(pos)
		}
		targetSz := fyne.NewSize(size.Width, h)
		if obj.Size() != targetSz {
			obj.Resize(targetSz)
		}
		y += h
	}
	if l.onLayout != nil {
		l.onLayout()
	}
}

func (l *logListLayout) MinSize(objects []fyne.CanvasObject) fyne.Size {
	pad := theme.Padding()
	flush := l.flushMap()
	var minW, minH float32
	first := true
	for _, obj := range objects {
		if obj == nil || !obj.Visible() {
			continue
		}
		if !first && !flush[obj] {
			minH += pad
		}
		first = false
		ms := obj.MinSize()
		minW = max(minW, ms.Width)
		minH += ms.Height
	}
	return fyne.NewSize(minW, minH)
}

//! Platform notification template variable docs, role definitions, and pitch/voice formatters.
//!
//! Ported from Go `internal/ui/template_help.go` and `internal/ui/pitch_ui_test.go` helpers.

use tc_config::clamp_pitch_semitones;
use tc_ui_kit::TemplateVarDoc;

/// Descriptor for a role-gating checkbox inside a platform's Read Rules card.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct PlatformRoleDef {
    pub key: &'static str,
    pub label: &'static str,
}

/// Formats a pitch offset in semitones with sign and `st` unit (e.g. `"0 st"`, `"+3 st"`, `"-2.5 st"`).
pub fn format_pitch_semitones(st: f32) -> String {
    let clamped = clamp_pitch_semitones(st);
    if clamped == 0.0 {
        return "0 st".to_string();
    }
    let rounded = (clamped * 2.0).round() / 2.0;
    let abs = rounded.abs();
    let num = if (abs - abs.round()).abs() < 0.01 {
        format!("{:.0}", abs.round())
    } else {
        format!("{abs:.1}")
    };
    if rounded > 0.0 {
        format!("+{num} st")
    } else {
        format!("-{num} st")
    }
}

/// Builds a concise display summary for a `(voice_id, speed, pitch)` triple.
/// Zero pitch is omitted so default summaries stay compact.
pub fn format_voice_speed_pitch_summary(voice_id: &str, speed: f32, pitch: f32) -> String {
    let voice = if voice_id.trim().is_empty() {
        "Global Default"
    } else {
        voice_id.trim()
    };
    let eff_speed = if speed <= 0.0 || !speed.is_finite() {
        1.0
    } else {
        speed
    };
    let clamped_pitch = clamp_pitch_semitones(pitch);
    if clamped_pitch == 0.0 {
        format!("{voice} ({eff_speed:.2}x)")
    } else {
        format!(
            "{voice} ({eff_speed:.2}x, {})",
            format_pitch_semitones(clamped_pitch)
        )
    }
}

/// Returns the documented `{token}` template variables for a platform notification event key.
pub fn event_template_vars(platform: &str, event_key: &str) -> Vec<TemplateVarDoc<'static>> {
    match platform.trim().to_ascii_lowercase().as_str() {
        "twitch" => match event_key {
            "sub" => vec![TemplateVarDoc {
                token: "{user}",
                description: "Subscriber username",
            }],
            "resub" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Subscriber username",
                },
                TemplateVarDoc {
                    token: "{months}",
                    description: "Cumulative months subscribed",
                },
                TemplateVarDoc {
                    token: "{message}",
                    description: "Resubscription message",
                },
            ],
            "gift_sub" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Gifter username",
                },
                TemplateVarDoc {
                    token: "{count}",
                    description: "Number of subscriptions gifted",
                },
                TemplateVarDoc {
                    token: "{recipient}",
                    description: "Recipient username (if single gift)",
                },
            ],
            "sub_upgrade" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "User who upgraded / paid forward",
                },
                TemplateVarDoc {
                    token: "{recipient}",
                    description: "Recipient or original gifter",
                },
                TemplateVarDoc {
                    token: "{message}",
                    description: "Optional user message",
                },
            ],
            "watch_streak" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Chatter username",
                },
                TemplateVarDoc {
                    token: "{count}",
                    description: "Consecutive stream streak count",
                },
                TemplateVarDoc {
                    token: "{amount}",
                    description: "Channel points awarded (if any)",
                },
                TemplateVarDoc {
                    token: "{message}",
                    description: "Viewer's custom streak message",
                },
            ],
            "cheer" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Cheerer username",
                },
                TemplateVarDoc {
                    token: "{amount}",
                    description: "Number of bits cheered ({bits})",
                },
                TemplateVarDoc {
                    token: "{message}",
                    description: "Cheer message",
                },
            ],
            "bits_badge_tier" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Chatter username",
                },
                TemplateVarDoc {
                    token: "{amount}",
                    description: "Bits milestone unlocked (e.g. 1000)",
                },
                TemplateVarDoc {
                    token: "{message}",
                    description: "Optional message",
                },
            ],
            "raid" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Raiding streamer username",
                },
                TemplateVarDoc {
                    token: "{count}",
                    description: "Number of viewers in the raid ({viewers})",
                },
            ],
            "outgoing_raid" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Target streamer username",
                },
                TemplateVarDoc {
                    token: "{viewers}",
                    description: "Number of viewers joining the raid",
                },
            ],
            "redemption" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Redeemer username",
                },
                TemplateVarDoc {
                    token: "{reward}",
                    description: "Channel point reward title",
                },
                TemplateVarDoc {
                    token: "{amount}",
                    description: "Channel point cost",
                },
                TemplateVarDoc {
                    token: "{message}",
                    description: "User message / input",
                },
            ],
            "charity_donation" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Donor username",
                },
                TemplateVarDoc {
                    token: "{amount}",
                    description: "Donation amount",
                },
                TemplateVarDoc {
                    token: "{currency}",
                    description: "Currency code (e.g. USD)",
                },
                TemplateVarDoc {
                    token: "{reward}",
                    description: "Charity name",
                },
                TemplateVarDoc {
                    token: "{message}",
                    description: "Donor message",
                },
            ],
            "announcement" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Broadcaster or moderator username",
                },
                TemplateVarDoc {
                    token: "{message}",
                    description: "Announcement text",
                },
            ],
            "follow" => vec![TemplateVarDoc {
                token: "{user}",
                description: "Follower username",
            }],
            _ => default_template_vars(),
        },
        "youtube" => match event_key {
            "super_chat" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Sender username",
                },
                TemplateVarDoc {
                    token: "{amount}",
                    description: "Super Chat amount",
                },
                TemplateVarDoc {
                    token: "{currency}",
                    description: "Currency code (e.g. USD)",
                },
                TemplateVarDoc {
                    token: "{message}",
                    description: "Super Chat message",
                },
            ],
            "super_sticker" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Sender username",
                },
                TemplateVarDoc {
                    token: "{amount}",
                    description: "Super Sticker amount",
                },
                TemplateVarDoc {
                    token: "{currency}",
                    description: "Currency code (e.g. USD)",
                },
            ],
            "gift" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Sender username",
                },
                TemplateVarDoc {
                    token: "{gift}",
                    description: "Gift item name (e.g. 100, Donut)",
                },
                TemplateVarDoc {
                    token: "{count}",
                    description: "Number of gifts sent",
                },
                TemplateVarDoc {
                    token: "{amount}",
                    description: "Jewel amount (if provided by YouTube)",
                },
            ],
            "sub" => vec![TemplateVarDoc {
                token: "{user}",
                description: "New member username",
            }],
            "resub" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Member username",
                },
                TemplateVarDoc {
                    token: "{months}",
                    description: "Months as a member",
                },
                TemplateVarDoc {
                    token: "{message}",
                    description: "Member milestone message",
                },
            ],
            "gift_sub" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Gifter username",
                },
                TemplateVarDoc {
                    token: "{count}",
                    description: "Number of memberships gifted",
                },
            ],
            "gift_redemption" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Recipient username",
                },
                TemplateVarDoc {
                    token: "{recipient}",
                    description: "Gifter username",
                },
            ],
            "raid" => vec![TemplateVarDoc {
                token: "{user}",
                description: "Redirecting channel username",
            }],
            "charity_donation" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Donor username",
                },
                TemplateVarDoc {
                    token: "{amount}",
                    description: "Donation amount",
                },
                TemplateVarDoc {
                    token: "{currency}",
                    description: "Currency code",
                },
                TemplateVarDoc {
                    token: "{message}",
                    description: "Donor message",
                },
            ],
            _ => default_template_vars(),
        },
        "tiktok" => match event_key {
            "gift" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Sender username",
                },
                TemplateVarDoc {
                    token: "{count}",
                    description: "Number of gifts sent",
                },
                TemplateVarDoc {
                    token: "{gift}",
                    description: "Gift name",
                },
                TemplateVarDoc {
                    token: "{amount}",
                    description: "Diamond value ({diamonds})",
                },
                TemplateVarDoc {
                    token: "{message}",
                    description: "Message (if any)",
                },
            ],
            "sub" => vec![TemplateVarDoc {
                token: "{user}",
                description: "Super Fan username",
            }],
            "resub" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Super Fan username",
                },
                TemplateVarDoc {
                    token: "{months}",
                    description: "Months subscribed",
                },
            ],
            "gift_sub" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Gifter username",
                },
                TemplateVarDoc {
                    token: "{count}",
                    description: "Number of Super Fans gifted",
                },
            ],
            "follow" => vec![TemplateVarDoc {
                token: "{user}",
                description: "Follower username",
            }],
            "share" => vec![TemplateVarDoc {
                token: "{user}",
                description: "User who shared the stream",
            }],
            _ => default_template_vars(),
        },
        "kick" => match event_key {
            "sub" => vec![TemplateVarDoc {
                token: "{user}",
                description: "Subscriber username",
            }],
            "resub" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Subscriber username",
                },
                TemplateVarDoc {
                    token: "{months}",
                    description: "Months subscribed",
                },
            ],
            "gift_sub" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Gifter username",
                },
                TemplateVarDoc {
                    token: "{count}",
                    description: "Number of subscriptions gifted",
                },
                TemplateVarDoc {
                    token: "{recipient}",
                    description: "Recipient username(s)",
                },
            ],
            "gift" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Sender username",
                },
                TemplateVarDoc {
                    token: "{count}",
                    description: "Number of Kicks / gifts sent",
                },
                TemplateVarDoc {
                    token: "{reward}",
                    description: "Gift name ({gift})",
                },
                TemplateVarDoc {
                    token: "{message}",
                    description: "Sender message",
                },
            ],
            "redemption" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Redeemer username",
                },
                TemplateVarDoc {
                    token: "{reward}",
                    description: "Channel reward title",
                },
                TemplateVarDoc {
                    token: "{amount}",
                    description: "Point cost",
                },
                TemplateVarDoc {
                    token: "{message}",
                    description: "User input / message",
                },
            ],
            "raid" => vec![
                TemplateVarDoc {
                    token: "{user}",
                    description: "Host / raid channel username",
                },
                TemplateVarDoc {
                    token: "{count}",
                    description: "Viewer count ({viewers})",
                },
            ],
            "follow" => vec![TemplateVarDoc {
                token: "{user}",
                description: "Follower username",
            }],
            _ => default_template_vars(),
        },
        _ => default_template_vars(),
    }
}

fn default_template_vars() -> Vec<TemplateVarDoc<'static>> {
    vec![
        TemplateVarDoc {
            token: "{user}",
            description: "Chatter / actor username",
        },
        TemplateVarDoc {
            token: "{message}",
            description: "Chat or event message",
        },
    ]
}

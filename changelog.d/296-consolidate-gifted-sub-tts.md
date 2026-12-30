### Changed
- **Twitch Multi-Gift Sub TTS Consolidation (#296)**: Consolidated Twitch multi-gift subscription bursts across both EventSub (`community_sub_gift` + `sub_gift`) and IRC (`submysterygift` + `subgift` / `anonsubgift`) so TTS announces only the single summary gift event instead of repeating individual recipient announcements. Individual community gift recipients are now emitted as `gift_redemption` events (defaulting to TTS disabled in Twitch notification settings, mirroring YouTube), while standalone single-sub gifts continue to announce normally.

### Fixed
- **Singular Gift Subscription Phrasing (#296)**: Fixed default `gift_sub` TTS announcements when gifting a single subscription (avoiding `"1 subscriptions!"` while preserving custom user notification templates).

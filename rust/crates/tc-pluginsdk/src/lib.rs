//! Pure-Rust guest SDK for TownCrier plugins (native IPC + declarative UI).
//!
//! Mirrors Go packages `pkg/pluginsdk` and `pkg/pluginsdk/ui` with exact wire
//! compatibility for the `TCRP` binary preamble, bearer token framing,
//! length-prefixed Protobuf envelopes, ABI version negotiation, and declarative
//! UI builder / patch batch messages.
//!
//! Note: WASI linear-memory exports (`tc_alloc`/`tc_free`/`tc_dispatch`) require
//! raw pointer dereferencing in Go (`transport_wasm.go`) and are intentionally
//! omitted here because this crate enforces `#![forbid(unsafe_code)]`.
#![forbid(unsafe_code)]

pub mod errors;
pub mod framing;
pub mod host;
pub mod plugin;
pub mod transport_native;
pub mod ui;

pub use errors::{from_proto, to_proto, ApiError, SdkError};
pub use framing::{
    pack_abi_version, read_frame, read_preamble, unpack_abi_version, write_frame, write_preamble,
    FramingError, Preamble, ABI_MAJOR, ABI_MINOR, ABI_PATCH, ENV_IPC_ADDR, ENV_IPC_TOKEN,
    MAX_FRAME_BYTES, MAX_PREAMBLE_TOKEN_BYTES, PREAMBLE_HEADER_LEN, PREAMBLE_MAGIC,
};
pub use host::{
    action_value_bool, action_value_float, action_value_int, action_value_string, get_arg_string,
    get_setting_bool, get_setting_number, get_setting_string, set_arg_bool, set_arg_float,
    set_arg_int, set_arg_string, set_setting_bool, set_setting_button, set_setting_info,
    set_setting_link, set_setting_number, set_setting_string, Host, HostLocation, HostTransport,
};
pub use plugin::{dispatch_envelope, ActionOutcome, OverlayAsset, Plugin};
pub use transport_native::{run, serve_conn, serve_tcp};

// Go Test* inventory checklist (9 total across pkg/pluginsdk & pkg/pluginsdk/ui):
// pkg/pluginsdk/sdk_test.go (7):
//   - TestFrameAndPreambleRoundTrip         -> framing::tests::frame_and_preamble_round_trip
//   - TestAPIErrorRoundTrip                 -> errors::tests::api_error_round_trip
//   - TestSettingsMapHelpers                -> host::tests::settings_map_helpers
//   - TestDispatchOnOverlayStyleChanged     -> plugin::tests::dispatch_on_overlay_style_changed
//   - TestDispatchOnMicActivity             -> plugin::tests::dispatch_on_mic_activity
//   - TestDispatchOnWSEventAndHostWSHelpers -> plugin::tests::dispatch_on_ws_event_and_host_ws_helpers
//   - TestDispatchOnVoiceTranscript         -> plugin::tests::dispatch_on_voice_transcript
// pkg/pluginsdk/sdk_native_test.go (1):
//   - TestServeConnFullDuplexPipe           -> transport_native::tests::serve_conn_full_duplex_pipe
// pkg/pluginsdk/ui/ui_test.go (1):
//   - TestBuildersAndPatchRoundTrip         -> ui::tests::builders_and_patch_round_trip

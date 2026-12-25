### Added
- **Plugin overlay `StyleSchema` parity (#254, #256)**: Added `button`, `link`, copyable `info`, and `file` media picker support across **Settings → OBS & Overlays** and `/overlay/designer`, plus optional `unit` suffixes on `SettingField` sliders.
- **Host-managed plugin overlay media routes (#256)**: Added size-capped, extension-validated, SVG-sanitized `POST/GET/DELETE /plugins/<uuid>/media` endpoints (with strict CSP and `nosniff` headers) and `POST /plugins/<uuid>/action` (`OnConfigAction`).
- **Optional plugin capabilities & SDK discovery (#257)**: Added `optional_capabilities` on `Manifest`, `granted_capabilities` on `InitRequest` (Plugin API `v1.7.0`, advertising `overlay.widgets.v2` and `capabilities.optional.v1`), and `HasCapability`, `HasGrantedCapability`, `SupportedCapabilities`, `GrantedCapabilities`, `HostAppVersion`, and `HostAPIVersion` helpers on `pluginsdk.Host`.

### Changed
- **Targeted plugin overlay style updates (#254)**: Updating a plugin widget's style now emits targeted `plugin_style` events without triggering a global `BroadcastOverlayReload()` across unrelated overlays.

### Fixed
- **Float slider precision in overlay editors (#254)**: Rounded slider readouts and persisted values to `step` precision (eliminating floating-point noise such as `0.6500000000000001`).
- **Plugin reload lifecycle & catalog updates (#255)**: Replayed saved `PluginOverlayStyles` after plugin startup/reload, cleared cached `pluginLastEvents` on stop/disable/reload, added targeted `plugin_reloaded` SSE events (`onReload` in `sdk.js`), and updated catalog installs/updates to stop and reload only the target plugin instead of restarting every installed plugin.
- **Scroll-pass over plugin form & log fields**: Replaced raw text, multiline, and password entries in plugin Configure dialogs, Logs dialogs, and bot plugin parameter editors with `ScrollPassEntry` variants and taught scroll binding/fallback traversal to recurse through `*widget.Accordion`, `*widget.PopUp`, and `*container.ThemeOverride`.

### Added
- **HTTP Request Sub-Action UI Controls (`internal/ui`)**: Added a multi-line **Headers** editor (`Header-Name: Value` with `%var%` picker), the `DELETE` HTTP method option, and a **Parse JSON** response checkbox to the **Send HTTP Request** sub-action editor dialog.

### Fixed
- **Automatic JSON `Content-Type` & Error Logging (`internal/bot`)**: `http_request` sub-actions now automatically set `Content-Type: application/json` when sending a valid JSON object/array body without an explicit `Content-Type` header, skip whitespace-only header keys, and log blocked URLs, transport errors, and HTTP `>= 400` responses to the application log.

### Security
- **Unquoted JSON Placeholder Injection Protection (`internal/bot`)**: Hardened `interpolateJSONAware` to parse unquoted `%...%`, `~...~`, and `$math(...)$` value placeholders before decoding JSON templates, emitting raw JSON primitives only for strict RFC 8259 numbers, `true`, `false`, or `null` and JSON-escaping all other values as strings (protecting `http_request`, `overlay_broadcast`, and OBS `custom_request` payloads).

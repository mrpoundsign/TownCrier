package streamerbot

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

const (
	sbaeMagic           = "SBAE"
	sbe1Magic           = "SBE1"
	ns4eMagic           = "NS4E"
	maxDecompressedSize = 16 << 20 // 16 MiB gzip bomb guard
)

// FlexString decodes JSON string, number, or boolean values into a string.
type FlexString string

// UnmarshalJSON implements json.Unmarshaler.
func (f *FlexString) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = ""
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		*f = FlexString(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(trimmed, &n); err == nil {
		*f = FlexString(n.String())
		return nil
	}
	var b bool
	if err := json.Unmarshal(trimmed, &b); err == nil {
		*f = FlexString(strconv.FormatBool(b))
		return nil
	}
	return fmt.Errorf("invalid string/number value %s", string(trimmed))
}

// FlexType captures Streamer.bot's type field, which may be an integer enum ID or a string identifier.
type FlexType struct {
	Int    int
	HasInt bool
	Str    string
}

// UnmarshalJSON implements json.Unmarshaler.
func (f *FlexType) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = FlexType{}
		return nil
	}
	var i int
	if err := json.Unmarshal(trimmed, &i); err == nil {
		*f = FlexType{Int: i, HasInt: true, Str: strconv.Itoa(i)}
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		clean := strings.TrimSpace(s)
		if parsed, convErr := strconv.Atoi(clean); convErr == nil {
			*f = FlexType{Int: parsed, HasInt: true, Str: clean}
			return nil
		}
		*f = FlexType{Str: clean}
		return nil
	}
	return fmt.Errorf("invalid Streamer.bot type value %s", string(trimmed))
}

// String returns the canonical string representation of the type.
func (f FlexType) String() string {
	if f.Str != "" {
		return f.Str
	}
	if f.HasInt {
		return strconv.Itoa(f.Int)
	}
	return ""
}

// MarshalJSON implements json.Marshaler.
func (f FlexType) MarshalJSON() ([]byte, error) {
	if f.HasInt && (f.Str == "" || f.Str == strconv.Itoa(f.Int)) {
		return json.Marshal(f.Int)
	}
	return json.Marshal(f.Str)
}

// ExportMeta holds metadata from a Streamer.bot export package.
type ExportMeta struct {
	Version            FlexString `json:"version,omitempty"`
	ExportVersion      int        `json:"exportVersion,omitempty"`
	Name               string     `json:"name,omitempty"`
	Author             string     `json:"author,omitempty"`
	Description        string     `json:"description,omitempty"`
	ExportedAt         string     `json:"exportedAt,omitempty"`
	StreamerBotVersion string     `json:"streamerBotVersion,omitempty"`
}

// ExportData holds the exported entities inside a Streamer.bot package.
type ExportData struct {
	Actions  []SBAction  `json:"actions,omitempty"`
	Commands []SBCommand `json:"commands,omitempty"`
	Timers   []SBTimer   `json:"timers,omitempty"`
	Queues   []SBQueue   `json:"queues,omitempty"`
}

// ExportPackage represents a decoded Streamer.bot `.sb` / JSON export payload.
type ExportPackage struct {
	Meta ExportMeta `json:"meta"`
	Data ExportData `json:"data"`

	// Top-level fallback fields for flat or 1.0.x Streamer.bot JSON exports.
	Version        FlexString  `json:"version,omitempty"`
	ExportedFrom   string      `json:"exportedFrom,omitempty"`
	MinimumVersion string      `json:"minimumVersion,omitempty"`
	Name           string      `json:"name,omitempty"`
	Author         string      `json:"author,omitempty"`
	Description    string      `json:"description,omitempty"`
	Actions        []SBAction  `json:"actions,omitempty"`
	Commands       []SBCommand `json:"commands,omitempty"`
	Timers         []SBTimer   `json:"timers,omitempty"`
	Queues         []SBQueue   `json:"queues,omitempty"`
}

// SBQueue represents an exported Streamer.bot action queue.
type SBQueue struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Blocking bool   `json:"blocking"`
}

// SBAction represents a Streamer.bot action containing sub-actions and triggers.
type SBAction struct {
	ID         string        `json:"id"`
	Name       string        `json:"name"`
	Group      string        `json:"group,omitempty"`
	Enabled    *bool         `json:"enabled,omitempty"`
	Queue      string        `json:"queue,omitempty"`
	QueueID    string        `json:"queueId,omitempty"`
	Concurrent bool          `json:"concurrent,omitempty"`
	SubActions []SBSubAction `json:"subActions,omitempty"`
	Triggers   []SBTrigger   `json:"triggers,omitempty"`
}

// IsEnabled reports whether the action is enabled (defaults to true when omitted).
func (a SBAction) IsEnabled() bool {
	if a.Enabled == nil {
		return true
	}
	return *a.Enabled
}

// UnmarshalJSON decodes SBAction and falls back to the legacy v0.1/v0.2 "actions" key when subActions is empty.
func (a *SBAction) UnmarshalJSON(data []byte) error {
	type alias SBAction
	var parsed struct {
		alias
		LegacyActions []SBSubAction `json:"actions,omitempty"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return err
	}
	*a = SBAction(parsed.alias)
	if len(a.SubActions) == 0 && len(parsed.LegacyActions) > 0 {
		a.SubActions = parsed.LegacyActions
	}
	return nil
}

// SBTrigger represents a trigger attached to a Streamer.bot action.
type SBTrigger struct {
	ID        string         `json:"id"`
	Type      FlexType       `json:"type"`
	Name      string         `json:"name,omitempty"`
	Enabled   *bool          `json:"enabled,omitempty"`
	Category  string         `json:"category,omitempty"`
	CommandID string         `json:"commandId,omitempty"`
	Raw       map[string]any `json:"-"`
}

// IsEnabled reports whether the trigger is enabled (defaults to true when omitted).
func (t SBTrigger) IsEnabled() bool {
	if t.Enabled == nil {
		return true
	}
	return *t.Enabled
}

// UnmarshalJSON decodes SBTrigger and preserves both top-level and nested "data" properties in Raw.
func (t *SBTrigger) UnmarshalJSON(data []byte) error {
	type alias SBTrigger
	var parsed alias
	if err := json.Unmarshal(data, &parsed); err != nil {
		return err
	}
	raw, err := decodeFlatRawMap(data)
	if err != nil {
		return err
	}
	*t = SBTrigger(parsed)
	t.Raw = raw
	if t.Type.String() == "" {
		if typ := rawString(raw, "eventName", "triggerType", "typeName"); typ != "" {
			t.Type = FlexType{Str: typ}
		}
	}
	if t.CommandID == "" {
		t.CommandID = rawString(raw, "commandId", "command_id")
	}
	return nil
}

// SBSubAction represents a step inside a Streamer.bot action.
type SBSubAction struct {
	ID         string         `json:"id"`
	Type       FlexType       `json:"type"`
	Name       string         `json:"name,omitempty"`
	Enabled    *bool          `json:"enabled,omitempty"`
	Index      int            `json:"index,omitempty"`
	Weight     float64        `json:"weight,omitempty"`
	SubActions []SBSubAction  `json:"subActions,omitempty"`
	Raw        map[string]any `json:"-"`
}

// IsEnabled reports whether the sub-action is enabled (defaults to true when omitted).
func (s SBSubAction) IsEnabled() bool {
	if s.Enabled == nil {
		return true
	}
	return *s.Enabled
}

// UnmarshalJSON decodes SBSubAction and preserves both top-level and nested "data" properties in Raw,
// falling back to the legacy v0.1/v0.2 "actions" key when subActions is empty.
func (s *SBSubAction) UnmarshalJSON(data []byte) error {
	type alias SBSubAction
	var parsed struct {
		alias
		LegacyActions []SBSubAction `json:"actions,omitempty"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return err
	}
	raw, err := decodeFlatRawMap(data)
	if err != nil {
		return err
	}
	*s = SBSubAction(parsed.alias)
	if len(s.SubActions) == 0 && len(parsed.LegacyActions) > 0 {
		s.SubActions = parsed.LegacyActions
	}
	s.Raw = raw
	if s.Type.String() == "" {
		if typ := rawString(raw, "actionType", "subActionType", "typeName", "kind"); typ != "" {
			s.Type = FlexType{Str: typ}
		}
	}
	return nil
}

// FlexSources decodes Streamer.bot command sources from either a []string or an integer bitmask.
type FlexSources []string

// UnmarshalJSON implements json.Unmarshaler.
func (f *FlexSources) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = nil
		return nil
	}
	var list []string
	if err := json.Unmarshal(trimmed, &list); err == nil {
		*f = FlexSources(list)
		return nil
	}
	var mask int64
	if err := json.Unmarshal(trimmed, &mask); err == nil {
		if mask <= 0 {
			*f = nil
			return nil
		}
		var out []string
		if mask&(1<<0) != 0 {
			out = append(out, "TwitchChat")
		}
		if mask&(1<<1) != 0 {
			out = append(out, "TwitchWhisper")
		}
		if mask&(1<<10) != 0 {
			out = append(out, "YouTubeMessage")
		}
		if mask&(1<<21) != 0 {
			out = append(out, "KickChat")
		}
		*f = FlexSources(out)
		return nil
	}
	return fmt.Errorf("invalid Streamer.bot sources value %s", string(trimmed))
}

// SBCommand represents a Streamer.bot chat command definition.
type SBCommand struct {
	ID              string         `json:"id"`
	Name            string         `json:"name"`
	Enabled         *bool          `json:"enabled,omitempty"`
	Command         string         `json:"command,omitempty"`
	Commands        []string       `json:"commands,omitempty"`
	Location        int            `json:"location,omitempty"`
	Mode            int            `json:"mode,omitempty"`
	CaseSensitive   bool           `json:"caseSensitive,omitempty"`
	GlobalCooldown  int            `json:"globalCooldown,omitempty"`
	UserCooldown    int            `json:"userCooldown,omitempty"`
	Group           string         `json:"group,omitempty"`
	PermittedGroups []string       `json:"permittedGroups,omitempty"`
	Sources         FlexSources    `json:"sources,omitempty"`
	GrantType       int            `json:"grantType,omitempty"`
	Raw             map[string]any `json:"-"`
}

// IsEnabled reports whether the command is enabled (defaults to true when omitted).
func (c SBCommand) IsEnabled() bool {
	if c.Enabled == nil {
		return true
	}
	return *c.Enabled
}

// UnmarshalJSON decodes SBCommand and preserves extra fields in Raw.
func (c *SBCommand) UnmarshalJSON(data []byte) error {
	type alias SBCommand
	var parsed alias
	if err := json.Unmarshal(data, &parsed); err != nil {
		return err
	}
	raw, err := decodeFlatRawMap(data)
	if err != nil {
		return err
	}
	*c = SBCommand(parsed)
	c.Raw = raw
	return nil
}

// SBTimer represents a Streamer.bot timed action definition.
type SBTimer struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Enabled    *bool  `json:"enabled,omitempty"`
	Interval   int    `json:"interval,omitempty"`
	Lines      int    `json:"lines,omitempty"`
	OnlineOnly bool   `json:"onlineOnly,omitempty"`
	LiveOnly   bool   `json:"liveOnly,omitempty"`
	ActionID   string `json:"actionId,omitempty"`
	ActionName string `json:"actionName,omitempty"`
	Repeat     *bool  `json:"repeat,omitempty"`
}

// IsEnabled reports whether the timer is enabled (defaults to true when omitted).
func (t SBTimer) IsEnabled() bool {
	if t.Enabled == nil {
		return true
	}
	return *t.Enabled
}

// DecodeFile reads and decodes a Streamer.bot `.sb` or `.json` file from disk.
func DecodeFile(path string) (*ExportPackage, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read Streamer.bot export file: %w", err)
	}
	return Decode(raw)
}

// DecodeString decodes a pasted Streamer.bot export string (`SBE1...`, `U0JFMS...`, `H4sI...`, or raw JSON).
func DecodeString(raw string) (*ExportPackage, error) {
	return Decode([]byte(raw))
}

// Decode parses raw bytes from a Streamer.bot `.sb` file or pasted export string into an ExportPackage.
func Decode(raw []byte) (*ExportPackage, error) {
	cleaned := bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) // Strip UTF-8 BOM
	cleaned = bytes.TrimSpace(cleaned)
	if len(cleaned) == 0 {
		return nil, errors.New("empty Streamer.bot export payload")
	}

	jsonBytes, err := unwrapPayloadToJSON(cleaned)
	if err != nil {
		return nil, err
	}

	var pkg ExportPackage
	if err := json.Unmarshal(jsonBytes, &pkg); err != nil {
		return nil, fmt.Errorf("invalid Streamer.bot JSON payload: %w", err)
	}
	mergePackageFallbacks(&pkg)

	if len(pkg.Data.Actions) == 0 &&
		len(pkg.Data.Commands) == 0 &&
		len(pkg.Data.Timers) == 0 &&
		len(pkg.Data.Queues) == 0 {
		return nil, errors.New("decoded JSON contains no Streamer.bot actions, commands, timers, or queues")
	}

	return &pkg, nil
}

// EncodeSBE1 serializes pkg as a canonical Base64-encoded SBE1+Gzip export string (`U0JFM...`).
func EncodeSBE1(pkg *ExportPackage) (string, error) {
	return encodeWithMagic(pkg, sbe1Magic)
}

// EncodeSBAE serializes pkg as a Streamer.bot 1.0.x Base64-encoded SBAE+Gzip export string (`U0JBR...`).
func EncodeSBAE(pkg *ExportPackage) (string, error) {
	return encodeWithMagic(pkg, sbaeMagic)
}

// EncodeNS4E serializes pkg as a legacy Base64-encoded NS4E+Gzip export string (`TlM0...`).
func EncodeNS4E(pkg *ExportPackage) (string, error) {
	return encodeWithMagic(pkg, ns4eMagic)
}

func encodeWithMagic(pkg *ExportPackage, magic string) (string, error) {
	if pkg == nil {
		return "", errors.New("nil export package")
	}
	rawJSON, err := json.Marshal(pkg)
	if err != nil {
		return "", fmt.Errorf("marshal Streamer.bot export JSON: %w", err)
	}
	var gzBuf bytes.Buffer
	gzBuf.WriteString(magic)
	zw := gzip.NewWriter(&gzBuf)
	if _, err := zw.Write(rawJSON); err != nil {
		_ = zw.Close()
		return "", fmt.Errorf("compress Streamer.bot export: %w", err)
	}
	if err := zw.Close(); err != nil {
		return "", fmt.Errorf("finalize compressed Streamer.bot export: %w", err)
	}
	return base64.StdEncoding.EncodeToString(gzBuf.Bytes()), nil
}

func unwrapPayloadToJSON(cleaned []byte) ([]byte, error) {
	if cleaned[0] == '{' {
		return cleaned, nil
	}
	if isGzipHeader(cleaned) {
		return gunzipBounded(cleaned)
	}
	if magic, ok := matchMagicHeader(cleaned); ok {
		return unwrapSBHeaderBytes(cleaned, magic)
	}

	compact := stripWhitespace(cleaned)
	decoded, err := decodeBase64Flexible(compact)
	if err != nil {
		return nil, fmt.Errorf("unrecognized Streamer.bot export format (expected SBAE/SBE1/NS4E/Base64, Gzip, or JSON): %w", err)
	}
	decoded = bytes.TrimSpace(decoded)
	if len(decoded) == 0 {
		return nil, errors.New("decoded Streamer.bot payload is empty")
	}
	if magic, ok := matchMagicHeader(decoded); ok {
		return unwrapSBHeaderBytes(decoded, magic)
	}
	if isGzipHeader(decoded) {
		return gunzipBounded(decoded)
	}
	if decoded[0] == '{' {
		return decoded, nil
	}
	return nil, errors.New("decoded payload does not contain valid SBAE, SBE1, NS4E, Gzip, or JSON data")
}

func matchMagicHeader(b []byte) (string, bool) {
	for _, magic := range []string{sbaeMagic, sbe1Magic, ns4eMagic} {
		if bytes.HasPrefix(b, []byte(magic)) {
			return magic, true
		}
	}
	return "", false
}

func unwrapSBHeaderBytes(data []byte, magic string) ([]byte, error) {
	rest := data[len(magic):]
	if len(rest) == 0 {
		return nil, fmt.Errorf("truncated %s payload after header", magic)
	}
	// Scan the first 16 bytes after SBAE/SBE1 for gzip magic (\x1f\x8b) to handle optional header/length bytes.
	searchWindow := min(len(rest), 16)
	if idx := bytes.Index(rest[:searchWindow], []byte{0x1F, 0x8B}); idx >= 0 {
		return gunzipBounded(rest[idx:])
	}
	trimmed := bytes.TrimSpace(rest)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		return trimmed, nil
	}
	compact := stripWhitespace(rest)
	if decoded, err := decodeBase64Flexible(compact); err == nil {
		decoded = bytes.TrimSpace(decoded)
		if isGzipHeader(decoded) {
			return gunzipBounded(decoded)
		}
		if len(decoded) > 0 && decoded[0] == '{' {
			return decoded, nil
		}
	}
	return nil, fmt.Errorf("%s header found, but compressed gzip or JSON payload is missing or corrupted", magic)
}

func gunzipBounded(gz []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, fmt.Errorf("corrupt gzip Streamer.bot payload: %w", err)
	}
	defer func() { _ = zr.Close() }()

	limited := io.LimitReader(zr, maxDecompressedSize+1)
	out, err := io.ReadAll(limited)
	if err != nil {
		return nil, fmt.Errorf("decompress Streamer.bot payload: %w", err)
	}
	if len(out) > maxDecompressedSize {
		return nil, fmt.Errorf("decompressed Streamer.bot payload exceeds %d MiB limit", maxDecompressedSize/(1<<20))
	}
	out = bytes.TrimPrefix(out, []byte{0xEF, 0xBB, 0xBF})
	out = bytes.TrimSpace(out)
	if len(out) == 0 || out[0] != '{' {
		return nil, errors.New("decompressed Streamer.bot payload is not a JSON object")
	}
	return out, nil
}

func isGzipHeader(b []byte) bool {
	return len(b) >= 2 && b[0] == 0x1F && b[1] == 0x8B
}

func stripWhitespace(in []byte) []byte {
	out := make([]byte, 0, len(in))
	for _, b := range in {
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		default:
			out = append(out, b)
		}
	}
	return out
}

func decodeBase64Flexible(b64 []byte) ([]byte, error) {
	if len(b64) == 0 {
		return nil, errors.New("empty base64 input")
	}
	s := string(b64)
	encodings := []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	}
	var lastErr error
	for _, enc := range encodings {
		out, err := enc.DecodeString(s)
		if err == nil {
			return out, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func mergePackageFallbacks(pkg *ExportPackage) {
	if pkg.Meta.Version == "" && pkg.Version != "" {
		pkg.Meta.Version = pkg.Version
	}
	if pkg.Meta.StreamerBotVersion == "" && pkg.ExportedFrom != "" {
		pkg.Meta.StreamerBotVersion = pkg.ExportedFrom
	}
	if pkg.Meta.Name == "" {
		pkg.Meta.Name = pkg.Name
	}
	if pkg.Meta.Author == "" {
		pkg.Meta.Author = pkg.Author
	}
	if pkg.Meta.Description == "" {
		pkg.Meta.Description = pkg.Description
	}
	if len(pkg.Data.Actions) == 0 && len(pkg.Actions) > 0 {
		pkg.Data.Actions = pkg.Actions
	}
	if len(pkg.Data.Commands) == 0 && len(pkg.Commands) > 0 {
		pkg.Data.Commands = pkg.Commands
	}
	if len(pkg.Data.Timers) == 0 && len(pkg.Timers) > 0 {
		pkg.Data.Timers = pkg.Timers
	}
	if len(pkg.Data.Queues) == 0 && len(pkg.Queues) > 0 {
		pkg.Data.Queues = pkg.Queues
	}
}

func decodeFlatRawMap(data []byte) (map[string]any, error) {
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	if nested, ok := raw["data"].(map[string]any); ok {
		for k, v := range nested {
			if _, exists := raw[k]; !exists {
				raw[k] = v
			}
		}
	}
	return raw, nil
}

func lookupRawFold(raw map[string]any, keys ...string) (any, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	for _, k := range keys {
		if v, ok := raw[k]; ok && v != nil {
			return v, true
		}
	}
	for _, k := range keys {
		for rk, rv := range raw {
			if strings.EqualFold(rk, k) && rv != nil {
				return rv, true
			}
		}
	}
	return nil, false
}

func rawString(raw map[string]any, keys ...string) string {
	v, ok := lookupRawFold(raw, keys...)
	if !ok {
		return ""
	}
	switch val := v.(type) {
	case string:
		return val
	case float64:
		return strconv.FormatFloat(val, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(val)
	default:
		return ""
	}
}

func rawInt(raw map[string]any, keys ...string) (int, bool) {
	v, ok := lookupRawFold(raw, keys...)
	if !ok {
		return 0, false
	}
	switch val := v.(type) {
	case float64:
		return int(val), true
	case int:
		return val, true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(val))
		if err == nil {
			return n, true
		}
	}
	return 0, false
}

func rawFloat(raw map[string]any, keys ...string) (float64, bool) {
	v, ok := lookupRawFold(raw, keys...)
	if !ok {
		return 0, false
	}
	switch val := v.(type) {
	case float64:
		return val, true
	case int:
		return float64(val), true
	case string:
		n, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
		if err == nil {
			return n, true
		}
	}
	return 0, false
}

func rawBool(raw map[string]any, keys ...string) (bool, bool) {
	v, ok := lookupRawFold(raw, keys...)
	if !ok {
		return false, false
	}
	switch val := v.(type) {
	case bool:
		return val, true
	case float64:
		return val != 0, true
	case string:
		b, err := strconv.ParseBool(strings.TrimSpace(val))
		if err == nil {
			return b, true
		}
	}
	return false, false
}

func rawStringSlice(raw map[string]any, keys ...string) []string {
	v, ok := lookupRawFold(raw, keys...)
	if !ok {
		return nil
	}
	switch val := v.(type) {
	case []string:
		return val
	case []any:
		out := make([]string, 0, len(val))
		for _, item := range val {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	case string:
		parts := strings.Split(val, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if clean := strings.TrimSpace(p); clean != "" {
				out = append(out, clean)
			}
		}
		return out
	default:
		return nil
	}
}

func rawStringMap(raw map[string]any, keys ...string) map[string]string {
	v, ok := lookupRawFold(raw, keys...)
	if !ok {
		return nil
	}
	m, ok := v.(map[string]any)
	if !ok || len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, rv := range m {
		if s, ok := rv.(string); ok {
			out[k] = s
		} else if rv != nil {
			out[k] = fmt.Sprint(rv)
		}
	}
	return out
}

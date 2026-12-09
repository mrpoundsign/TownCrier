package streamerbot

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func sampleRawPackage() *ExportPackage {
	enabled := true
	return &ExportPackage{
		Meta: ExportMeta{
			Version:            "1.0.0",
			Name:               "Unit Test Export",
			Author:             "TownCrier",
			StreamerBotVersion: "0.2.8",
		},
		Data: ExportData{
			Actions: []SBAction{
				{
					ID:      "act-so",
					Name:    "Shoutout",
					Group:   "Chat",
					Enabled: &enabled,
					SubActions: []SBSubAction{
						{
							ID:      "sa-1",
							Type:    FlexType{Str: "Twitch.Chat.SendMessage"},
							Name:    "Send Chat",
							Enabled: &enabled,
							Raw: map[string]any{
								"message": "Check out %targetUserName%!",
							},
						},
					},
					Triggers: []SBTrigger{
						{
							ID:        "trg-1",
							Type:      FlexType{Str: "Core.Command"},
							Name:      "!so",
							Enabled:   &enabled,
							CommandID: "cmd-so",
						},
					},
				},
			},
			Commands: []SBCommand{
				{
					ID:             "cmd-so",
					Name:           "Shoutout Command",
					Enabled:        &enabled,
					Command:        "!so",
					Commands:       []string{"!shoutout"},
					GlobalCooldown: 10,
				},
			},
		},
	}
}

func TestDecodeFormatsRoundTrip(t *testing.T) {
	pkg := sampleRawPackage()
	rawJSON, err := json.Marshal(pkg)
	require.NoError(t, err)

	t.Run("EncodeSBE1_RoundTrip", func(t *testing.T) {
		encoded, err := EncodeSBE1(pkg)
		require.NoError(t, err)
		require.True(t, strings.HasPrefix(encoded, "U0JFM"))

		// Include newlines and spaces to verify whitespace stripping.
		withWhitespace := encoded[:12] + "\n  " + encoded[12:24] + "\r\n" + encoded[24:]
		decoded, err := DecodeString(withWhitespace)
		require.NoError(t, err)
		require.Equal(t, "Unit Test Export", decoded.Meta.Name)
		require.Len(t, decoded.Data.Actions, 1)
		require.Equal(t, "Shoutout", decoded.Data.Actions[0].Name)
		require.Len(t, decoded.Data.Commands, 1)
	})

	t.Run("SBE1_With4ByteHeaderAndGzip", func(t *testing.T) {
		var buf bytes.Buffer
		buf.WriteString("SBE1")
		buf.Write([]byte{0x01, 0x00, 0x00, 0x00})
		zw := gzip.NewWriter(&buf)
		_, err := zw.Write(rawJSON)
		require.NoError(t, err)
		require.NoError(t, zw.Close())

		b64 := base64.StdEncoding.EncodeToString(buf.Bytes())
		decoded, err := DecodeString(b64)
		require.NoError(t, err)
		require.Len(t, decoded.Data.Actions, 1)
	})

	t.Run("LiteralSBE1Prefix_Base64Gzip", func(t *testing.T) {
		var gz bytes.Buffer
		zw := gzip.NewWriter(&gz)
		_, err := zw.Write(rawJSON)
		require.NoError(t, err)
		require.NoError(t, zw.Close())

		payload := "SBE1" + base64.StdEncoding.EncodeToString(gz.Bytes())
		decoded, err := DecodeString(payload)
		require.NoError(t, err)
		require.Len(t, decoded.Data.Actions, 1)
	})

	t.Run("RawBase64Gzip_H4sI", func(t *testing.T) {
		var gz bytes.Buffer
		zw := gzip.NewWriter(&gz)
		_, err := zw.Write(rawJSON)
		require.NoError(t, err)
		require.NoError(t, zw.Close())

		b64 := base64.StdEncoding.EncodeToString(gz.Bytes())
		require.True(t, strings.HasPrefix(b64, "H4sI"))
		decoded, err := DecodeString(b64)
		require.NoError(t, err)
		require.Len(t, decoded.Data.Actions, 1)
	})

	t.Run("RawGzipBytes", func(t *testing.T) {
		var gz bytes.Buffer
		zw := gzip.NewWriter(&gz)
		_, err := zw.Write(rawJSON)
		require.NoError(t, err)
		require.NoError(t, zw.Close())

		decoded, err := Decode(gz.Bytes())
		require.NoError(t, err)
		require.Len(t, decoded.Data.Actions, 1)
	})

	t.Run("RawJSON_WithBOM_AndFlatLayout", func(t *testing.T) {
		flat := `{
			"version": 1,
			"name": "Flat Export",
			"actions": [
				{
					"id": "a1",
					"name": "Say Hi",
					"subActions": [
						{"id": "s1", "type": 1001, "data": {"message": "hello %userName%"}}
					]
				}
			]
		}`
		withBOM := append([]byte{0xEF, 0xBB, 0xBF}, []byte(flat)...)
		decoded, err := Decode(withBOM)
		require.NoError(t, err)
		require.Equal(t, "1", string(decoded.Meta.Version))
		require.Equal(t, "Flat Export", decoded.Meta.Name)
		require.Len(t, decoded.Data.Actions, 1)
		require.True(t, decoded.Data.Actions[0].SubActions[0].Type.HasInt)
		require.Equal(t, 1001, decoded.Data.Actions[0].SubActions[0].Type.Int)
		require.Equal(t, "hello %userName%", rawString(decoded.Data.Actions[0].SubActions[0].Raw, "message"))
	})

	t.Run("DecodeFile", func(t *testing.T) {
		encoded, err := EncodeSBE1(pkg)
		require.NoError(t, err)
		p := filepath.Join(t.TempDir(), "test.sb")
		require.NoError(t, os.WriteFile(p, []byte(encoded), 0o600))

		decoded, err := DecodeFile(p)
		require.NoError(t, err)
		require.Len(t, decoded.Data.Actions, 1)
	})

	t.Run("SBAE_StreamerBot10x_Format", func(t *testing.T) {
		sbaeJSON := `{
			"meta": {"name": "Unit Conversion", "author": "Rondhi", "version": "1.0.0"},
			"version": 24,
			"exportedFrom": "1.0.7",
			"minimumVersion": "1.0.0",
			"data": {
				"commands": [
					{"id": "cmd-1", "name": "Convert", "enabled": false, "command": "!convert\n!conv", "sources": 2098177, "userCooldown": 10}
				],
				"actions": [
					{
						"id": "act-1",
						"name": "Convert Check",
						"enabled": true,
						"subActions": [
							{"id": "grp-1", "type": 99900, "name": "Init", "weight": 0.0, "subActions": [
								{"id": "sa-1", "type": 123, "weight": 0.0, "variableName": "sendAsBot", "value": true}
							]}
						],
						"triggers": [{"id": "trg-1", "type": 401, "commandId": "cmd-1", "enabled": true}]
					}
				]
			}
		}`
		var gz bytes.Buffer
		gz.WriteString("SBAE")
		zw := gzip.NewWriter(&gz)
		_, err := zw.Write([]byte(sbaeJSON))
		require.NoError(t, err)
		require.NoError(t, zw.Close())

		b64 := base64.StdEncoding.EncodeToString(gz.Bytes())
		require.True(t, strings.HasPrefix(b64, "U0JBR"))

		decoded, err := DecodeString(b64)
		require.NoError(t, err)
		require.Equal(t, "1.0.7", decoded.Meta.StreamerBotVersion)
		require.Len(t, decoded.Data.Commands, 1)
		require.Equal(t, FlexSources{"TwitchChat", "YouTubeMessage", "KickChat"}, decoded.Data.Commands[0].Sources)
		require.Len(t, decoded.Data.Actions, 1)
		require.Equal(t, 0.0, decoded.Data.Actions[0].SubActions[0].Weight)
	})
}

func TestDecodeErrors(t *testing.T) {
	cases := []struct {
		name string
		raw  []byte
	}{
		{name: "empty", raw: []byte("   \r\n ")},
		{name: "invalid_base64", raw: []byte("not-valid-base64!!!")},
		{name: "corrupt_gzip", raw: []byte{0x1F, 0x8B, 0x08, 0x00, 0xFF, 0xFF}},
		{name: "truncated_sbe1", raw: []byte("SBE1")},
		{name: "non_sb_json", raw: []byte(`{"hello":"world"}`)},
		{name: "malformed_json", raw: []byte(`{"actions":[`)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Decode(tc.raw)
			require.Error(t, err)
		})
	}
}

func TestDecodeNS4EMagicAndLegacyActionsFallback(t *testing.T) {
	t.Parallel()

	legacyJSON := `{
		"version": 12,
		"actions": [
			{
				"id": "act-legacy",
				"name": "Legacy Action",
				"enabled": true,
				"actions": [
					{
						"id": "grp-legacy",
						"type": 99900,
						"name": "Legacy Group",
						"actions": [
							{"id": "sa-legacy", "type": 10, "message": "legacy %user%"}
						]
					}
				]
			}
		]
	}`

	var gz bytes.Buffer
	gz.WriteString("NS4E")
	zw := gzip.NewWriter(&gz)
	_, err := zw.Write([]byte(legacyJSON))
	require.NoError(t, err)
	require.NoError(t, zw.Close())

	b64 := base64.StdEncoding.EncodeToString(gz.Bytes())
	require.True(t, strings.HasPrefix(b64, "TlM0"))

	decoded, err := DecodeString(b64)
	require.NoError(t, err)
	require.Len(t, decoded.Data.Actions, 1)
	require.Len(t, decoded.Data.Actions[0].SubActions, 1)
	require.Len(t, decoded.Data.Actions[0].SubActions[0].SubActions, 1)
	require.Equal(t, 10, decoded.Data.Actions[0].SubActions[0].SubActions[0].Type.Int)
	require.Equal(t, "legacy %user%", rawString(decoded.Data.Actions[0].SubActions[0].SubActions[0].Raw, "message"))

	roundTrip, err := EncodeNS4E(decoded)
	require.NoError(t, err)
	redecoded, err := DecodeString(roundTrip)
	require.NoError(t, err)
	require.Len(t, redecoded.Data.Actions, 1)
}

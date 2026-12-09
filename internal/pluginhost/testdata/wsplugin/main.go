package main

import (
	"encoding/json"
	"fmt"
	"sync"

	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

const testWSPluginUUID = "com.github.mrpoundsign.towncrier.test.wsplugin"

type recordedWSEvent struct {
	ConnID   string `json:"conn_id"`
	Kind     string `json:"kind"`
	Text     string `json:"text,omitempty"`
	Binary   []byte `json:"binary,omitempty"`
	IsBinary bool   `json:"is_binary,omitempty"`
	Error    string `json:"error,omitempty"`
}

type wsTestPlugin struct {
	pluginsdk.BasePlugin

	mu     sync.Mutex
	host   *pluginsdk.Host
	events []recordedWSEvent
}

func init() {
	pluginsdk.Register(&wsTestPlugin{})
}

func (p *wsTestPlugin) Manifest() *pluginv1.Manifest {
	return &pluginv1.Manifest{
		Uuid:                 testWSPluginUUID,
		Name:                 "Test WS Plugin",
		Version:              "1.0.0",
		Author:               "TownCrier",
		Description:          "Test WASM plugin exercising ws.v1 host-managed WebSockets.",
		ApiVersion:           &pluginv1.ProtocolVersion{Major: 1, Minor: 3, Patch: 0, MinHostMinor: 3},
		RequiredCapabilities: []string{"core.v1", "ws.v1", "kv.v1", "bot.actions.v1"},
		Permissions: &pluginv1.Permissions{
			KvStorage:    true,
			AllowedHosts: []string{"127.0.0.1:*", "localhost:*"},
		},
		Actions: []*pluginv1.ActionDescriptor{
			{Id: "connect", Name: "Connect", Category: "Test"},
			{Id: "send_text", Name: "Send Text", Category: "Test"},
			{Id: "send_bin", Name: "Send Binary", Category: "Test"},
			{Id: "close", Name: "Close", Category: "Test"},
		},
	}
}

func (p *wsTestPlugin) Init(h *pluginsdk.Host) error {
	p.mu.Lock()
	p.host = h
	p.mu.Unlock()
	return nil
}

func (p *wsTestPlugin) RunAction(req *pluginv1.RunActionRequest) (*pluginv1.RunActionResponse, error) {
	p.mu.Lock()
	h := p.host
	p.mu.Unlock()
	if h == nil {
		return nil, &pluginsdk.APIError{Code: pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY, Message: "host not ready"}
	}

	args := req.GetArgs()
	connID := pluginsdk.GetArgString(args, "conn_id", "main")
	switch req.GetActionId() {
	case "connect":
		rawURL := pluginsdk.GetArgString(args, "url", "")
		if err := h.WSConnect(connID, rawURL, map[string]string{"X-Plugin": "ws-test"}); err != nil {
			return &pluginv1.RunActionResponse{ContinueChain: false, Error: pluginsdk.ToProto(err)}, nil
		}
	case "send_text":
		text := pluginsdk.GetArgString(args, "text", "")
		if err := h.WSSendText(connID, text); err != nil {
			return &pluginv1.RunActionResponse{ContinueChain: false, Error: pluginsdk.ToProto(err)}, nil
		}
	case "send_bin":
		text := pluginsdk.GetArgString(args, "text", "")
		if err := h.WSSendBinary(connID, []byte(text)); err != nil {
			return &pluginv1.RunActionResponse{ContinueChain: false, Error: pluginsdk.ToProto(err)}, nil
		}
	case "close":
		if err := h.WSClose(connID, 1000, "client-close"); err != nil {
			return &pluginv1.RunActionResponse{ContinueChain: false, Error: pluginsdk.ToProto(err)}, nil
		}
	default:
		return &pluginv1.RunActionResponse{
			ContinueChain: false,
			Error:         pluginsdk.ToProto(fmt.Errorf("unknown action %q", req.GetActionId())),
		}, nil
	}
	return &pluginv1.RunActionResponse{ContinueChain: true, UpdatedArgs: args}, nil
}

func (p *wsTestPlugin) OnWSEvent(ev *pluginv1.WSEvent) error {
	if ev == nil {
		return nil
	}
	p.mu.Lock()
	h := p.host
	p.events = append(p.events, recordedWSEvent{
		ConnID:   ev.GetConnId(),
		Kind:     ev.GetKind().String(),
		Text:     ev.GetText(),
		Binary:   ev.GetBinary(),
		IsBinary: ev.GetIsBinary(),
		Error:    ev.GetError(),
	})
	raw, err := json.Marshal(p.events)
	p.mu.Unlock()
	if err != nil {
		return err
	}
	if h != nil {
		return h.KVSet("ws_events", raw)
	}
	return nil
}

func main() {
	_ = pluginsdk.Run()
}

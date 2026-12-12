package main

import (
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

const testLLMPluginUUID = "com.github.mrpoundsign.towncrier.test.llmplugin"

type llmTestPlugin struct {
	pluginsdk.BasePlugin

	mu   sync.Mutex
	host *pluginsdk.Host
}

func init() {
	pluginsdk.Register(&llmTestPlugin{})
}

func (p *llmTestPlugin) Manifest() *pluginv1.Manifest {
	return &pluginv1.Manifest{
		Uuid:                 testLLMPluginUUID,
		Name:                 "Test LLM Plugin",
		Version:              "1.0.0",
		Author:               "TownCrier",
		Description:          "Test WASM plugin exercising llm.chat.v1, one-shot timers, KV, and Shutdown.",
		ApiVersion:           &pluginv1.ProtocolVersion{Major: 1, Minor: 6, Patch: 0, MinHostMinor: 6},
		RequiredCapabilities: []string{"core.v1", "kv.v1", "bot.actions.v1", "llm.chat.v1"},
		Permissions: &pluginv1.Permissions{
			KvStorage:  true,
			RunActions: true,
			UseLlm:     true,
		},
		GlobalSettingsSchema: []*pluginv1.SettingField{
			{
				Key:   "secret_key",
				Label: "Secret Key",
				Type:  pluginv1.SettingFieldType_SETTING_FIELD_TYPE_PASSWORD,
			},
			{
				Key:   "note",
				Label: "Note",
				Type:  pluginv1.SettingFieldType_SETTING_FIELD_TYPE_TEXT,
			},
		},
		Actions: []*pluginv1.ActionDescriptor{
			{
				Id:   "ping_llm",
				Name: "Ping LLM",
			},
		},
	}
}

func (p *llmTestPlugin) Init(h *pluginsdk.Host) error {
	p.mu.Lock()
	p.host = h
	p.mu.Unlock()
	if h != nil {
		return h.SetTimer("oneshot", "", 250)
	}
	return nil
}

func (p *llmTestPlugin) snapshotHost() *pluginsdk.Host {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.host
}

func (p *llmTestPlugin) OnTimer(timerID, _ string) error {
	if timerID != "oneshot" {
		return nil
	}
	h := p.snapshotHost()
	if h == nil {
		return nil
	}
	_ = h.SetTimer("oneshot", "", 0)

	resp, err := h.LLMChat(&pluginv1.LLMChatRequest{
		Messages: []*pluginv1.LLMChatMessage{{Role: "user", Content: "timer ping"}},
		Priority: pluginv1.LLMPriority_LLM_PRIORITY_LOW,
	})
	if err != nil {
		return err
	}
	return h.KVSet("timer_ok", []byte(resp.GetContent()))
}

func (p *llmTestPlugin) RunAction(req *pluginv1.RunActionRequest) (*pluginv1.RunActionResponse, error) {
	if req == nil || req.GetActionId() != "ping_llm" {
		return &pluginv1.RunActionResponse{
			ContinueChain: false,
			Error: &pluginv1.APIError{
				Code:    pluginv1.ErrorCode_ERROR_CODE_NOT_FOUND,
				Message: "unknown action",
			},
		}, nil
	}
	h := p.snapshotHost()
	if h == nil {
		return &pluginv1.RunActionResponse{
			ContinueChain: false,
			Error: &pluginv1.APIError{
				Code:    pluginv1.ErrorCode_ERROR_CODE_HOST_NOT_READY,
				Message: "host not ready",
			},
		}, nil
	}

	prompt := pluginsdk.GetArgString(req.GetArgs(), "prompt", "hello llm")
	resp, err := h.LLMChat(&pluginv1.LLMChatRequest{
		Messages: []*pluginv1.LLMChatMessage{{Role: "user", Content: prompt}},
		Priority: pluginv1.LLMPriority_LLM_PRIORITY_LOW,
	})
	if err != nil {
		return &pluginv1.RunActionResponse{
			ContinueChain: false,
			Error: &pluginv1.APIError{
				Code:    pluginv1.ErrorCode_ERROR_CODE_INTERNAL,
				Message: fmt.Sprintf("llm failed: %v", err),
			},
		}, nil
	}

	out := pluginsdk.EnsureActionArgs(nil)
	pluginsdk.SetArgString(out, "reply", resp.GetContent())
	return &pluginv1.RunActionResponse{
		ContinueChain: true,
		UpdatedArgs:   out,
	}, nil
}

func (p *llmTestPlugin) Shutdown() error {
	h := p.snapshotHost()
	if h == nil {
		return nil
	}
	cnt := 0
	if raw, found, err := h.KVGet("shutdown_count"); err == nil && found {
		if parsed, pErr := strconv.Atoi(strings.TrimSpace(string(raw))); pErr == nil {
			cnt = parsed
		}
	}
	_ = h.KVSet("shutdown_count", []byte(strconv.Itoa(cnt+1)))
	_ = h.KVSet("shutdown_ok", []byte("saved"))

	gs := pluginsdk.SetSettingString(nil, "secret_key", "top-secret-shutdown-value")
	gs = pluginsdk.SetSettingString(gs, "note", "saved-on-shutdown")
	return h.SaveGlobalSettings(gs)
}

func main() {
	_ = pluginsdk.Run()
}

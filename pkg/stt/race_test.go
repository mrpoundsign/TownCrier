package stt

import (
	"sync"
	"testing"
	"time"
)

func TestSTTEngineCloseAndGPUCacheRace(t *testing.T) {
	SetGPUDeviceEnumerator(func() ([]GPUDevice, error) {
		return []GPUDevice{
			{GPUIndex: 0, VKIndex: 0, Name: "Mock GPU", Description: "Mock GPU", Type: "dgpu", MemoryTotalMB: 4096},
		}, nil
	})
	defer SetGPUDeviceEnumerator(nil)

	eng := &WhisperCppEngine{
		family:        ModelWhisperBase,
		computeDevice: ComputeDeviceCPU,
		idleTimeout:   20 * time.Millisecond,
	}
	eng.providerAtom.Store("cpu")

	var wg sync.WaitGroup
	wg.Add(4)
	for range 2 {
		go func() {
			defer wg.Done()
			for range 20 {
				_ = eng.Provider()
				_, _ = EnumerateGPUDevices()
				_, _ = RefreshGPUDevices()
			}
		}()
	}
	go func() {
		defer wg.Done()
		for range 15 {
			eng.mu.Lock()
			if !eng.closed.Load() {
				eng.resetIdleTimerLocked()
			}
			eng.mu.Unlock()
			time.Sleep(2 * time.Millisecond)
		}
	}()
	go func() {
		defer wg.Done()
		time.Sleep(10 * time.Millisecond)
		_ = eng.Close()
		_ = eng.Close()
	}()

	wg.Wait()
	if _, err := eng.Transcribe(make([]float32, 1600), DefaultSampleRate, []string{"en"}); err != ErrEngineClosed {
		t.Fatalf("expected ErrEngineClosed after Close, got %v", err)
	}
}

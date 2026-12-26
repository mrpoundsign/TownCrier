package audio

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/testguard"
)

func init() { testguard.Enable() }

func TestCaptureMonitorStopDoesNotHoldMutexDuringDeviceStop(t *testing.T) {
	m := NewCaptureMonitor(-35.0, 200*time.Millisecond)

	var hookRan atomic.Bool
	m.testStopHook = func() {
		hookRan.Store(true)
		// Simulate an in-flight WASAPI audio callback and UI state inspection
		// executing concurrently while device teardown is in progress.
		m.ProcessSamples([]float32{0.25, -0.25, 0.3, -0.3}, time.Now())
		m.SetOnLevelUpdate(func(float32, bool) {})
		if m.IsRunning() {
			t.Error("expected IsRunning() to be false during hardware teardown")
		}

		done := make(chan struct{})
		go func() {
			m.ProcessSamples([]float32{0.2, -0.2}, time.Now())
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("ProcessSamples deadlocked while Stop hardware teardown was running")
		}
	}

	if err := m.Start("mic-1"); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	m.ProcessSamples([]float32{0.4, -0.4}, time.Now())

	stopDone := make(chan struct{})
	go func() {
		m.Stop()
		close(stopDone)
	}()

	select {
	case <-stopDone:
	case <-time.After(time.Second):
		t.Fatal("Stop deadlocked")
	}

	if !hookRan.Load() {
		t.Fatal("expected testStopHook to run during Stop")
	}
	if m.IsRunning() {
		t.Error("expected IsRunning() to be false after Stop")
	}
	if m.IsActive() {
		t.Error("expected IsActive() to be false after Stop")
	}
}

func TestCaptureMonitorStartSwitchDoesNotHoldMutexDuringStop(t *testing.T) {
	m := NewCaptureMonitor(-35.0, 200*time.Millisecond)
	if err := m.Start("dev-a"); err != nil {
		t.Fatalf("initial Start failed: %v", err)
	}

	var hookRan atomic.Bool
	m.testStopHook = func() {
		hookRan.Store(true)
		done := make(chan struct{})
		go func() {
			m.ProcessSamples([]float32{0.3, -0.3}, time.Now())
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("ProcessSamples deadlocked during Start device-switch teardown")
		}
	}

	switchDone := make(chan error, 1)
	go func() {
		switchDone <- m.Start("dev-b")
	}()

	select {
	case err := <-switchDone:
		if err != nil {
			t.Fatalf("switch Start failed: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Start switch deadlocked")
	}

	if !hookRan.Load() {
		t.Fatal("expected testStopHook to run when switching capture device")
	}
	if got := m.DeviceID(); got != "dev-b" {
		t.Errorf("expected DeviceID() == %q, got %q", "dev-b", got)
	}
	m.Stop()
}

func TestCaptureMonitorConcurrentProcessSamplesAndStop(t *testing.T) {
	m := NewCaptureMonitor(-40.0, 50*time.Millisecond)
	m.SetOnActiveChange(func(bool) {})
	m.SetOnLevelUpdate(func(float32, bool) {})
	m.SetOnSamples(func([]float32) {})

	m.testStopHook = func() {
		time.Sleep(time.Millisecond)
	}

	stopWorkers := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			buf := []float32{0.1, -0.1, 0.2, -0.2}
			for {
				select {
				case <-stopWorkers:
					return
				default:
					m.ProcessSamples(buf, time.Now())
				}
			}
		})
	}

	for range 10 {
		if err := m.Start("mic-stress"); err != nil {
			close(stopWorkers)
			wg.Wait()
			t.Fatalf("Start failed: %v", err)
		}
		m.Stop()
	}

	close(stopWorkers)
	wg.Wait()
}

func TestCaptureMonitorMuteSuppressesGateAndSamples(t *testing.T) {
	m := NewCaptureMonitor(-35.0, 200*time.Millisecond)

	var activeEvents []bool
	var levelCalls atomic.Int32
	var sampleCalls atomic.Int32
	m.SetOnActiveChange(func(active bool) {
		activeEvents = append(activeEvents, active)
	})
	m.SetOnLevelUpdate(func(float32, bool) {
		levelCalls.Add(1)
	})
	m.SetOnSamples(func([]float32) {
		sampleCalls.Add(1)
	})

	t0 := time.Now()
	loud := []float32{0.4, -0.4, 0.4, -0.4}
	_, act := m.ProcessSamples(loud, t0)
	if !act || !m.IsActive() {
		t.Fatal("expected gate active before mute")
	}

	// Muting immediately resets active state and fires onActiveChange(false).
	m.SetMuted(true)
	if !m.IsMuted() || m.IsActive() {
		t.Fatal("expected monitor muted and inactive after SetMuted(true)")
	}
	if len(activeEvents) != 2 || activeEvents[0] != true || activeEvents[1] != false {
		t.Fatalf("expected activeEvents=[true, false], got %v", activeEvents)
	}

	prevLevels := levelCalls.Load()
	prevSamples := sampleCalls.Load()
	db, act := m.ProcessSamples(loud, t0.Add(50*time.Millisecond))
	if db != MinCaptureDBFS || act || m.IsActive() {
		t.Fatalf("expected muted ProcessSamples to return (%v, false), got (%v, %v)", MinCaptureDBFS, db, act)
	}
	if levelCalls.Load() != prevLevels {
		t.Fatal("expected muted ProcessSamples to suppress onLevelUpdate")
	}
	if sampleCalls.Load() == prevSamples {
		t.Fatal("expected muted ProcessSamples to still forward onSamples for keyword interaction")
	}

	// Unmuting restores normal processing.
	m.SetMuted(false)
	if m.IsMuted() {
		t.Fatal("expected IsMuted()=false after SetMuted(false)")
	}
	_, act = m.ProcessSamples(loud, t0.Add(100*time.Millisecond))
	if !act || !m.IsActive() {
		t.Fatal("expected gate active again after unmuting")
	}
	if sampleCalls.Load() == prevSamples {
		t.Fatal("expected onSamples to fire again after unmuting")
	}
}

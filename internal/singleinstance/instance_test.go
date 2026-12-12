package singleinstance

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAcquirePrimaryAndReacquireAfterClose(t *testing.T) {
	dir := t.TempDir()

	g1, err := Acquire(dir, false)
	if err != nil {
		t.Fatalf("Acquire primary error = %v", err)
	}
	if !g1.IsPrimary() {
		t.Fatal("expected first Acquire to be primary")
	}

	g2, err := Acquire(dir, true)
	if err != nil {
		t.Fatalf("Acquire secondary error = %v", err)
	}
	if g2.IsPrimary() {
		t.Fatal("expected second Acquire while lock held not to be primary")
	}
	if err := g2.Close(); err != nil {
		t.Fatalf("secondary Close error = %v", err)
	}

	if err := g1.Close(); err != nil {
		t.Fatalf("primary Close error = %v", err)
	}
	// Close must be idempotent.
	if err := g1.Close(); err != nil {
		t.Fatalf("second primary Close error = %v", err)
	}

	g3, err := Acquire(dir, false)
	if err != nil {
		t.Fatalf("Acquire after Close error = %v", err)
	}
	t.Cleanup(func() {
		_ = g3.Close()
	})
	if !g3.IsPrimary() {
		t.Fatal("expected Acquire after primary Close to become primary")
	}
}

func TestSecondaryWakesPrimaryWindow(t *testing.T) {
	dir := t.TempDir()

	primary, err := Acquire(dir, false)
	if err != nil {
		t.Fatalf("Acquire primary error = %v", err)
	}
	t.Cleanup(func() {
		_ = primary.Close()
	})

	showCh := make(chan struct{}, 2)
	primary.SetOnShow(func() {
		showCh <- struct{}{}
	})

	secondary, err := Acquire(dir, false)
	if err != nil {
		t.Fatalf("Acquire secondary error = %v", err)
	}
	if secondary.IsPrimary() {
		t.Fatal("expected secondary not to be primary")
	}
	if secondary.WakeupErr() != nil {
		t.Fatalf("expected nil secondary.WakeupErr(), got %v", secondary.WakeupErr())
	}

	select {
	case <-showCh:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for secondary launch to trigger SetOnShow")
	}
}

func TestSecondaryMinimizedDoesNotWakePrimary(t *testing.T) {
	dir := t.TempDir()

	primary, err := Acquire(dir, false)
	if err != nil {
		t.Fatalf("Acquire primary error = %v", err)
	}
	t.Cleanup(func() {
		_ = primary.Close()
	})

	var calls atomic.Int32
	primary.SetOnShow(func() {
		calls.Add(1)
	})

	secondary, err := Acquire(dir, true)
	if err != nil {
		t.Fatalf("Acquire minimized secondary error = %v", err)
	}
	if secondary.IsPrimary() {
		t.Fatal("expected minimized secondary not to be primary")
	}

	time.Sleep(80 * time.Millisecond)
	if got := calls.Load(); got != 0 {
		t.Fatalf("expected minimized secondary not to wake primary, got %d calls", got)
	}
}

func TestEarlyWakeupBufferedUntilSetOnShow(t *testing.T) {
	dir := t.TempDir()

	primary, err := Acquire(dir, false)
	if err != nil {
		t.Fatalf("Acquire primary error = %v", err)
	}
	t.Cleanup(func() {
		_ = primary.Close()
	})

	secondary, err := Acquire(dir, false)
	if err != nil {
		t.Fatalf("Acquire secondary error = %v", err)
	}
	if secondary.IsPrimary() {
		t.Fatal("expected secondary not to be primary")
	}
	if secondary.WakeupErr() != nil {
		t.Fatalf("expected nil secondary.WakeupErr(), got %v", secondary.WakeupErr())
	}

	var calls atomic.Int32
	primary.SetOnShow(func() {
		calls.Add(1)
	})
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected buffered wakeup to fire immediately on SetOnShow, got %d", got)
	}
}

func TestInvalidTokenRejected(t *testing.T) {
	dir := t.TempDir()

	primary, err := Acquire(dir, false)
	if err != nil {
		t.Fatalf("Acquire primary error = %v", err)
	}
	t.Cleanup(func() {
		_ = primary.Close()
	})

	var calls atomic.Int32
	primary.SetOnShow(func() {
		calls.Add(1)
	})

	raw, err := os.ReadFile(filepath.Join(dir, infoFileName))
	if err != nil {
		t.Fatalf("ReadFile(instance.json) error = %v", err)
	}
	var info endpointInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		t.Fatalf("Unmarshal(instance.json) error = %v", err)
	}

	conn, err := net.DialTimeout("tcp", info.Addr, time.Second)
	if err != nil {
		t.Fatalf("DialTimeout error = %v", err)
	}
	defer func() {
		_ = conn.Close()
	}()
	if _, err := fmt.Fprintf(conn, "wrong-token %s\n", cmdShow); err != nil {
		t.Fatalf("Fprintf error = %v", err)
	}
	resp, err := bufio.NewReader(io.LimitReader(conn, maxCmdBytes)).ReadString('\n')
	if err != nil {
		t.Fatalf("ReadString error = %v", err)
	}
	if strings.TrimSpace(resp) != "err" {
		t.Fatalf("expected invalid token response err, got %q", resp)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("expected rejected token not to trigger SetOnShow, got %d", got)
	}
}

func TestStaleInfoFileOverwrittenByNewPrimary(t *testing.T) {
	dir := t.TempDir()
	infoPath := filepath.Join(dir, infoFileName)
	if err := os.WriteFile(infoPath, []byte(`{"addr":"127.0.0.1:1","token":"stale","pid":999999}`), 0o600); err != nil {
		t.Fatalf("WriteFile stale info error = %v", err)
	}

	primary, err := Acquire(dir, false)
	if err != nil {
		t.Fatalf("Acquire with stale info error = %v", err)
	}
	t.Cleanup(func() {
		_ = primary.Close()
	})
	if !primary.IsPrimary() {
		t.Fatal("expected primary acquisition when lock file is unheld")
	}

	showCh := make(chan struct{}, 1)
	primary.SetOnShow(func() {
		showCh <- struct{}{}
	})

	secondary, err := Acquire(dir, false)
	if err != nil {
		t.Fatalf("Acquire secondary error = %v", err)
	}
	if secondary.IsPrimary() {
		t.Fatal("expected secondary not to be primary")
	}
	if secondary.WakeupErr() != nil {
		t.Fatalf("expected nil secondary.WakeupErr(), got %v", secondary.WakeupErr())
	}

	select {
	case <-showCh:
	case <-time.After(time.Second):
		t.Fatal("expected secondary launch to use freshly written endpoint info")
	}
}

func TestWakeupSetupFailureStillHoldsExclusiveLock(t *testing.T) {
	dir := t.TempDir()
	// Make instance.json a non-empty directory so atomic rename into place fails.
	infoBlocker := filepath.Join(dir, infoFileName)
	if err := os.MkdirAll(infoBlocker, 0o700); err != nil {
		t.Fatalf("MkdirAll blocker error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(infoBlocker, "keep"), []byte("1"), 0o600); err != nil {
		t.Fatalf("WriteFile blocker error = %v", err)
	}

	primary, err := Acquire(dir, false)
	if err != nil {
		t.Fatalf("expected Acquire to succeed with OS lock even when wakeup file fails, got %v", err)
	}
	t.Cleanup(func() {
		_ = primary.Close()
	})
	if !primary.IsPrimary() {
		t.Fatal("expected primary to hold lock despite wakeup setup failure")
	}
	if primary.WakeupErr() == nil {
		t.Fatal("expected WakeupErr() to report endpoint write failure")
	}

	secondary, err := Acquire(dir, false)
	if err != nil {
		t.Fatalf("Acquire secondary error = %v", err)
	}
	if secondary.IsPrimary() {
		t.Fatal("expected secondary not to become primary while primary holds OS lock")
	}
	if secondary.WakeupErr() == nil {
		t.Fatal("expected secondary.WakeupErr() to report wakeup signaling failure when endpoint is unavailable")
	}
}

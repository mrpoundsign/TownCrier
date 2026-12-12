package singleinstance

import (
	"bufio"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	lockFileName = "instance.lock"
	infoFileName = "instance.json"
	cmdShow      = "show"

	connTimeout        = 500 * time.Millisecond
	maxCmdBytes        = 256
	maxConcurrentConns = 16
	startupRetryCount  = 10
	startupRetryDelay  = 50 * time.Millisecond
)

type endpointInfo struct {
	Addr  string `json:"addr"`
	Token string `json:"token"`
	PID   int    `json:"pid"`
}

// Guard enforces a single running TownCrier instance per configuration directory
// and lets subsequent launches wake and focus the primary window.
type Guard struct {
	isPrimary bool
	lockFile  *os.File
	infoPath  string
	listener  net.Listener
	token     string
	wakeupErr error

	mu          sync.Mutex
	onShow      func()
	pendingShow bool

	wg        sync.WaitGroup
	closeOnce sync.Once
}

// Acquire attempts to take an exclusive OS lock in dir.
// If another instance already holds the lock and startMinimized is false, Acquire
// signals the running instance to show and focus its window before returning a
// non-primary Guard.
func Acquire(dir string, startMinimized bool) (*Guard, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("instance lock directory is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create instance directory: %w", err)
	}

	lockPath := filepath.Join(dir, lockFileName)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open instance lock: %w", err)
	}

	acquired, err := tryLockFile(f)
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("acquire instance lock: %w", err)
	}

	infoPath := filepath.Join(dir, infoFileName)
	if !acquired {
		_ = f.Close()
		var wakeupErr error
		if !startMinimized {
			wakeupErr = signalRunningInstance(infoPath)
		}
		return &Guard{isPrimary: false, wakeupErr: wakeupErr}, nil
	}

	g := &Guard{
		isPrimary: true,
		lockFile:  f,
	}
	ln, token, wakeupErr := setupWakeup(infoPath)
	if wakeupErr != nil {
		g.wakeupErr = wakeupErr
		return g, nil
	}

	g.infoPath = infoPath
	g.listener = ln
	g.token = token
	g.wg.Add(1)
	go g.serve()
	return g, nil
}

func setupWakeup(infoPath string) (net.Listener, string, error) {
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return nil, "", fmt.Errorf("generate instance token: %w", err)
	}
	token := hex.EncodeToString(tokenBytes)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", fmt.Errorf("listen single-instance wakeup socket: %w", err)
	}

	info := endpointInfo{
		Addr:  ln.Addr().String(),
		Token: token,
		PID:   os.Getpid(),
	}
	if err := writeEndpointInfo(infoPath, info); err != nil {
		_ = ln.Close()
		return nil, "", err
	}
	return ln, token, nil
}

// IsPrimary reports whether this process acquired the single-instance lock.
func (g *Guard) IsPrimary() bool {
	return g != nil && g.isPrimary
}

// WakeupErr reports any non-fatal error encountered while setting up the loopback wakeup endpoint
// (when IsPrimary) or signaling the active primary instance (when !IsPrimary).
// Even when non-nil, a primary Guard still holds the exclusive OS lock.
func (g *Guard) WakeupErr() error {
	if g == nil {
		return nil
	}
	return g.wakeupErr
}

// SetOnShow registers the callback invoked when another launch asks to reveal the window.
// Any wakeup received before SetOnShow was called is delivered immediately.
func (g *Guard) SetOnShow(fn func()) {
	if g == nil || !g.isPrimary {
		return
	}
	g.mu.Lock()
	g.onShow = fn
	deliverPending := fn != nil && g.pendingShow
	if deliverPending {
		g.pendingShow = false
	}
	g.mu.Unlock()

	if deliverPending {
		fn()
	}
}

// Close shuts down the wakeup listener and releases the OS lock.
func (g *Guard) Close() error {
	if g == nil || !g.isPrimary {
		return nil
	}
	var closeErr error
	g.closeOnce.Do(func() {
		if g.listener != nil {
			if err := g.listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				closeErr = err
			}
		}
		g.wg.Wait()
		if g.infoPath != "" {
			_ = os.Remove(g.infoPath)
		}
		if g.lockFile != nil {
			unlockFile(g.lockFile)
			if err := g.lockFile.Close(); err != nil && closeErr == nil {
				closeErr = err
			}
		}
	})
	return closeErr
}

func (g *Guard) serve() {
	defer g.wg.Done()
	sem := make(chan struct{}, maxConcurrentConns)
	for {
		conn, err := g.listener.Accept()
		if err != nil {
			return
		}
		select {
		case sem <- struct{}{}:
			g.wg.Add(1)
			go func(c net.Conn) {
				defer func() {
					<-sem
					g.wg.Done()
				}()
				g.handleConn(c)
			}(conn)
		default:
			_ = conn.Close()
		}
	}
}

func (g *Guard) handleConn(conn net.Conn) {
	defer func() {
		_ = conn.Close()
	}()
	_ = conn.SetDeadline(time.Now().Add(connTimeout))

	line, err := bufio.NewReader(io.LimitReader(conn, maxCmdBytes)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return
	}
	parts := strings.Fields(line)
	if len(parts) != 2 {
		_, _ = io.WriteString(conn, "err\n")
		return
	}
	if subtle.ConstantTimeCompare([]byte(parts[0]), []byte(g.token)) != 1 {
		_, _ = io.WriteString(conn, "err\n")
		return
	}
	if parts[1] != cmdShow {
		_, _ = io.WriteString(conn, "err\n")
		return
	}

	g.triggerShow()
	_, _ = io.WriteString(conn, "ok\n")
}

func (g *Guard) triggerShow() {
	g.mu.Lock()
	fn := g.onShow
	if fn == nil {
		g.pendingShow = true
		g.mu.Unlock()
		return
	}
	g.mu.Unlock()
	fn()
}

func writeEndpointInfo(path string, info endpointInfo) error {
	data, err := json.Marshal(info)
	if err != nil {
		return fmt.Errorf("marshal instance endpoint: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "instance-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp instance endpoint: %w", err)
	}
	tmpPath := tmp.Name()
	cleanupTmp := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanupTmp()
		return fmt.Errorf("write instance endpoint: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanupTmp()
		return fmt.Errorf("chmod instance endpoint: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close instance endpoint: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("commit instance endpoint: %w", err)
	}
	return nil
}

func signalRunningInstance(infoPath string) error {
	var lastErr error
	for attempt := range startupRetryCount {
		if attempt > 0 {
			time.Sleep(startupRetryDelay)
		}
		err := trySignalEndpoint(infoPath)
		if err == nil {
			return nil
		}
		lastErr = err
	}
	return lastErr
}

func trySignalEndpoint(infoPath string) error {
	raw, err := os.ReadFile(infoPath)
	if err != nil {
		return err
	}
	var info endpointInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return err
	}
	host, _, err := net.SplitHostPort(info.Addr)
	if err != nil || host != "127.0.0.1" {
		return errors.New("invalid instance loopback address")
	}
	if strings.TrimSpace(info.Token) == "" {
		return errors.New("missing instance token")
	}

	allowSetForeground(info.PID)

	conn, err := net.DialTimeout("tcp", info.Addr, connTimeout)
	if err != nil {
		return err
	}
	defer func() {
		_ = conn.Close()
	}()
	_ = conn.SetDeadline(time.Now().Add(connTimeout))

	if _, err := fmt.Fprintf(conn, "%s %s\n", info.Token, cmdShow); err != nil {
		return err
	}
	resp, err := bufio.NewReader(io.LimitReader(conn, maxCmdBytes)).ReadString('\n')
	if err != nil {
		return err
	}
	if strings.TrimSpace(resp) != "ok" {
		return errors.New("instance wakeup rejected")
	}
	return nil
}

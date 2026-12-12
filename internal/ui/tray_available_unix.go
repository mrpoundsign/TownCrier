//go:build linux || freebsd || openbsd || netbsd

package ui

import (
	"context"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	statusNotifierWatcherName = "org.kde.StatusNotifierWatcher"
	statusNotifierWatcherPath = "/StatusNotifierWatcher"
)

// IsSystemTrayAvailable reports whether a desktop StatusNotifierWatcher tray host is active and registered on the session D-Bus.
func IsSystemTrayAvailable() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	done := make(chan bool, 1)
	go func() {
		conn, err := dbus.ConnectSessionBus(dbus.WithContext(ctx))
		if err != nil {
			done <- false
			return
		}
		defer func() {
			_ = conn.Close()
		}()

		var hasOwner bool
		if err := conn.BusObject().CallWithContext(
			ctx,
			"org.freedesktop.DBus.NameHasOwner",
			0,
			statusNotifierWatcherName,
		).Store(&hasOwner); err != nil || !hasOwner {
			done <- false
			return
		}

		var prop dbus.Variant
		watcherObj := conn.Object(statusNotifierWatcherName, dbus.ObjectPath(statusNotifierWatcherPath))
		if err := watcherObj.CallWithContext(
			ctx,
			"org.freedesktop.DBus.Properties.Get",
			0,
			statusNotifierWatcherName,
			"IsStatusNotifierHostRegistered",
		).Store(&prop); err != nil {
			done <- false
			return
		}
		registered, ok := prop.Value().(bool)
		done <- ok && registered
	}()

	select {
	case available := <-done:
		return available
	case <-ctx.Done():
		return false
	}
}

package main

import (
	"fmt"
	"net"
	"os"
)

// sdNotify sends a state line ("READY=1", "STOPPING=1") to systemd when the
// daemon runs as a Type=notify service; outside systemd (no NOTIFY_SOCKET)
// it does nothing. An address starting with "@" is an abstract socket, which
// Go's net package maps itself.
func sdNotify(state string) error {
	addr := os.Getenv("NOTIFY_SOCKET")
	if addr == "" {
		return nil
	}
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: addr, Net: "unixgram"})
	if err != nil {
		return fmt.Errorf("notify systemd: %w", err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write([]byte(state)); err != nil {
		return fmt.Errorf("notify systemd: %w", err)
	}
	return nil
}

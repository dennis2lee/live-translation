package netroute

import (
	"context"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// portCache holds networksetup's answer for a minute: Preferences asks twice
// each time it opens, on the UI goroutine, and the ports change only when
// hardware does.
var portCache struct {
	sync.Mutex
	names map[string]string
	at    time.Time
}

// hardwarePortNames maps en0, en1 … to what System Settings calls them —
// "Wi-Fi", "Ethernet", "USB 10/100/1000 LAN" — from networksetup.
func hardwarePortNames() map[string]string {
	portCache.Lock()
	defer portCache.Unlock()
	if portCache.names != nil && time.Since(portCache.at) < time.Minute {
		return portCache.names
	}
	names := readHardwarePorts()
	if names != nil {
		portCache.names, portCache.at = names, time.Now()
	}
	return names
}

func readHardwarePorts() map[string]string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/networksetup", "-listallhardwareports").Output()
	if err != nil {
		return nil
	}
	return parseHardwarePorts(string(out))
}

// parseHardwarePorts reads networksetup's "Hardware Port: X" / "Device: Y"
// pairs.
func parseHardwarePorts(out string) map[string]string {
	names := map[string]string{}
	port := ""
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "Hardware Port:"):
			port = strings.TrimSpace(strings.TrimPrefix(line, "Hardware Port:"))
		case strings.HasPrefix(line, "Device:") && port != "":
			names[strings.TrimSpace(strings.TrimPrefix(line, "Device:"))] = port
			port = ""
		}
	}
	return names
}

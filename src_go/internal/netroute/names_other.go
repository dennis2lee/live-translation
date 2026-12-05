//go:build !darwin

package netroute

// hardwarePortNames is macOS only. Windows already names its adapters the way
// its own settings do ("Ethernet", "Wi-Fi").
func hardwarePortNames() map[string]string { return nil }

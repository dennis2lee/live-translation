package config

import (
	"encoding/json"
	"strings"
	"testing"
)

// The adapter survives the settings file, under its own key, and a file
// written before 1.17 — without the key — means the system's route.
func TestTheNetworkAdapterIsSaved(t *testing.T) {
	s := Default()
	if s.NetworkAdapter != "" {
		t.Errorf("default %q, want the system's route", s.NetworkAdapter)
	}
	s.NetworkAdapter = "이더넷 2"
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"network_adapter":"이더넷 2"`) {
		t.Errorf("not under network_adapter: %s", raw)
	}
	var back Settings
	if err := json.Unmarshal(raw, &back); err != nil || back.NetworkAdapter != "이더넷 2" {
		t.Errorf("read back %q (%v)", back.NetworkAdapter, err)
	}
}

package netroute

import "testing"

func TestParsingNetworksetupsPorts(t *testing.T) {
	out := `
Hardware Port: Ethernet
Device: en0
Ethernet Address: 00:11:22:33:44:55

Hardware Port: Wi-Fi
Device: en1
Ethernet Address: 66:77:88:99:aa:bb

Hardware Port: Thunderbolt Bridge
Device: bridge0
Ethernet Address: N/A
`
	got := parseHardwarePorts(out)
	if got["en0"] != "Ethernet" || got["en1"] != "Wi-Fi" || got["bridge0"] != "Thunderbolt Bridge" {
		t.Errorf("parsed %v", got)
	}
}

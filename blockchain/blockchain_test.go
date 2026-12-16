package blockchain

import "testing"

func TestDecodeOnlineCount(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		count uint32
		valid bool
	}{
		{"0x00000000", 0, true},
		{"0x14000000", 20, true},
		{"0x64000000", 100, true},
		{"0x00010000", 256, true},
		{"", 0, false},
		{"0x", 0, false},
		{"0x1400", 0, false},
		{"0x0000000000", 0, false},
		{"0xzz000000", 0, false},
	} {
		got, err := decodeOnlineCount(tc.raw)
		if (err == nil) != tc.valid || got != tc.count {
			t.Fatalf("raw=%q count=%d err=%v", tc.raw, got, err)
		}
	}
}

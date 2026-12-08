package helper

import "testing"

func TestVIPMatchesControl1IP(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		want bool
	}{
		{"equal", map[string]string{"VIP": "192.0.2.11", "CONTROL1IP": "192.0.2.11"}, true},
		{"different", map[string]string{"VIP": "192.0.2.10", "CONTROL1IP": "192.0.2.11"}, false},
		{"IPv4-mapped IPv6", map[string]string{"VIP": "::ffff:192.0.2.11", "CONTROL1IP": "192.0.2.11"}, true},
		{"equal IPv6", map[string]string{"VIP": "2001:db8::1", "CONTROL1IP": "2001:db8::1"}, true},
		{"missing VIP", map[string]string{"CONTROL1IP": "192.0.2.11"}, false},
		{"missing CONTROL1IP", map[string]string{"VIP": "192.0.2.11"}, false},
		{"both missing", map[string]string{}, false},
		{"invalid VIP", map[string]string{"VIP": "invalid", "CONTROL1IP": "192.0.2.11"}, false},
		{"prefix on CONTROL1IP", map[string]string{"VIP": "192.0.2.11", "CONTROL1IP": "192.0.2.11/24"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := VIPMatchesControl1IP(tc.env); got != tc.want {
				t.Fatalf("want %v, got %v", tc.want, got)
			}
		})
	}
}

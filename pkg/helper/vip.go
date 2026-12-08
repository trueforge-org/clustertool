package helper

import "net/netip"

// VIPMatchesControl1IP reports whether VIP and CONTROL1IP name the same address.
// In that case no floating VIP is configured and the Kubernetes API endpoint is
// CONTROL1IP itself. Missing or invalid values never match.
func VIPMatchesControl1IP(env map[string]string) bool {
	vip, err := netip.ParseAddr(env["VIP"])
	if err != nil {
		return false
	}
	control1, err := netip.ParseAddr(env["CONTROL1IP"])
	if err != nil {
		return false
	}
	return vip.Unmap() == control1.Unmap()
}

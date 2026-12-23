package initfiles

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"

	"github.com/rs/zerolog/log"
	"github.com/trueforge-org/clustertool/pkg/clusterconfig"
	"github.com/trueforge-org/clustertool/pkg/helper"
	"gopkg.in/yaml.v3"
)

// ReadClusterSettings reads stringData without exporting or validating network settings.
func ReadClusterSettings(file string) (map[string]string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("read cluster settings %s: %w", file, err)
	}
	var document struct {
		StringData map[string]interface{} `yaml:"stringData"`
	}
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, fmt.Errorf("parse cluster settings %s: %w", file, err)
	}
	if document.StringData == nil {
		return nil, fmt.Errorf("cluster settings %s requires stringData", file)
	}
	sourceEnv := make(map[string]string, len(document.StringData))
	for key, value := range document.StringData {
		text, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("cluster setting %s must be a string; quote numbers and booleans", key)
		}
		sourceEnv[key] = text
	}
	return sourceEnv, nil
}

var logSettingsLoaded = sync.OnceFunc(func() {
	log.Info().Msg("Cluster settings loaded successfully")
})

// LoadTalEnv loads the shared settings into the environment for ClusterTool.
func LoadTalEnv(noFail bool) error {
	sourceEnv, err := ReadClusterSettings(helper.ClusterSettingsFile)
	if err != nil {
		if noFail && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if repository, exists := sourceEnv["GIT_REPOSITORY"]; exists {
		sourceEnv["GIT_REPOSITORY"] = strings.TrimSpace(repository)
	}
	helper.TalEnv = sourceEnv
	if err := clusterEnvtoEnv(); err != nil {
		return err
	}
	logSettingsLoaded()
	return nil
}

func clusterEnvtoEnv() error {
	for key, value := range helper.TalEnv {
		if err := os.Setenv(key, value); err != nil {
			return fmt.Errorf("export environment variable %s: %w", key, err)
		}
	}
	return nil
}

func CheckEnvVariables() error {
	if err := LoadTalEnv(false); err != nil {
		return err
	}
	for _, key := range []string{"GATEWAY", "PODNET", "SVCNET"} {
		if helper.TalEnv[key] == "" {
			return fmt.Errorf("%s cannot be empty", key)
		}
	}
	for _, key := range []string{"DOMAIN_0", "DOMAIN_0_EMAIL", "DOMAIN_0_CLOUDFLARE_TOKEN", "GIT_REPOSITORY"} {
		if value, exists := helper.TalEnv[key]; exists && value == "" {
			return fmt.Errorf("%s cannot be empty", key)
		}
	}
	inv, err := clusterconfig.LoadInventory()
	if err != nil {
		return err
	}
	addresses := map[string]netip.Addr{}
	for _, key := range []string{"VIP", "GATEWAY", "ENVOY_INTERNAL_IP", "ENVOY_EXTERNAL_IP", "BLOCKY_IP", "HEADLAMP_IP"} {
		value, exists := helper.TalEnv[key]
		if !exists {
			continue
		}
		ip, err := netip.ParseAddr(value)
		if err != nil || ip.Zone() != "" {
			return fmt.Errorf("%s must be an IP address without a subnet prefix", key)
		}
		if ip.Is4In6() {
			return fmt.Errorf("%s cannot be an IPv4-mapped IPv6 address. Use %s instead", key, ip.Unmap())
		}
		addresses[key] = ip
	}
	metallbRange, hasMetalLBRange := helper.TalEnv["METALLB_RANGE"]
	var start, end netip.Addr
	if hasMetalLBRange {
		parts := strings.Split(metallbRange, "-")
		if len(parts) != 2 {
			return fmt.Errorf("METALLB_RANGE must be a start-end IP range")
		}
		var e1, e2 error
		start, e1 = netip.ParseAddr(strings.TrimSpace(parts[0]))
		end, e2 = netip.ParseAddr(strings.TrimSpace(parts[1]))
		if start.Is4In6() || end.Is4In6() {
			return fmt.Errorf("METALLB_RANGE cannot contain IPv4-mapped IPv6 addresses")
		}
		if e1 != nil || e2 != nil || start.Zone() != "" || end.Zone() != "" || start.BitLen() != end.BitLen() || start.Compare(end) > 0 {
			return fmt.Errorf("METALLB_RANGE must contain valid, ordered IP addresses of the same family")
		}
	}
	inRange := func(ip netip.Addr) bool {
		return hasMetalLBRange && ip.BitLen() == start.BitLen() && ip.Compare(start) >= 0 && ip.Compare(end) <= 0
	}
	for _, key := range []string{"VIP", "GATEWAY"} {
		if inRange(addresses[key]) {
			return fmt.Errorf("%s cannot be in METALLB_RANGE", key)
		}
	}
	for _, key := range []string{"ENVOY_INTERNAL_IP", "ENVOY_EXTERNAL_IP", "BLOCKY_IP", "HEADLAMP_IP"} {
		ip, exists := addresses[key]
		if !exists {
			continue
		}
		if hasMetalLBRange && !inRange(ip) {
			return fmt.Errorf("%s must be in METALLB_RANGE", key)
		}
		if ip == addresses["VIP"] || ip == addresses["GATEWAY"] {
			return fmt.Errorf("%s cannot overlap VIP or gateway", key)
		}
		for _, node := range inv.Nodes {
			if ip == netip.MustParseAddr(node.Address) {
				return fmt.Errorf("%s conflicts with node %s management address", key, node.Name)
			}
		}
	}
	for _, node := range inv.Nodes {
		ip := netip.MustParseAddr(node.Address)
		if ip == addresses["VIP"] || ip == addresses["GATEWAY"] {
			return fmt.Errorf("node %s management address overlaps VIP or gateway", node.Name)
		}
		if inRange(ip) {
			return fmt.Errorf("node %s management address conflicts with METALLB_RANGE", node.Name)
		}
	}
	var podNet netip.Prefix
	for _, key := range []string{"PODNET", "SVCNET"} {
		prefix, err := netip.ParsePrefix(helper.TalEnv[key])
		if err != nil {
			return fmt.Errorf("invalid %s: %w", key, err)
		}
		if prefix.Addr().Is4In6() {
			return fmt.Errorf("%s cannot use an IPv4-mapped IPv6 address", key)
		}
		if network := prefix.Masked(); prefix != network {
			return fmt.Errorf("%s must be a network address. Received %s, expected %s", key, prefix, network)
		}
		if key == "PODNET" {
			podNet = prefix
		} else if podNet.Overlaps(prefix) {
			return fmt.Errorf("PODNET (%s) overlaps SVCNET (%s)", podNet, prefix)
		}
		for _, name := range []string{"VIP", "GATEWAY", "ENVOY_INTERNAL_IP", "ENVOY_EXTERNAL_IP", "BLOCKY_IP", "HEADLAMP_IP"} {
			if ip, exists := addresses[name]; exists && prefix.Contains(ip) {
				return fmt.Errorf("%s cannot be in %s", name, key)
			}
		}
		for _, node := range inv.Nodes {
			if prefix.Contains(netip.MustParseAddr(node.Address)) {
				return fmt.Errorf("node %s management address conflicts with %s", node.Name, key)
			}
		}
		if hasMetalLBRange && (prefix.Contains(start) || prefix.Contains(end) || inRange(prefix.Addr())) {
			return fmt.Errorf("METALLB_RANGE overlaps %s", key)
		}
	}
	if _, hasVIP := helper.TalEnv["VIP"]; !hasVIP {
		node := inv.Bootstrap()
		log.Warn().Msgf("VIP is not configured; using control-plane %s at https://%s as the Kubernetes API endpoint", node.Name, net.JoinHostPort(node.Address, "6443"))
		if len(inv.Endpoints()) > 1 {
			log.Warn().Msgf("Multiple control-plane nodes are configured without a VIP; the Kubernetes API endpoint depends on %s and does not automatically fail over if that node is unavailable", node.Name)
		}
	}
	return nil
}

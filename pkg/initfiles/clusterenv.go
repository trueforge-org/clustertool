package initfiles

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"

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
	log.Info().Msg("Cluster settings loaded successfully")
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
	for _, key := range []string{"VIP", "GATEWAY", "PODNET", "SVCNET"} {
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
		addresses[key] = ip.Unmap()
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
		start, end = start.Unmap(), end.Unmap()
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
			if ip == netip.MustParseAddr(node.Address).Unmap() {
				return fmt.Errorf("%s conflicts with node %s management address", key, node.Name)
			}
		}
	}
	// A VIP equal to CONTROL1IP means no floating VIP: the API is reached directly on control-1.
	vipIsControl1 := helper.VIPMatchesControl1IP(helper.TalEnv)
	for _, node := range inv.Nodes {
		ip := netip.MustParseAddr(node.Address).Unmap()
		if ip == addresses["GATEWAY"] || (ip == addresses["VIP"] && !vipIsControl1) {
			return fmt.Errorf("node %s management address overlaps VIP or gateway", node.Name)
		}
		if inRange(ip) {
			return fmt.Errorf("node %s management address conflicts with METALLB_RANGE", node.Name)
		}
	}
	for _, key := range []string{"PODNET", "SVCNET"} {
		_, prefix, err := net.ParseCIDR(helper.TalEnv[key])
		if err != nil {
			return fmt.Errorf("invalid %s: %w", key, err)
		}
		for _, name := range []string{"VIP", "GATEWAY", "ENVOY_INTERNAL_IP", "ENVOY_EXTERNAL_IP", "BLOCKY_IP", "HEADLAMP_IP"} {
			if ip, exists := addresses[name]; exists && prefix.Contains(net.ParseIP(ip.String())) {
				return fmt.Errorf("%s cannot be in %s", name, key)
			}
		}
		for _, node := range inv.Nodes {
			if prefix.Contains(net.ParseIP(node.Address)) {
				return fmt.Errorf("node %s management address conflicts with %s", node.Name, key)
			}
		}
		if hasMetalLBRange && (prefix.Contains(net.ParseIP(start.String())) || prefix.Contains(net.ParseIP(end.String())) || inRange(netip.MustParseAddr(prefix.IP.String()).Unmap())) {
			return fmt.Errorf("METALLB_RANGE overlaps %s", key)
		}
	}
	if vipIsControl1 {
		log.Warn().Msgf("VIP (%s) equals CONTROL1IP: no floating VIP is being configured. All Kubernetes API connections will instead go directly to CONTROL1IP. Layer2VIPConfig patch documents that reference ${VIP} are left out when rendering Talos configs; other patch documents, including Layer2VIPConfig documents with a fixed address, are kept.", helper.TalEnv["VIP"])
		controlPlanes := 0
		for _, node := range inv.Nodes {
			if node.Role == "control-plane" {
				controlPlanes++
			}
		}
		if controlPlanes > 1 {
			log.Warn().Msg("The Kubernetes API endpoint is not highly available: it depends on CONTROL1IP staying up. Set VIP to a separate address to get a floating VIP.")
		}
	}
	return nil
}

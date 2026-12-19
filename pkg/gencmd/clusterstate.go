package gencmd

import (
	"fmt"
	"strings"

	"github.com/rs/zerolog/log"
	"github.com/trueforge-org/clustertool/pkg/clusterconfig"
	"github.com/trueforge-org/clustertool/pkg/helper"
)

// ExistingControlPlane proves authenticated etcd access before choosing a join
// path. Failure is not evidence that bootstrapping a new cluster is safe.
func ExistingControlPlane(inv *clusterconfig.Inventory) (string, error) {
	for _, n := range inv.Nodes {
		if n.Role != "control-plane" {
			continue
		}
		cmd := nodeCommand("etcd", n, "members", "-e", n.Address)
		stop := helper.StartProgress("Checking etcd membership on " + n.Address)
		out, stderr, err := runCommand(cmd.Args, true)
		stop()
		if err == nil {
			if strings.TrimSpace(stderr) != "" {
				log.Warn().Str("node", n.Name).Msg(strings.TrimSpace(stderr))
			}
			if _, err := parseEtcdMembers(out, true); err == nil {
				return n.Address, nil
			}
		}
	}
	return "", fmt.Errorf("no control-plane node has authenticated etcd access")
}

func NeedsBootstrap(inv *clusterconfig.Inventory) (bool, error) {
	if _, err := ExistingControlPlane(inv); err == nil {
		return false, nil
	}
	for _, n := range inv.Nodes {
		if n.Role != "control-plane" {
			continue
		}
		stage, err := checkStatus(n.Address)
		if err != nil {
			return false, fmt.Errorf("cannot establish cluster state at %s: %w", n.Name, err)
		}
		if stage != "maintenance" {
			return false, fmt.Errorf("node %s is %s but etcd is unreachable; inspect the existing installation before retrying bootstrap", n.Name, stage)
		}
	}
	return true, nil
}

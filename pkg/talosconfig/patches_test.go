package talosconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trueforge-org/clustertool/embed"
	"github.com/trueforge-org/clustertool/pkg/helper"
)

func TestExamplesAreInactive(t *testing.T) {
	fixture(t)
	helper.TalEnv["DOCKERHUB_USER"] = "only-one-variable"
	if err := os.WriteFile(filepath.Join(helper.TalosPath, "example-patches", "invalid.yaml"), []byte("invalid: ["), 0600); err != nil {
		t.Fatal(err)
	}
	env := make(map[string]string, len(helper.TalEnv)+1)
	for key, value := range helper.TalEnv {
		env[key] = value
	}
	env["TALOS_VERSION"] = "v1.14.0"
	dirs := []string{"all", "control-plane", filepath.Join("nodes", "control-1")}
	if _, err := renderPatchDirs(t.TempDir(), dirs, env); err != nil {
		t.Fatalf("inactive example or credentials affected generation: %v", err)
	}
	auth, err := os.ReadFile(filepath.Join(helper.TalosPath, "example-patches", "44-registry-auth.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(helper.TalosPath, "patches", "all", "44-registry-auth.yaml"), auth, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := renderPatchDirs(t.TempDir(), dirs, env); err == nil || !strings.Contains(err.Error(), "DOCKERHUB_PASSWORD") {
		t.Fatalf("active patch did not validate missing variable: %v", err)
	}
}

func TestMissingVIPInActivePatches(t *testing.T) {
	for _, relative := range []string{"all/10-cluster.yaml", "control-plane/10-kubernetes.yaml", "control-plane/40-vip.yaml", "nodes/custom/40-vip.yaml"} {
		t.Run(relative, func(t *testing.T) {
			oldPath := helper.TalosPath
			helper.TalosPath = t.TempDir()
			t.Cleanup(func() { helper.TalosPath = oldPath })
			template := relative
			if strings.HasPrefix(relative, "nodes/") {
				template = "control-plane/40-vip.yaml"
			}
			data, err := embed.GenericFiles.ReadFile("generic/base/talos/patches/" + template)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(helper.TalosPath, "patches", relative)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			env := map[string]string{"PODNET": "172.16.0.0/16", "SVCNET": "172.17.0.0/16"}
			_, err = renderPatchDirs(t.TempDir(), []string{filepath.Dir(relative)}, env)
			if err == nil || !strings.Contains(err.Error(), "unresolved variable VIP") || !strings.Contains(err.Error(), path) {
				t.Fatalf("expected unresolved VIP with patch path, got %v", err)
			}
			for _, instruction := range []string{
				"Define VIP under stringData in " + filepath.ToSlash(helper.ClusterSettingsFile),
				"control-plane/40-vip.yaml: remove the Layer2VIPConfig document; delete the file only if it contains nothing else",
				"all/10-cluster.yaml: remove only the '- ${VIP}' entry under machine.certSANs; keep the rest of the file",
				"control-plane/10-kubernetes.yaml: remove only the '- ${VIP}' entry under certExtraSANs; keep the rest of the file",
				"Custom active patches: update settings that reference ${VIP}",
				"Run clustertool genconfig again",
			} {
				if !strings.Contains(err.Error(), instruction) {
					t.Fatalf("missing instruction %q in %v", instruction, err)
				}
			}
		})
	}
}

func TestPatchVariableGuidance(t *testing.T) {
	oldPath := helper.TalosPath
	helper.TalosPath = t.TempDir()
	t.Cleanup(func() { helper.TalosPath = oldPath })
	path := filepath.Join(helper.TalosPath, "patches", "all", "custom.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, content           string
		wantError, wantGuidance bool
	}{
		{name: "missing variable", content: "value: ${CUSTOM}\n", wantError: true, wantGuidance: true},
		{name: "invalid YAML", content: "value: [\n", wantError: true},
		{name: "comment only", content: "# ${VIP}\nvalue: present\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := renderPatchDirs(t.TempDir(), []string{"all"}, nil)
			if (err != nil) != tc.wantError {
				t.Fatalf("unexpected rendering result: %v", err)
			}
			if err == nil {
				return
			}
			message := err.Error()
			if !strings.Contains(message, path) || strings.Contains(message, "To run without a VIP") {
				t.Fatalf("incorrect file or unrelated VIP instructions: %s", message)
			}
			if got := strings.Contains(message, "Define CUSTOM under stringData in "+filepath.ToSlash(helper.ClusterSettingsFile)); got != tc.wantGuidance {
				t.Fatalf("want variable guidance %v, got %s", tc.wantGuidance, message)
			}
			if tc.wantGuidance && !strings.Contains(message, "or update the referenced setting if you no longer need it") {
				t.Fatalf("missing alternative to defining the variable: %s", message)
			}
		})
	}
}

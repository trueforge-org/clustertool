package talosconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trueforge-org/clustertool/pkg/helper"
)

func TestFilterVIPDocuments(t *testing.T) {
	raw := []byte("apiVersion: v1alpha1\nkind: Layer2VIPConfig\nname: ${VIP}\nlink: mgmt\n---\napiVersion: v1alpha1\nkind: Layer2VIPConfig\nname: 192.0.2.250\nlink: mgmt\n---\nkind: HostnameConfig\nhostname: ${HOSTNAME}\n")
	kept, dropped, err := filterVIPDocuments(raw)
	if err != nil {
		t.Fatal(err)
	}
	if dropped != 1 {
		t.Fatalf("want 1 dropped document, got %d", dropped)
	}
	text := string(kept)
	if strings.Contains(text, "${VIP}") {
		t.Fatalf("VIP document was kept:\n%s", text)
	}
	if !strings.Contains(text, "192.0.2.250") || !strings.Contains(text, "HostnameConfig") {
		t.Fatalf("unrelated documents were dropped:\n%s", text)
	}
	// A non-VIP kind that mentions ${VIP} is not touched.
	other := []byte("kind: KubeAPIServerConfig\ncertSANs:\n  - ${VIP}\n")
	kept, dropped, err = filterVIPDocuments(other)
	if err != nil || dropped != 0 || string(kept) != string(other) {
		t.Fatalf("non-Layer2VIPConfig document changed: dropped=%d err=%v\n%s", dropped, err, kept)
	}
}

func TestRenderPatchDirsVIPEqualsControl1IP(t *testing.T) {
	fixture(t)
	vipFile := filepath.Join(helper.TalosPath, "patches", "control-plane", "40-vip.yaml")
	if err := os.MkdirAll(filepath.Dir(vipFile), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vipFile, []byte("apiVersion: v1alpha1\nkind: Layer2VIPConfig\nname: ${VIP}\nlink: mgmt\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dirs := []string{"control-plane"}
	render := func(vip string) []string {
		env := map[string]string{"VIP": vip, "CONTROL1IP": "192.0.2.11"}
		for key, value := range helper.TalEnv {
			if _, set := env[key]; !set {
				env[key] = value
			}
		}
		files, err := renderPatchDirs(t.TempDir(), dirs, env)
		if err != nil {
			t.Fatal(err)
		}
		return files
	}
	contains := func(files []string) bool {
		for _, file := range files {
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), "Layer2VIPConfig") {
				return true
			}
		}
		return false
	}
	if !contains(render("192.0.2.10")) {
		t.Fatal("separate VIP must still render the VIP document")
	}
	if contains(render("192.0.2.11")) {
		t.Fatal("VIP equal to CONTROL1IP must leave out the VIP document")
	}
}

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

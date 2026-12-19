package talosconfig

import (
	"bytes"
	"encoding/base64"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/trueforge-org/clustertool/embed"
	"github.com/trueforge-org/clustertool/pkg/clusterconfig"
	"github.com/trueforge-org/clustertool/pkg/helper"
	"gopkg.in/yaml.v3"
)

func fixture(t *testing.T) {
	t.Helper()
	oldPath, oldGenerated, oldEnv := helper.TalosPath, helper.TalosGenerated, helper.TalEnv
	helper.TalosPath = filepath.Join(t.TempDir(), "talos")
	helper.TalosGenerated = filepath.Join(helper.TalosPath, "generated")
	helper.TalEnv = map[string]string{"CONTROL1IP": "192.168.20.210", "VIP": "192.168.20.200", "GATEWAY": "192.168.20.1", "PODNET": "172.16.0.0/16", "SVCNET": "172.17.0.0/16"}
	t.Cleanup(func() {
		helper.TalosPath = oldPath
		helper.TalosGenerated = oldGenerated
		helper.TalEnv = oldEnv
	})
	sub, err := fs.Sub(embed.GenericFiles, "generic/base/talos")
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.WalkDir(sub, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		dest := filepath.Join(helper.TalosPath, path)
		if d.IsDir() {
			return os.MkdirAll(dest, 0700)
		}
		data, err := fs.ReadFile(sub, path)
		if err != nil {
			return err
		}
		return os.WriteFile(dest, data, 0600)
	}); err != nil {
		t.Fatal(err)
	}

}

func TestExistingSecretsAndIdentityGuard(t *testing.T) {
	fixture(t)
	for _, path := range []string{TalosconfigPath()} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("existing identity"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := EnsureSecrets(); err == nil {
			t.Fatal("generated a new identity for a legacy cluster")
		}
		if _, err := os.Stat(SecretsPath()); !os.IsNotExist(err) {
			t.Fatal("created new secrets")
		}
		os.Remove(path)
	}
	// Without an inventory, new secrets must never fall back to talosctl's defaults.
	if err := os.Remove(filepath.Join(helper.TalosPath, "clustertool.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := EnsureSecrets(); err == nil || !strings.Contains(err.Error(), "clustertool.yaml") {
		t.Fatalf("expected a missing inventory error, got %v", err)
	}
	if _, err := os.Stat(SecretsPath()); !os.IsNotExist(err) {
		t.Fatal("created secrets without an inventory")
	}

	original := []byte("opaque encrypted secrets must remain unchanged")
	os.WriteFile(SecretsPath(), original, 0600)
	if err := EnsureSecrets(); err != nil {
		t.Fatal(err)
	}
	actual, _ := os.ReadFile(SecretsPath())
	if !bytes.Equal(original, actual) {
		t.Fatal("existing identity overwritten")
	}
}

func TestNativeGenerationIntegration(t *testing.T) {
	if os.Getenv("TALOSCTL_INTEGRATION") != "1" {
		t.Skip("set TALOSCTL_INTEGRATION=1 with the bundled talosctl on PATH")
	}
	fixture(t)
	configPath := filepath.Join(helper.TalosPath, "clustertool.yaml")
	source, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	source = bytes.Replace(source, []byte("clusterName: main"), []byte("clusterName: homelab"), 1)
	if err := os.WriteFile(configPath, source, 0600); err != nil {
		t.Fatal(err)
	}
	// A stale settings value must not override the name in clustertool.yaml.
	helper.TalEnv["CLUSTERNAME"] = "stale-name"
	if err := EnsureSecrets(); err != nil {
		t.Fatal(err)
	}
	secrets, _ := os.ReadFile(SecretsPath())
	if err := Generate(); err != nil {
		t.Fatal(err)
	}
	config, _ := os.ReadFile(NodeConfigPath(clusterconfig.Node{Name: "control-1"}))
	tc, _ := os.ReadFile(TalosconfigPath())
	docs := readDocuments(t, config)
	legacy := docs["/"]
	at := func(v any, keys ...string) any {
		for _, key := range keys {
			m, ok := v.(map[string]any)
			if !ok {
				return nil
			}
			v = m[key]
		}
		return v
	}
	require := func(got, want any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %#v, want %#v", got, want)
		}
	}
	require(at(docs["KubeClusterConfig/"], "clusterName"), "homelab")
	require(at(docs["KubeClusterConfig/"], "endpoint"), "https://192.168.20.200:6443")
	var clientConfig struct {
		Context  string         `yaml:"context"`
		Contexts map[string]any `yaml:"contexts"`
	}
	if err := yaml.Unmarshal(tc, &clientConfig); err != nil {
		t.Fatal(err)
	}
	require(clientConfig.Context, "homelab")
	if _, ok := clientConfig.Contexts["homelab"]; !ok || len(clientConfig.Contexts) != 1 {
		t.Fatal("talosconfig does not contain only the configured cluster context")
	}
	require(at(docs["KubeletConfig/"], "config", "imageGCHighThresholdPercent"), 50)
	require(at(docs["KubeletConfig/"], "config", "imageGCLowThresholdPercent"), 30)
	require(at(docs["KubeletConfig/"], "config", "imageMinimumGCAge"), "30m")
	require(at(legacy, "machine", "certSANs"), []any{"127.0.0.1", "192.168.20.200"})
	require(at(docs["KubeletConfig/"], "config", "maxPods"), 250)
	require(at(docs["KubeletConfig/"], "config", "shutdownGracePeriod"), "0s")
	require(at(docs["KubeletConfig/"], "config", "shutdownGracePeriodCriticalPods"), "0s")
	require(at(docs["KubeletConfig/"], "config", "shutdownGracePeriodByPodPriority"), []any{
		map[string]any{"priority": 0, "shutdownGracePeriodSeconds": 210},
		map[string]any{"priority": 1000000000, "shutdownGracePeriodSeconds": 60},
		map[string]any{"priority": 2000000000, "shutdownGracePeriodSeconds": 30},
		map[string]any{"priority": 2000001000, "shutdownGracePeriodSeconds": 30},
	})
	require(at(docs["KubeletConfig/"], "config", "serverTLSBootstrap"), true)
	require(at(docs["KubeletConfig/"], "extraArgs", "rotate-server-certificates"), nil)
	require(at(docs["TimeSyncConfig/"], "ntp", "servers"), []any{"time.cloudflare.com"})
	require(at(docs["ResolverConfig/"], "nameservers"), []any{map[string]any{"address": "1.1.1.1"}, map[string]any{"address": "8.8.8.8"}})
	if at(docs["KubeNodeConfig/"], "taints", "node-role.kubernetes.io/control-plane") != nil {
		t.Fatal("control-plane scheduling is disabled")
	}
	require(at(legacy, "machine", "kubelet"), nil)
	for _, name := range []string{"longhorn", "openebs"} {
		require(at(docs["UserVolumeConfig/"+name], "volumeType"), "directory")
	}
	if at(legacy, "cluster", "etcd") != nil {
		t.Fatal("legacy cluster.etcd remains")
	}
	require(at(docs["EtcdMemberConfig/"], "extraArgs", "listen-metrics-urls"), "http://0.0.0.0:2381")
	var bundle map[string]any
	if err := yaml.Unmarshal(secrets, &bundle); err != nil {
		t.Fatal(err)
	}
	for field, secret := range map[string]string{"cert": "crt", "key": "key"} {
		pem, _ := at(docs["EtcdCAConfig/"], "issuingCA", field).(string)
		if pem == "" || base64.StdEncoding.EncodeToString([]byte(pem)) != at(bundle, "certs", "etcd", secret) {
			t.Fatalf("EtcdCAConfig does not use the original CA %s", field)
		}
	}
	require(at(docs["HostnameConfig/"], "hostname"), "k8s-control-1")
	for _, key := range []string{"enabled", "forwardKubeDNSToHost", "resolveMemberNames"} {
		require(at(docs["ResolverConfig/"], "hostDNS", key), true)
	}
	for _, name := range []string{"nvme_tcp", "vfio_pci", "uio_pci_generic"} {
		if docs["KernelModuleConfig/"+name] == nil {
			t.Fatal("missing module " + name)
		}
	}
	for _, name := range []string{"cgr.dev", "docker.io", "factory.talos.dev", "gcr.io", "ghcr.io", "k8s.gcr.io", "mcr.microsoft.com", "public.ecr.aws", "quay.io", "registry-1.docker.io", "registry.k8s.io", "tccr.io", "oci.trueforge.org"} {
		if docs["RegistryMirrorConfig/"+name] == nil {
			t.Fatal("missing mirror " + name)
		}
	}
	require(at(docs["KubeProxyConfig/"], "enabled"), false)
	if docs["KubeFlannelCNIConfig/"] != nil {
		t.Fatal("conflicting generated document remains")
	}
	if !bytes.Contains(tc, []byte("192.168.20.210")) {
		t.Fatal("management endpoint not configured")
	}
	if !strings.Contains(at(docs["UnattendedInstallConfig/"], "installer", "image").(string), "/88d1f7a5c4f1d3aba7df787c448c1d3d008ed29cfb34af53fa0df4336a56040b:") {
		t.Fatal("wrong schematic")
	}
	if err := EnsureSecrets(); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(SecretsPath())
	if !bytes.Equal(secrets, after) {
		t.Fatal("PKI changed")
	}
	// A valid document with invalid Talos semantics must not publish either file.
	bad := filepath.Join(helper.TalosPath, "patches", "nodes", "control-1", "99-invalid.yaml")
	os.WriteFile(bad, []byte("apiVersion: v1alpha1\nkind: UnattendedInstallConfig\nprovisioning:\n  diskSelector:\n    match: nonexistent.field > 0\n"), 0600)
	if err := Generate(); err == nil {
		t.Fatal("invalid Talos document accepted")
	}
	after, _ = os.ReadFile(NodeConfigPath(clusterconfig.Node{Name: "control-1"}))
	if !bytes.Equal(config, after) {
		t.Fatal("failed generation replaced valid machine config")
	}
	after, _ = os.ReadFile(TalosconfigPath())
	if !bytes.Equal(tc, after) {
		t.Fatal("failed generation replaced valid client config")
	}
	os.Remove(bad)
	helper.TalEnv["DOCKERHUB_USER"] = "test-user"
	helper.TalEnv["DOCKERHUB_PASSWORD"] = "a:\"b#c\\d"
	// Credentials alone must never activate an example.
	if err := Generate(); err != nil {
		t.Fatal(err)
	}
	withoutAuth, _ := os.ReadFile(NodeConfigPath(clusterconfig.Node{Name: "control-1"}))
	if bytes.Contains(withoutAuth, []byte("kind: RegistryAuthConfig")) {
		t.Fatal("example activated automatically")
	}
	auth, err := os.ReadFile(filepath.Join(helper.TalosPath, "example-patches", "44-registry-auth.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(helper.TalosPath, "patches", "nodes", "control-1", "44-registry-auth.yaml"), auth, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Generate(); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(NodeConfigPath(clusterconfig.Node{Name: "control-1"}))
	docs = readDocuments(t, data)
	for _, name := range []string{"docker.io", "registry-1.docker.io"} {
		require(at(docs["RegistryAuthConfig/"+name], "password"), helper.TalEnv["DOCKERHUB_PASSWORD"])
	}
}

func readDocuments(t *testing.T, data []byte) map[string]map[string]any {
	t.Helper()
	docs := map[string]map[string]any{}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var doc map[string]any
		err := dec.Decode(&doc)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		kind, _ := doc["kind"].(string)
		name, _ := doc["name"].(string)
		docs[kind+"/"+name] = doc
	}
	return docs
}

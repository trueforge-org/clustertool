package talosconfig

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/rs/zerolog/log"
	"github.com/trueforge-org/clustertool/embed"
	"github.com/trueforge-org/clustertool/pkg/clusterconfig"
	"github.com/trueforge-org/clustertool/pkg/helper"
	"gopkg.in/yaml.v3"
)

const (
	SecretsFilename     = "secrets.sops.yaml"
	TalosconfigFilename = "talosconfig"
)

func SecretsPath() string {
	return filepath.Join(helper.TalosPath, SecretsFilename)
}

func TalosconfigPath() string {
	return filepath.Join(helper.TalosGenerated, TalosconfigFilename)
}

// EnsureSecrets creates the Talos cluster identity once. Existing secrets are
// never replaced by init or genconfig.
func EnsureSecrets() error {
	secretPath := SecretsPath()
	if _, err := os.Stat(secretPath); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("check Talos secrets: %w", err)
	}

	if err := checkExistingIdentity(); err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(secretPath), 0o700); err != nil {
		return fmt.Errorf("create Talos directory: %w", err)
	}

	dir, err := os.MkdirTemp(helper.TalosPath, ".secrets-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	temporary := filepath.Join(dir, "secrets.yaml")
	if err := runTalosctl("gen", "secrets", "--output-file", temporary); err != nil {
		return err
	}
	data, err := os.ReadFile(temporary)
	if err != nil {
		return err
	}
	// Exclusive creation protects a concurrent init's existing identity too.
	file, err := os.OpenFile(secretPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

// Generate validates every configured node before publishing the output.
func Generate() error {
	inv, err := clusterconfig.LoadInventory()
	if err != nil {
		return err
	}
	return generateInventory(inv)
}

func renderPatchDirs(workDir string, dirs []string, env map[string]string) ([]string, error) {
	var sourceFiles []string
	for _, relative := range dirs {
		dir := filepath.Join(helper.TalosPath, "patches", relative)
		if info, err := os.Lstat(dir); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("symlink patch directory is not supported: %s", dir)
		}
		entries, err := os.ReadDir(dir)
		if os.IsNotExist(err) && (relative == "worker" || relative == "control-plane") {
			continue
		}
		if os.IsNotExist(err) && strings.HasPrefix(relative, "nodes") {
			return nil, fmt.Errorf("node patch directory %s is required", dir)
		}
		if err != nil {
			return nil, fmt.Errorf("read Talos document directory %s: %w", dir, err)
		}
		for _, entry := range entries {
			if !entry.IsDir() && (strings.HasSuffix(entry.Name(), ".yaml") || strings.HasSuffix(entry.Name(), ".yml")) {
				if entry.Type()&os.ModeSymlink != 0 {
					return nil, fmt.Errorf("symlink patch is not supported: %s", filepath.Join(dir, entry.Name()))
				}
				sourceFiles = append(sourceFiles, filepath.Join(dir, entry.Name()))
			}
		}
	}

	// With VIP equal to CONTROL1IP no floating VIP is configured, so documents that
	// would create the VIP interface are left out.
	skipVIP := helper.VIPMatchesControl1IP(env)
	rendered := make([]string, 0, len(sourceFiles))
	for _, source := range sourceFiles {
		raw, err := os.ReadFile(source)
		if err != nil {
			return nil, err
		}
		if skipVIP {
			kept, dropped, err := filterVIPDocuments(raw)
			if err != nil {
				return nil, fmt.Errorf("read Talos document %s: %w", source, err)
			}
			if dropped > 0 {
				log.Warn().Msgf("Leaving out %d Layer2VIPConfig document(s) referencing ${VIP} from %s because VIP equals CONTROL1IP; all connections go to CONTROL1IP instead", dropped, source)
			}
			if len(bytes.TrimSpace(kept)) == 0 {
				continue
			}
			raw = kept
		}
		index := len(rendered)
		content, err := helper.RenderYAML(raw, env)
		if err != nil {
			return nil, fmt.Errorf("render Talos document %s: %w", source, err)
		}
		target := filepath.Join(workDir, fmt.Sprintf("patch-%03d.yaml", index))
		if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
			return nil, fmt.Errorf("write rendered Talos document: %w", err)
		}
		rendered = append(rendered, target)
	}

	return rendered, nil
}

var vipReference = regexp.MustCompile(`\$\{VIP\}`)

// filterVIPDocuments drops Layer2VIPConfig documents that reference ${VIP}.
// Other documents, including Layer2VIPConfig with a fixed address, are kept.
func filterVIPDocuments(raw []byte) ([]byte, int, error) {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	dropped := 0
	for {
		var doc yaml.Node
		if err := dec.Decode(&doc); err == io.EOF {
			break
		} else if err != nil {
			return nil, 0, err
		}
		if isVIPDocument(&doc) {
			dropped++
			continue
		}
		if err := enc.Encode(&doc); err != nil {
			return nil, 0, err
		}
	}
	if err := enc.Close(); err != nil {
		return nil, 0, err
	}
	if dropped == 0 {
		return raw, 0, nil
	}
	return out.Bytes(), dropped, nil
}

func isVIPDocument(doc *yaml.Node) bool {
	root := doc
	if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
		root = root.Content[0]
	}
	if root.Kind != yaml.MappingNode {
		return false
	}
	isLayer2 := false
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "kind" && root.Content[i+1].Value == "Layer2VIPConfig" {
			isLayer2 = true
		}
	}
	return isLayer2 && referencesVIP(root)
}

func referencesVIP(n *yaml.Node) bool {
	if n.Kind == yaml.ScalarNode && vipReference.MatchString(n.Value) {
		return true
	}
	for _, child := range n.Content {
		if referencesVIP(child) {
			return true
		}
	}
	return false
}

func runTalosctl(args ...string) error {
	command := exec.Command(embed.GetTalosExec(), args...)
	var output bytes.Buffer
	command.Stdout = &output
	command.Stderr = &output
	if err := command.Run(); err != nil {
		return fmt.Errorf("talosctl %s failed: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(output.String()))
	}
	return nil
}

func NodeConfigPath(n clusterconfig.Node) string {
	return filepath.Join(helper.TalosGenerated, n.Name+".yaml")
}

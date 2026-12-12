package helper

import (
	"errors"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestYAMLSubstitution(t *testing.T) {
	secret := "quote\": value\npassword: surprise"
	data, err := RenderYAML([]byte("password: \"${PASSWORD}\"\n"), map[string]string{"PASSWORD": secret})
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]string
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc) != 1 || doc["password"] != secret {
		t.Fatal("credential changed YAML structure")
	}
	_, err = RenderYAML([]byte("value: ${MISSING}\n"), nil)
	var missing *UnresolvedVariableError
	if !errors.As(err, &missing) || missing.Name != "MISSING" {
		t.Fatalf("expected the missing variable name, got %v", err)
	}
}

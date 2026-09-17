// Package crdstatus protects the generated CRD status contract. The generated
// bases are the Kubernetes API consumers install, so this test reads them
// directly instead of inferring their shape from Go types.
package crdstatus

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	apixv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/util/yaml"
)

func TestHolosRunCRDStatusShape(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "config", "crd", "*", "bases", "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no generated CRD bases found")
	}

	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		jsonData, err := yaml.ToJSON(data)
		if err != nil {
			t.Fatalf("%s: convert YAML: %v", file, err)
		}
		var crd apixv1.CustomResourceDefinition
		if err := json.Unmarshal(jsonData, &crd); err != nil {
			t.Fatalf("%s: decode CRD: %v", file, err)
		}
		if !strings.HasSuffix(crd.Spec.Group, ".holos.run") {
			continue
		}
		if crd.Spec.Group == "security.holos.run" && crd.Spec.Names.Kind == "ReferenceGrant" {
			// ReferenceGrant is pure authorization policy. It has no reconciler or
			// status contract, per ADR-22.
			continue
		}
		for _, version := range crd.Spec.Versions {
			assertStatusShape(t, file, crd.Spec.Names.Kind, version)
		}
	}
}

func assertStatusShape(t *testing.T, file, kind string, version apixv1.CustomResourceDefinitionVersion) {
	t.Helper()
	status := version.Schema.OpenAPIV3Schema.Properties["status"]
	if status.Properties == nil {
		t.Errorf("%s %s/%s: missing status schema", file, kind, version.Name)
		return
	}
	conditions := status.Properties["conditions"]
	if conditions.Type != "array" || conditions.XListType == nil || *conditions.XListType != "map" || len(conditions.XListMapKeys) != 1 || conditions.XListMapKeys[0] != "type" {
		t.Errorf("%s %s/%s: status.conditions must be a map list keyed by type", file, kind, version.Name)
	}
	if _, ok := status.Properties["observedGeneration"]; !ok {
		t.Errorf("%s %s/%s: missing status.observedGeneration", file, kind, version.Name)
	}
	for _, column := range version.AdditionalPrinterColumns {
		if column.Name == "Ready" && strings.Contains(column.JSONPath, ".status.conditions[") && strings.Contains(column.JSONPath, "Ready") {
			return
		}
	}
	t.Errorf("%s %s/%s: missing Ready condition printer column", file, kind, version.Name)
}

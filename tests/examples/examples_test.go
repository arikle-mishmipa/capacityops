// Package examples checks that the published example manifests still decode
// strictly against the API types: an unknown or misspelt field fails.
package examples

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/yaml"

	capacityv1alpha1 "github.com/arikle-mishmipa/capacityops/api/v1alpha1"
)

func TestExampleManifestsDecodeStrictly(t *testing.T) {
	files, err := filepath.Glob("../../examples/quickstart/*.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no example manifests found: %v", err)
	}
	samples, err := filepath.Glob("../../config/samples/capacity_*.yaml")
	if err != nil || len(samples) == 0 {
		t.Fatalf("no sample manifests found: %v", err)
	}
	types := map[string]func() any{
		"CapacityPolicy":          func() any { return &capacityv1alpha1.CapacityPolicy{} },
		"ReleaseRequest":          func() any { return &capacityv1alpha1.ReleaseRequest{} },
		"Deployment":              func() any { return &appsv1.Deployment{} },
		"HorizontalPodAutoscaler": func() any { return &autoscalingv2.HorizontalPodAutoscaler{} },
		"Namespace":               func() any { return &corev1.Namespace{} },
		"ResourceQuota":           func() any { return &corev1.ResourceQuota{} },
	}
	for _, file := range append(files, samples...) {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for doc := range strings.SplitSeq(string(content), "\n---") {
			var meta struct {
				Kind string `json:"kind"`
			}
			if err := yaml.Unmarshal([]byte(doc), &meta); err != nil {
				t.Fatalf("%s: %v", file, err)
			}
			// Canary is a Flagger type; its schema is Flagger's to check.
			if meta.Kind == "" || meta.Kind == "Canary" {
				continue
			}
			newObject, ok := types[meta.Kind]
			if !ok {
				t.Errorf("%s: unexpected kind %q", file, meta.Kind)
				continue
			}
			if err := yaml.UnmarshalStrict([]byte(doc), newObject()); err != nil {
				t.Errorf("%s: %s: %v", file, meta.Kind, err)
			}
		}
	}
}

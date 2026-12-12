/*
Copyright 2026 arikle-mishmipa.
*/

package utils

import (
	"slices"
	"strings"
	"testing"
)

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestValidateE2ETarget(t *testing.T) {
	const home = "/home/dev"
	good := map[string]string{
		EnvKindCluster:   "capacityops-test-e2e",
		EnvE2EKubeconfig: "/work/capacityops/tests/e2e/out/kubeconfig",
	}
	cases := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{name: "accepts the dedicated e2e cluster", env: good},
		{name: "accepts a suffixed e2e cluster", env: map[string]string{
			EnvKindCluster: "capacityops-test-e2e-ci1", EnvE2EKubeconfig: "/tmp/e2e/kubeconfig"}},
		{name: "nothing set", env: map[string]string{}, wantErr: "KIND_CLUSTER must be set"},
		{name: "default kind cluster", env: map[string]string{
			EnvKindCluster: "kind", EnvE2EKubeconfig: "/tmp/e2e/kubeconfig"}, wantErr: "not a dedicated"},
		{name: "lab cluster is not an e2e cluster", env: map[string]string{
			EnvKindCluster: "capacityops", EnvE2EKubeconfig: "/tmp/e2e/kubeconfig"}, wantErr: "not a dedicated"},
		{name: "another project's cluster", env: map[string]string{
			EnvKindCluster: "other-project-app", EnvE2EKubeconfig: "/tmp/e2e/kubeconfig"}, wantErr: "not a dedicated"},
		{name: "prefix trick", env: map[string]string{
			EnvKindCluster: "capacityops-test-e2e.other", EnvE2EKubeconfig: "/tmp/e2e/kubeconfig"}, wantErr: "not a dedicated"},
		{name: "missing kubeconfig", env: map[string]string{
			EnvKindCluster: "capacityops-test-e2e"}, wantErr: "E2E_KUBECONFIG must be set"},
		{name: "default kubeconfig", env: map[string]string{
			EnvKindCluster: "capacityops-test-e2e", EnvE2EKubeconfig: home + "/.kube/config"}, wantErr: "default kubeconfig"},
		{name: "default kubeconfig via dot segments", env: map[string]string{
			EnvKindCluster: "capacityops-test-e2e", EnvE2EKubeconfig: home + "/x/../.kube/config"}, wantErr: "default kubeconfig"},
		{name: "any .kube directory", env: map[string]string{
			EnvKindCluster: "capacityops-test-e2e", EnvE2EKubeconfig: "/root/.kube/e2e"}, wantErr: ".kube directory"},
		{name: "relative kubeconfig", env: map[string]string{
			EnvKindCluster: "capacityops-test-e2e", EnvE2EKubeconfig: "kubeconfig"}, wantErr: "absolute path"},
		{name: "context of another cluster", env: map[string]string{
			EnvKindCluster: "capacityops-test-e2e", EnvE2EKubeconfig: "/tmp/e2e/kubeconfig",
			EnvE2EContext: "kind-kind"}, wantErr: "must equal kind-capacityops-test-e2e"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateE2ETarget(envOf(tc.env), home)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if got.Context != "kind-"+got.KindCluster {
					t.Fatalf("context %q not derived from cluster %q", got.Context, got.KindCluster)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestPinCommandRefusesWithoutTarget(t *testing.T) {
	e2eTarget = nil
	if _, _, err := pinCommand("kubectl", []string{"get", "pods"}, nil); err == nil {
		t.Fatal("expected refusal without a validated target")
	}
}

func TestPinCommandPinsKubectlAndEnvironment(t *testing.T) {
	e2eTarget = &E2ETarget{Kubeconfig: "/tmp/e2e/kubeconfig", Context: "kind-capacityops-test-e2e",
		KindCluster: "capacityops-test-e2e"}
	t.Cleanup(func() { e2eTarget = nil })

	args, env, err := pinCommand("kubectl", []string{"get", "pods"},
		[]string{"KUBECONFIG=/home/dev/.kube/config", "PATH=/bin", "KIND_CLUSTER=kind"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--kubeconfig", "/tmp/e2e/kubeconfig", "--context", "kind-capacityops-test-e2e", "get", "pods"}
	if !slices.Equal(args, want) {
		t.Fatalf("args = %v, want %v", args, want)
	}
	for _, kv := range env {
		if kv == "KUBECONFIG=/home/dev/.kube/config" || kv == "KIND_CLUSTER=kind" {
			t.Fatalf("inherited %q leaked into the child environment", kv)
		}
	}
	for _, w := range []string{"KUBECONFIG=/tmp/e2e/kubeconfig", "CAPACITYOPS_KUBECONFIG=/tmp/e2e/kubeconfig",
		"KIND_CLUSTER=capacityops-test-e2e", "PATH=/bin"} {
		if !slices.Contains(env, w) {
			t.Fatalf("missing %q in %v", w, env)
		}
	}

	if _, _, err := pinCommand("kubectl", []string{"--context", "kind-kind", "get", "pods"}, nil); err == nil {
		t.Fatal("expected refusal of an explicit --context")
	}
	if _, _, err := pinCommand("kubectl", []string{"--kubeconfig=/x", "get", "pods"}, nil); err == nil {
		t.Fatal("expected refusal of an explicit --kubeconfig")
	}
	if _, _, err := pinCommand("/usr/local/bin/kind", []string{"load", "docker-image", "img", "--name", "kind"}, nil); err == nil {
		t.Fatal("expected refusal of kind against another cluster")
	}
	if _, _, err := pinCommand("kind", []string{"load", "docker-image", "img", "--name", "capacityops-test-e2e"}, nil); err != nil {
		t.Fatalf("unexpected refusal: %v", err)
	}
}

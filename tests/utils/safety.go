/*
Copyright 2026 arikle-mishmipa.
*/

package utils

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Environment variables that select the only cluster the e2e suite may touch.
const (
	EnvE2EKubeconfig = "E2E_KUBECONFIG"
	EnvE2EContext    = "E2E_CONTEXT"
	EnvKindCluster   = "KIND_CLUSTER"
	// EnvMakeKubeconfig is read by the Makefile; child `make` calls get the
	// validated e2e kubeconfig through it.
	EnvMakeKubeconfig = "CAPACITYOPS_KUBECONFIG"
)

// e2eClusterName accepts only dedicated, disposable CapacityOps e2e clusters.
// The lab cluster ("capacityops") and any other local cluster are refused.
var e2eClusterName = regexp.MustCompile(`^capacityops-test-e2e(-[a-z0-9]+)*$`)

// E2ETarget is a validated, explicitly selected e2e cluster.
type E2ETarget struct {
	Kubeconfig  string
	Context     string
	KindCluster string
}

// ValidateE2ETarget checks the e2e target selection without touching any
// cluster or file. home is the user's home directory ("" if unknown).
// Every value must be set explicitly: there are no defaults, so the suite can
// never fall back to the default kubeconfig or to its current context.
func ValidateE2ETarget(getenv func(string) string, home string) (E2ETarget, error) {
	var errs []error
	t := E2ETarget{
		Kubeconfig:  strings.TrimSpace(getenv(EnvE2EKubeconfig)),
		Context:     strings.TrimSpace(getenv(EnvE2EContext)),
		KindCluster: strings.TrimSpace(getenv(EnvKindCluster)),
	}

	switch {
	case t.KindCluster == "":
		errs = append(errs, fmt.Errorf("%s must be set", EnvKindCluster))
	case !e2eClusterName.MatchString(t.KindCluster):
		errs = append(errs, fmt.Errorf(
			"%s=%q is not a dedicated CapacityOps e2e cluster (want capacityops-test-e2e[-suffix])",
			EnvKindCluster, t.KindCluster))
	}

	if t.Context == "" && t.KindCluster != "" {
		t.Context = "kind-" + t.KindCluster
	}
	if t.KindCluster != "" && t.Context != "kind-"+t.KindCluster {
		errs = append(errs, fmt.Errorf("%s=%q must equal kind-%s", EnvE2EContext, t.Context, t.KindCluster))
	}

	switch {
	case t.Kubeconfig == "":
		errs = append(errs, fmt.Errorf("%s must be set to a dedicated kubeconfig file", EnvE2EKubeconfig))
	case !filepath.IsAbs(t.Kubeconfig):
		errs = append(errs, fmt.Errorf("%s=%q must be an absolute path", EnvE2EKubeconfig, t.Kubeconfig))
	default:
		clean := filepath.Clean(t.Kubeconfig)
		if home != "" && clean == filepath.Join(home, ".kube", "config") {
			errs = append(errs, fmt.Errorf("%s points at the default kubeconfig; use a dedicated file", EnvE2EKubeconfig))
		}
		if strings.Contains(clean, string(filepath.Separator)+".kube"+string(filepath.Separator)) {
			errs = append(errs, fmt.Errorf("%s=%q is inside a .kube directory; use a dedicated file", EnvE2EKubeconfig, clean))
		}
		t.Kubeconfig = clean
	}

	if len(errs) > 0 {
		return E2ETarget{}, errors.Join(errs...)
	}
	return t, nil
}

var e2eTarget *E2ETarget

// RequireE2ETarget validates the environment, checks the kubeconfig file
// exists, and pins it for every command run through Run. It must be called
// before any command runs.
func RequireE2ETarget() (E2ETarget, error) {
	home, _ := os.UserHomeDir()
	t, err := ValidateE2ETarget(os.Getenv, home)
	if err != nil {
		return E2ETarget{}, err
	}
	if st, err := os.Stat(t.Kubeconfig); err != nil || st.IsDir() {
		return E2ETarget{}, fmt.Errorf("%s=%q is not a readable file", EnvE2EKubeconfig, t.Kubeconfig)
	}
	e2eTarget = &t
	return t, nil
}

// pinCommand rewrites kubectl/kind invocations so they can only reach the
// validated target, and sets the environment of every child process.
// It returns an error when no target was validated.
func pinCommand(name string, args []string, env []string) ([]string, []string, error) {
	if e2eTarget == nil {
		return nil, nil, errors.New("refusing to run: e2e target not validated (call RequireE2ETarget first)")
	}
	t := *e2eTarget
	filtered := make([]string, 0, len(env)+3)
	for _, kv := range env {
		if strings.HasPrefix(kv, "KUBECONFIG=") || strings.HasPrefix(kv, EnvMakeKubeconfig+"=") ||
			strings.HasPrefix(kv, EnvKindCluster+"=") {
			continue
		}
		filtered = append(filtered, kv)
	}
	filtered = append(filtered,
		"KUBECONFIG="+t.Kubeconfig,
		EnvMakeKubeconfig+"="+t.Kubeconfig,
		EnvKindCluster+"="+t.KindCluster)

	switch filepath.Base(name) {
	case "kubectl":
		for _, a := range args {
			if a == "--kubeconfig" || strings.HasPrefix(a, "--kubeconfig=") ||
				a == "--context" || strings.HasPrefix(a, "--context=") {
				return nil, nil, fmt.Errorf("refusing to run kubectl with its own %s flag", a)
			}
		}
		args = append([]string{"--kubeconfig", t.Kubeconfig, "--context", t.Context}, args...)
	case "kind":
		for i, a := range args {
			if a == "--name" && i+1 < len(args) && args[i+1] != t.KindCluster {
				return nil, nil, fmt.Errorf("refusing to run kind against cluster %q", args[i+1])
			}
		}
	}
	return args, filtered, nil
}

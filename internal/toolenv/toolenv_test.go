package toolenv

import (
	"slices"
	"strings"
	"testing"
)

func names(env []string) []string {
	var out []string
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		out = append(out, name)
	}
	return out
}

func TestEnvironments(t *testing.T) {
	secrets := []string{
		"NIMBOPACKS_SOURCE_TOKEN", "GITHUB_TOKEN", "AWS_SECRET_ACCESS_KEY", "MY_CI_SECRET",
		"ACTIONS_ID_TOKEN_REQUEST_TOKEN", "GRYPE_REGISTRY_AUTH_PASSWORD", "SYFT_REGISTRY_AUTH_TOKEN",
		"PATH_SECRET", // an allowed name must match as a whole
	}
	needed := []string{"PATH", "HOME", "TMPDIR", "HTTPS_PROXY", "no_proxy", "DOCKER_HOST", "SSL_CERT_FILE"}
	for _, n := range append(slices.Clone(secrets), needed...) {
		t.Setenv(n, "x")
	}
	t.Setenv("GRYPE_DB_AUTO_UPDATE", "false")

	for name, env := range map[string][]string{"Build": Build("EXTRA=1"), "Scan": Scan("EXTRA=1")} {
		got := names(env)
		for _, s := range secrets {
			if slices.Contains(got, s) {
				t.Errorf("%s passes %s", name, s)
			}
		}
		for _, n := range append(slices.Clone(needed), "EXTRA") {
			if !slices.Contains(got, n) {
				t.Errorf("%s lacks %s", name, n)
			}
		}
		if hasDB := slices.Contains(got, "GRYPE_DB_AUTO_UPDATE"); hasDB != (name == "Scan") {
			t.Errorf("%s: has grype settings = %v", name, hasDB)
		}
	}

	push := names(Push("EXTRA=1"))
	for _, n := range []string{"AWS_SECRET_ACCESS_KEY", "GITHUB_TOKEN", "PATH", "EXTRA"} {
		if !slices.Contains(push, n) {
			t.Errorf("Push lacks %s, which a registry credential helper may need", n)
		}
	}
	if slices.Contains(push, "NIMBOPACKS_SOURCE_TOKEN") {
		t.Error("Push passes the source token")
	}
}

// The caller's value must win over an inherited one.
func TestBuild_ExtraComesLast(t *testing.T) {
	t.Setenv("SSL_CERT_FILE", "/host.pem")
	env := Build("SSL_CERT_FILE=/ours.pem")
	if got := env[len(env)-1]; got != "SSL_CERT_FILE=/ours.pem" {
		t.Errorf("last entry is %q", got)
	}
}

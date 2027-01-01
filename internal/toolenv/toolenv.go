// Package toolenv builds the environment of the external tools.
//
// Tools never inherit nimbopacks' whole environment, which in CI holds
// secrets. Code run by a build can read melange's environment: melange clears
// the variables of the build step, but the sandbox's first process, bwrap,
// still has the original ones and shows them in /proc/1/environ. grype and
// apko in turn parse files that the build produced (threat-model RUN-4).
package toolenv

import (
	"os"
	"slices"
	"strings"
)

// allowed are the variables every tool may see. Anything added here can be
// read by the code being built, so it must never hold a credential. A proxy URL
// can contain a password; it is here because builds cannot download without it.
var allowed = []string{
	"PATH", "HOME", "USER", "LOGNAME", "TMPDIR", "LANG", "LC_ALL", "TERM", "NO_COLOR",
	"XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_RUNTIME_DIR",
	"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
	"http_proxy", "https_proxy", "all_proxy", "no_proxy",
	"SSL_CERT_FILE", "SSL_CERT_DIR",
	"SOURCE_DATE_EPOCH",
	// Where the Docker daemon is, for --runner docker. These are addresses and
	// paths, not credentials.
	"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "DOCKER_CERT_PATH", "DOCKER_TLS_VERIFY", "DOCKER_API_VERSION",
}

// Build is the environment for a tool that runs or reads untrusted code.
// extra holds KEY=VALUE entries, which win over inherited ones.
func Build(extra ...string) []string {
	return inherit(extra, func(name string) bool { return slices.Contains(allowed, name) })
}

// Scan is Build plus grype's own settings, without its registry credentials:
// nimbopacks only scans local files.
func Scan(extra ...string) []string {
	return inherit(extra, func(name string) bool {
		grype := strings.HasPrefix(name, "GRYPE_") || strings.HasPrefix(name, "SYFT_")
		return slices.Contains(allowed, name) || grype && !strings.Contains(name, "_REGISTRY_")
	})
}

// Push is for the one command that needs the operator's credentials. Registry
// credential helpers read variables that cannot be listed here, such as those
// of each cloud, so it passes everything except nimbopacks' own.
func Push(extra ...string) []string {
	return inherit(extra, func(name string) bool { return !strings.HasPrefix(name, "NIMBOPACKS_") })
}

func inherit(extra []string, keep func(name string) bool) []string {
	env := []string{} // Not nil, which os/exec reads as "inherit everything".
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); keep(name) {
			env = append(env, kv)
		}
	}
	return append(env, extra...)
}

package update

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	tlsutil "github.com/Nimbostack/nimbopacks/internal/utils"
)

// policyFiles are the names grype looks for in its working directory.
var policyFiles = []string{
	".grype.yaml", ".grype.yml", ".grype.json", ".grype.toml",
	".grype/config.yaml", ".grype/config.yml", ".grype/config.json", ".grype/config.toml",
}

// policyKeys are the grype settings a project may choose: those that decide
// which findings count. grype's other settings act on the machine that runs
// the scan. `file` and `log.file` overwrite any file the user can write,
// `db.update-url` replaces the vulnerability database, and so on (threat-model
// UPD-3). A list of what is allowed also covers settings grype adds later.
var policyKeys = []string{
	"add-cpes-if-none", "by-cve", "distro", "exclude", "fail-on-severity", "fix-channel", "ignore",
	"ignore-wontfix", "match", "match-upstream-kernel-headers", "only-fixed", "only-notfixed",
	"search", "show-suppressed", "sort-by", "vex-add", "vex-documents",
}

const maxPolicyBytes = 1 << 20

// resolvePolicy returns the policy file to give grype, or "" to let grype use
// the user's own configuration. flag is the operator's path, relative to the
// current directory; configured is update.grype_config. A policy inside the
// project is reduced to policyKeys and written to tmpDir, whoever named it:
// its content comes from the repository. ignored lists what was left out.
func resolvePolicy(projectDir, flag, configured, tmpDir string) (path string, ignored []string, err error) {
	if projectDir, err = filepath.Abs(projectDir); err != nil {
		return "", nil, err
	}
	field := "--grype-config"
	switch {
	case flag != "":
		if path, err = filepath.Abs(flag); err != nil {
			return "", nil, err
		}
		_, err := tlsutil.ContainedPath(projectDir, path, field)
		if errors.Is(err, tlsutil.ErrOutsideProject) {
			// The operator's own file, unless the project only links to it.
			if !reachedThrough(projectDir, path) {
				return path, nil, nil
			}
		}
		if err != nil {
			return "", nil, err
		}
	case configured != "":
		path, field = configured, "update.grype_config"
	default:
		if path, err = findPolicy(projectDir); path == "" || err != nil {
			return "", nil, err
		}
		field = filepath.Base(path)
	}
	if path, err = tlsutil.ContainedPath(projectDir, path, field); err != nil {
		return "", nil, err
	}
	return filterPolicy(projectDir, path, tmpDir)
}

// reachedThrough reports whether path, or a directory on the way to it, is
// inside dir, whichever way either is spelled.
func reachedThrough(dir, path string) bool {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return true
	}
	for p := path; ; p = filepath.Dir(p) {
		// The entry itself, not what it links to.
		parent, err := filepath.EvalSymlinks(filepath.Dir(p))
		if err != nil {
			return true
		}
		if rel, err := filepath.Rel(root, filepath.Join(parent, filepath.Base(p))); err != nil || filepath.IsLocal(rel) {
			return true
		}
		if p == filepath.Dir(p) {
			return false
		}
	}
}

func findPolicy(projectDir string) (string, error) {
	for _, name := range policyFiles {
		path := filepath.Join(projectDir, name)
		if _, err := os.Lstat(path); err == nil {
			return path, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("looking for a grype policy: %w", err)
		}
	}
	return "", nil
}

func filterPolicy(projectDir, path, tmpDir string) (string, []string, error) {
	if filepath.Ext(path) == ".toml" {
		return "", nil, fmt.Errorf("%s: TOML grype policies are not supported; use .grype.yaml", path)
	}
	data, err := readPolicy(path)
	if err != nil {
		return "", nil, err
	}
	policy, ignored, err := reducePolicy(data)
	if err != nil {
		// Without the YAML error, which can quote the file.
		return "", nil, fmt.Errorf("%s is not a valid grype policy", path)
	}
	// grype does not run in the project, so relative paths must be resolved.
	if docs := policy["vex-documents"]; docs != nil {
		list, ok := docs.([]any)
		if !ok {
			return "", nil, fmt.Errorf("%s: vex-documents must be a list", path)
		}
		for i, doc := range list {
			if list[i], err = tlsutil.ContainedPath(projectDir, fmt.Sprint(doc), "vex-documents"); err != nil {
				return "", nil, err
			}
		}
	}
	out, err := yaml.Marshal(policy)
	if err != nil {
		return "", nil, err
	}
	filtered := filepath.Join(tmpDir, "grype-policy.yaml")
	return filtered, ignored, os.WriteFile(filtered, out, 0o600)
}

func readPolicy(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path) // #nosec G304 -- checked to be inside the project by the caller
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxPolicyBytes+1))
	if err == nil && len(data) > maxPolicyBytes {
		err = fmt.Errorf("%s is larger than %d bytes", path, maxPolicyBytes)
	}
	return data, err
}

// reducePolicy keeps the policyKeys of a grype configuration.
func reducePolicy(data []byte) (policy map[string]any, ignored []string, err error) {
	var all map[string]any
	if err := yaml.Unmarshal(data, &all); err != nil {
		return nil, nil, err
	}
	policy = map[string]any{}
	for _, key := range slices.Sorted(maps.Keys(all)) {
		// grype ignores case in key names.
		if name := strings.ToLower(key); slices.Contains(policyKeys, name) {
			policy[name] = all[key]
		} else {
			ignored = append(ignored, key)
		}
	}
	return policy, ignored, nil
}

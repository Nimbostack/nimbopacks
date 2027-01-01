package config

import (
	"os"
	"path/filepath"
	"testing"
)

// Load and ValidateProject face files written by strangers: they may refuse
// one, but must never panic or hang.
func FuzzLoad(f *testing.F) {
	f.Add([]byte("schema_version: \"1\"\nproject: {name: a, version: 1.0.0}\nbuild: {pack: golang}\n"))
	f.Add([]byte("source: {git: {url: \"https://h/a\", commit: abc}, overlay: ../x}\n"))
	f.Add([]byte("image: {archs: [], layering: {strategy: origin, budget: 1}}\ntls: {ca_cert_paths: [/etc/passwd]}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, DefaultFilename), data, 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(dir, "")
		if err != nil || cfg == nil {
			return
		}
		if err := ValidateProject(dir, cfg); err == nil && (cfg.Project.Name == "" || cfg.Build.Pack == "") {
			t.Error("accepted a config without required fields")
		}
	})
}

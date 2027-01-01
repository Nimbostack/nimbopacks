package wolfi

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Nimbostack/nimbopacks/internal/types"
)

// Variables so that tests can simulate other hosts.
var (
	hostOS    = runtime.GOOS
	hostArch  = runtime.GOARCH
	binfmtDir = "/proc/sys/fs/binfmt_misc"
)

// checkEmulation fails early, with the fix, when arch needs an emulator the
// kernel does not have (ADR-0006 B4). Otherwise the build would stop much later
// with a bare "exec format error".
func checkEmulation(arch string) error {
	native := map[string]string{"amd64": types.ArchX86_64, "arm64": types.ArchAarch64}[hostArch]
	if arch == native || hostOS != "linux" {
		return nil
	}
	if _, err := os.Stat(filepath.Join(binfmtDir, "status")); err != nil {
		// Common inside a CI container: the kernel may well have a handler, but
		// it is not visible from here.
		fmt.Fprintf(os.Stderr, "warning: cannot see whether this host can emulate %s (%s is not mounted); trying anyway\n", arch, binfmtDir)
		return nil
	}

	handlers := []string{"qemu-" + arch}
	if arch == types.ArchX86_64 {
		handlers = append(handlers, "rosetta") // Linux VMs on Apple silicon
	}
	problem := "no emulator is registered"
	for _, h := range handlers {
		data, err := os.ReadFile(filepath.Join(binfmtDir, h)) // #nosec G304 -- fixed kernel directory and names
		if err != nil {
			continue
		}
		enabled, fixed := false, false
		for line := range strings.SplitSeq(string(data), "\n") {
			enabled = enabled || line == "enabled"
			if flags, ok := strings.CutPrefix(line, "flags:"); ok {
				fixed = strings.Contains(flags, "F")
			}
		}
		switch {
		case !enabled:
			problem = "the " + h + " emulator is disabled"
		case !fixed:
			// Without F the kernel looks the emulator up inside the build
			// sandbox, where it does not exist.
			problem = "the " + h + " emulator is registered without the F (fix-binary) flag"
		default:
			return nil
		}
	}
	return fmt.Errorf("cannot build for %s on this %s machine: %s. Either install the distribution's qemu-user-static package "+
		"(or run `docker run --privileged --rm tonistiigi/binfmt --install %s`), or build each architecture on its own machine with --stage packages",
		arch, hostArch, problem, map[string]string{types.ArchX86_64: "amd64", types.ArchAarch64: "arm64"}[arch])
}

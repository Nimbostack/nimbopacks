package pipeline

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Nimbostack/nimbopacks/internal/config"
	"github.com/Nimbostack/nimbopacks/internal/types"
)

// resolveArchs decides what to build (ADR-0006 B2) from image.archs and --arch,
// both possibly empty. The result is always in canonical order, so the order
// someone typed never reaches a build.
func resolveArchs(configured, requested []string, goarch string) ([]string, error) {
	if err := config.ValidateArchs("--arch", requested); err != nil {
		return nil, err
	}
	switch {
	case len(requested) > 0:
		if len(configured) > 0 {
			for _, a := range requested {
				if !slices.Contains(configured, a) {
					return nil, fmt.Errorf("--arch %s is not in image.archs (%s)", a, strings.Join(configured, ", "))
				}
			}
		}
		return canonical(requested), nil
	case len(configured) > 0:
		return canonical(configured), nil
	}
	switch goarch {
	case "amd64":
		return []string{types.ArchX86_64}, nil
	case "arm64":
		return []string{types.ArchAarch64}, nil
	}
	return nil, fmt.Errorf("no image architecture matches this %s machine; pass --arch (%s)", goarch, strings.Join(types.Archs, ", "))
}

// checkStagedArchs requires the stages to cover exactly what was asked for. A
// missing stage must not quietly produce an image with fewer architectures.
func checkStagedArchs(staged, configured, requested []string) error {
	if len(configured) == 0 && len(requested) == 0 {
		return nil // The stages are the request.
	}
	// An architecture is always resolved here, so the host's own is unused.
	want, err := resolveArchs(configured, requested, "")
	if err != nil {
		return err
	}
	if !slices.Equal(staged, want) {
		return fmt.Errorf("the --from stages cover %s, but this image needs %s", strings.Join(staged, ", "), strings.Join(want, ", "))
	}
	return nil
}

func canonical(archs []string) []string {
	var out []string
	for _, a := range types.Archs {
		if slices.Contains(archs, a) {
			out = append(out, a)
		}
	}
	return out
}

// Values of --stage.
const (
	StagePackages = "packages"
	StageImage    = "image"
)

// checkFlags rejects flag combinations before any work is done.
func (o BuildOptions) checkFlags() error {
	switch o.Stage {
	case "":
		if len(o.From) > 0 {
			return errors.New("--from needs --stage image")
		}
	case StagePackages:
		if len(o.From) > 0 {
			return errors.New("--from needs --stage image, not --stage packages")
		}
		if o.Push || o.Tag != "" {
			return errors.New("--stage packages builds no image, so --tag and --push do not apply; pass them to --stage image")
		}
		if o.OutputDir == "" {
			return errors.New("--stage packages needs --output, the directory to write the stage to")
		}
	case StageImage:
		if len(o.From) == 0 {
			return errors.New("--stage image needs at least one --from <stage directory>")
		}
	default:
		return fmt.Errorf("--stage %q is not supported; supported: %s, %s", o.Stage, StagePackages, StageImage)
	}
	// The default tag comes from project.name, so without this nimpack.yaml
	// would choose where the operator's credentials push (threat-model REG-1).
	if o.Push && o.Tag == "" {
		return errors.New("--push needs --tag <registry>/<repository>:<tag>")
	}
	return nil
}

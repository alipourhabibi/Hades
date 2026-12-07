package bufyaml_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/internal/hades/bufyaml"
)

// The text must stay byte for byte what module create and push wrote before
// the two copies were merged: it is part of every seeded commit's digest.
func TestBuildKeepsTheOldText(t *testing.T) {
	const head = "version: v2\nmodules:\n  - path: .\n    name: "
	const breaking = "breaking:\n  use:\n    - FILE\n"
	cases := []struct {
		preset registryv1.LintPreset
		lint   string
	}{
		{registryv1.LintPreset_LINT_PRESET_UNSPECIFIED, "lint:\n  use:\n    - DEFAULT\n"},
		{registryv1.LintPreset_LINT_PRESET_DEFAULT, "lint:\n  use:\n    - DEFAULT\n"},
		{registryv1.LintPreset_LINT_PRESET_BASIC, "lint:\n  use:\n    - BASIC\n"},
		{registryv1.LintPreset_LINT_PRESET_MINIMAL, "lint:\n  use:\n    - MINIMAL\n"},
		{registryv1.LintPreset_LINT_PRESET_COMMENTS, "lint:\n  use:\n    - COMMENTS\n"},
		{registryv1.LintPreset_LINT_PRESET_NONE, ""},
	}
	for _, c := range cases {
		assert.Equal(t, head+"alice/pets\n"+c.lint, string(bufyaml.Build("alice/pets", "", c.preset, false)), c.preset.String())
		assert.Equal(t, head+"buf.example.com/alice/pets\n"+c.lint+breaking,
			string(bufyaml.Build("alice/pets", "buf.example.com", c.preset, true)), c.preset.String())
	}
}

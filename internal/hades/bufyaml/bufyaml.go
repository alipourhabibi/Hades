// Package bufyaml builds the buf.yaml a module gets from its registry settings.
// Module create seeds it, and push and download write it, so all three use
// this one copy.
package bufyaml

import (
	"fmt"

	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
)

// LintRule gives the buf lint category for a preset. NONE gives "", which
// means no lint block and no lint run.
func LintRule(p registryv1.LintPreset) string {
	switch p {
	case registryv1.LintPreset_LINT_PRESET_NONE:
		return ""
	case registryv1.LintPreset_LINT_PRESET_BASIC:
		return "BASIC"
	case registryv1.LintPreset_LINT_PRESET_MINIMAL:
		return "MINIMAL"
	case registryv1.LintPreset_LINT_PRESET_COMMENTS:
		return "COMMENTS"
	default:
		return "DEFAULT"
	}
}

// Build gives buf.yaml for the module named name ("owner/module"). The name is
// prefixed with registryHost when it is set.
func Build(name, registryHost string, preset registryv1.LintPreset, breaking bool) []byte {
	if registryHost != "" {
		name = registryHost + "/" + name
	}
	out := fmt.Sprintf("version: v2\nmodules:\n  - path: .\n    name: %s\n", name)
	if rule := LintRule(preset); rule != "" {
		out += "lint:\n  use:\n    - " + rule + "\n"
	}
	if breaking {
		out += "breaking:\n  use:\n    - FILE\n"
	}
	return []byte(out)
}

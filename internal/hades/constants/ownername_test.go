package constants_test

import (
	"testing"

	"github.com/alipourhabibi/Hades/internal/hades/constants"
)

// buf constrains an owner name to ^[a-z]([a-z0-9-]*[a-z0-9])?$ and Hades did
// not. Each rejected name below registered happily and then produced an Owner
// response that Hades' own validator refused.
func TestValidateOwnerName(t *testing.T) {
	cases := []struct {
		name string
		ok   bool
	}{
		{"alice", true},
		{"acme-corp", true},
		{"a1", true},

		{"foo_bar", false}, // underscore: allowed in a module name, not an owner
		{"9foo", false},    // leading digit
		{"foo-", false},    // trailing dash
		{"foo.bar", false}, // dot
		{"Alice", false},   // uppercase, folded by the caller before this runs
		{"", false},
		{"go", false}, // reserved route name
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := constants.ValidateOwnerName(tc.name)
			if tc.ok && err != nil {
				t.Fatalf("ValidateOwnerName(%q) = %v, want nil", tc.name, err)
			}
			if !tc.ok && err == nil {
				t.Fatalf("ValidateOwnerName(%q) = nil, want an error", tc.name)
			}
		})
	}
}

// A module name is bounded by length only on the buf wire, 2 to 100 characters
// with no pattern, so the looser rule stays. Tightening ValidateName instead of
// adding a separate owner check would have banned these.
func TestValidateNameStaysLooserForModules(t *testing.T) {
	for _, name := range []string{"fx_base", "fx.base", "9lives"} {
		if err := constants.ValidateName(name); err != nil {
			t.Fatalf("ValidateName(%q) = %v, want nil: module names keep the looser rule", name, err)
		}
	}
}

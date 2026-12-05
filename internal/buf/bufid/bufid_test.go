package bufid_test

import (
	"errors"
	"testing"

	"github.com/alipourhabibi/Hades/internal/buf/bufid"
)

const (
	hyphenated = "cb6b099e-8828-d822-cdab-881bddbb2d42"
	trimmed    = "cb6b099e8828d822cdab881bddbb2d42"
)

func TestTrim(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"hyphenated becomes trimmed", hyphenated, trimmed},
		{"already trimmed is unchanged", trimmed, trimmed},
		{"empty stays empty", "", ""},
		{"uppercase hyphenated is still an id", "CB6B099E-8828-D822-CDAB-881BDDBB2D42", "CB6B099E8828D822CDAB881BDDBB2D42"},
		// Not ids. Stripping hyphens from these would turn a value a client can
		// still read in an error message into one it cannot.
		{"a name is left alone", "alice/fx-base", "alice/fx-base"},
		{"a label is left alone", "main", "main"},
		{"wrong length is left alone", "cb6b099e-8828-d822-cdab-881bddbb2d", "cb6b099e-8828-d822-cdab-881bddbb2d"},
		{"hyphens in the wrong place are left alone", "cb6b099e88-28-d822-cdab-881bddbb2d42", "cb6b099e88-28-d822-cdab-881bddbb2d42"},
		{"right shape but not hex is left alone", "zb6b099e-8828-d822-cdab-881bddbb2d42", "zb6b099e-8828-d822-cdab-881bddbb2d42"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := bufid.Trim(tc.in); got != tc.want {
				t.Fatalf("Trim(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestExpand(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"trimmed becomes hyphenated", trimmed, hyphenated},
		{"already hyphenated is unchanged", hyphenated, hyphenated},
		{"empty stays empty", "", ""},
		{"a name is left alone", "alice/fx-base", "alice/fx-base"},
		{"wrong length is left alone", "cb6b099e8828d822cdab881bddbb2d4", "cb6b099e8828d822cdab881bddbb2d4"},
		{"right length but not hex is left alone", "zb6b099e8828d822cdab881bddbb2d42", "zb6b099e8828d822cdab881bddbb2d42"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := bufid.Expand(tc.in); got != tc.want {
				t.Fatalf("Expand(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestTrimRequired(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{"hyphenated", hyphenated, trimmed, false},
		{"already trimmed", trimmed, trimmed, false},
		{"empty is an error when the field is required", "", "", true},
		{"a name is an error", "alice/fx-base", "", true},
		{"short is an error", "cb6b099e8828d822cdab881bddbb2d4", "", true},
		{"not hex is an error", "zb6b099e8828d822cdab881bddbb2d42", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := bufid.TrimRequired(tc.in)
			if tc.wantErr {
				if !errors.Is(err, bufid.ErrNotAnID) {
					t.Fatalf("TrimRequired(%q) err = %v, want ErrNotAnID", tc.in, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("TrimRequired(%q) err = %v, want nil", tc.in, err)
			}
			if got != tc.want {
				t.Fatalf("TrimRequired(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestTrimOptional(t *testing.T) {
	got, err := bufid.TrimOptional("")
	if err != nil || got != "" {
		t.Fatalf("TrimOptional(\"\") = %q, %v; want \"\", nil", got, err)
	}
	got, err = bufid.TrimOptional(hyphenated)
	if err != nil || got != trimmed {
		t.Fatalf("TrimOptional(%q) = %q, %v; want %q, nil", hyphenated, got, err, trimmed)
	}
	if _, err = bufid.TrimOptional("not-an-id"); !errors.Is(err, bufid.ErrNotAnID) {
		t.Fatalf("TrimOptional(\"not-an-id\") err = %v, want ErrNotAnID", err)
	}
}

// A zero UUID is a valid trimmed UUID, which is exactly why the old
// uuid.Parse-and-drop-the-error was dangerous: the bad value passed every later
// check. TrimRequired has to reject the input that produced it, not the output.
func TestUnparseableIsNotSilentlyZero(t *testing.T) {
	got, err := bufid.TrimRequired("definitely not a uuid")
	if !errors.Is(err, bufid.ErrNotAnID) {
		t.Fatalf("err = %v, want ErrNotAnID", err)
	}
	if got == "00000000000000000000000000000000" {
		t.Fatal("returned the zero UUID, which is what the old code did")
	}
}

// The two directions have to compose. A round trip that changed the value would
// mean a client could not send back an id it received, which is E2E-036 itself.
func TestRoundTrip(t *testing.T) {
	if got := bufid.Expand(bufid.Trim(hyphenated)); got != hyphenated {
		t.Fatalf("Expand(Trim(%q)) = %q, want %q", hyphenated, got, hyphenated)
	}
	if got := bufid.Trim(bufid.Expand(trimmed)); got != trimmed {
		t.Fatalf("Trim(Expand(%q)) = %q, want %q", trimmed, got, trimmed)
	}
}

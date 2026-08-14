package gate

import "testing"

func TestDecideMatrix(t *testing.T) {
	cases := []struct {
		name        string
		confirm     bool
		interactive bool
		assumeYes   bool
		readOnly    bool
		want        Decision
	}{
		// THE INVARIANT: prod off a terminal is refused, even with assumeYes.
		{"prod no-tty no-yes refused", true, false, false, false, Refuse},
		{"prod no-tty WITH yes still refused", true, false, true, false, Refuse},

		// prod on a terminal defers to a typed confirmation; yes never bypasses it.
		{"prod tty needs typed confirm", true, true, false, false, TypedConfirm},
		{"prod tty yes still needs typed confirm", true, true, true, false, TypedConfirm},

		// non-prod: a terminal always allows; off-terminal needs the escape hatch.
		{"non-prod tty ok", false, true, false, false, Allow},
		{"non-prod no-tty no-yes refused", false, false, false, false, Refuse},
		{"non-prod no-tty WITH yes ok", false, false, true, false, Allow},

		// THE SECOND INVARIANT: a read-only identity refuses regardless of
		// everything else. Nothing escalates past it — not a terminal, not
		// --yes, not both — because the credential itself cannot write.
		{"read-only refuses non-prod on a tty", false, true, false, true, Refuse},
		{"read-only refuses non-prod WITH yes", false, false, true, true, Refuse},
		{"read-only refuses non-prod tty AND yes", false, true, true, true, Refuse},
		{"read-only refuses prod on a tty", true, true, false, true, Refuse},
		{"read-only refuses prod tty AND yes", true, true, true, true, Refuse},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Decide(c.confirm, c.interactive, c.assumeYes, c.readOnly); got != c.want {
				t.Fatalf("Decide(confirm=%v, interactive=%v, assumeYes=%v, readOnly=%v) = %v, want %v",
					c.confirm, c.interactive, c.assumeYes, c.readOnly, got, c.want)
			}
		})
	}
}

// A read-only identity must not be talked out of by a typed confirmation: the
// prod path returns TypedConfirm, which a caller treats as "prompt and proceed",
// so leaking through here would let a human confirm their way into a write the
// credential cannot perform.
func TestReadOnlyNeverYieldsTypedConfirm(t *testing.T) {
	for _, interactive := range []bool{true, false} {
		for _, yes := range []bool{true, false} {
			if got := Decide(true, interactive, yes, true); got == TypedConfirm {
				t.Fatalf("read-only identity yielded TypedConfirm (interactive=%v, yes=%v)", interactive, yes)
			}
		}
	}
}

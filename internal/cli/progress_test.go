package cli

import "testing"

func TestProgressLine(t *testing.T) {
	for body, want := range map[string]string{
		`{"phase":"start"}`:                                  "starting",
		`{"phase":"validate"}`:                               "checking the code (tofu validate, with no credentials)",
		`{"phase":"planning"}`:                               "planning",
		`{"phase":"planning","elapsed_s":45}`:                "planning (45 s)",
		`{"phase":"refresh","count":3}`:                      "refreshed 3 resources",
		`{"phase":"plan","address":"a.b","action":"create"}`: "a.b will create",
		`{"phase":"summary","counts":{"add":1,"change":2,"destroy":0,"import":0}}`: "1 to add, 2 to change, 0 to destroy, 0 to import",
		`{"phase":"done","exit_code":2}`:                                           "done (exit code 2)",
		`{"phase":"later-phase"}`:                                                  "later-phase",
		"planning\n":                                                               "planning",
		`{"not":"progress"}`:                                                       `{"not":"progress"}`,
		`{"phase":"plan","address":"a\u001b[31m","action":"create"}`:               sanitize("a\x1b[31m") + " will create",
	} {
		if got := progressLine(body); got != want {
			t.Errorf("progressLine(%q) = %q, want %q", body, got, want)
		}
	}
}

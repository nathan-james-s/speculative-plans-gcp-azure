package bundle

import "testing"

// The GCP validation recorded a drift commit whose remote was the uploader's
// local bare repository, so every drift result showed a path in their home
// directory. Local remotes are now never recorded.
func TestPublicRemote(t *testing.T) {
	for in, want := range map[string]string{ // #nosec G101 -- fake credentials
		"https://user:ghp_secret@github.com/o/r.git": "https://github.com/o/r.git",
		"https://github.com/o/r.git?token=x#frag":    "https://github.com/o/r.git",
		"ssh://git@github.com/o/r.git":               "ssh://github.com/o/r.git",
		"git@github.com:o/r.git":                     "git@github.com:o/r.git",
		"github.com:o/r.git":                         "github.com:o/r.git",
		"":                                           "",
		"  ":                                         "",
		"/Users/someone/work/origin.git":             "",
		"/home/someone/origin.git":                   "",
		"./origin.git":                               "",
		"../origin.git":                              "",
		"~/repos/origin.git":                         "",
		"repos/origin.git":                           "",
		"origin.git":                                 "",
		"file:///Users/someone/origin.git":           "",
		"FILE:///tmp/origin.git":                     "",
		"file:origin.git":                            "",
		`C:\Users\someone\origin.git`:                "",
		"C:/Users/someone/origin.git":                "",
		`\\server\share\origin.git`:                  "",
		"some/dir:with/colon.git":                    "",
	} {
		if got := PublicRemote(in); got != want {
			t.Errorf("PublicRemote(%q) = %q, want %q", in, got, want)
		}
	}
}

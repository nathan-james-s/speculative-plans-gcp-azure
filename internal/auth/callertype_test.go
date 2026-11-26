package auth_test

import (
	"errors"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth"
)

// A declaration can only mark a developer as a local agent; it can't remove the
// agent client marker, and anything unexpected is refused.
func TestDeclare(t *testing.T) {
	dev := auth.Identity{Principal: "google:dev@example.com"}
	viaClient := auth.Identity{Principal: "entra:dev", AgentClient: true}
	cases := []struct {
		name   string
		id     auth.Identity
		values []string
		agent  bool
		err    bool
	}{
		{"no header", dev, nil, false, false},
		{"declared local agent", dev, []string{"local_agent"}, true, false},
		{"declared with spaces", dev, []string{" local_agent "}, true, false},
		{"declared developer", dev, []string{"developer"}, false, false},
		{"agent client declares developer", viaClient, []string{"developer"}, true, false},
		{"agent client, no header", viaClient, nil, true, false},
		{"cloud agent claimed", dev, []string{"cloud_agent"}, false, true},
		{"service claimed", dev, []string{"service"}, false, true},
		{"empty", dev, []string{""}, false, true},
		{"unknown", dev, []string{"admin"}, false, true},
		{"case variant", dev, []string{"LOCAL_AGENT"}, false, true},
		{"two headers", dev, []string{"local_agent", "developer"}, false, true},
	}
	for _, tc := range cases {
		got, err := auth.Declare(tc.id, tc.values)
		if tc.err {
			if !errors.Is(err, auth.ErrBadDeclaration) {
				t.Errorf("%s: err = %v, want ErrBadDeclaration", tc.name, err)
			}
			continue
		}
		if err != nil || got.LocalAgent() != tc.agent || got.Principal != tc.id.Principal || got.CallerType != "" {
			t.Errorf("%s: %+v, %v; want local agent %v", tc.name, got, err, tc.agent)
		}
	}
}

package auth_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth/authtest"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// githubClaims is a GitHub Actions token for repository octo-org/octo-repo, owner
// ID 123 and repository ID 456, with the given subject.
func githubClaims(is *authtest.Issuer, sub string) map[string]any {
	c := is.Claims(aud, sub)
	c["repository"] = "octo-org/octo-repo"
	c["repository_owner"] = "octo-org"
	c["repository_owner_id"] = "123"
	c["repository_id"] = "456"
	return c
}

// Both subject formats are accepted, and the principal always comes from the IDs.
func TestGitHubSubjectFormats(t *testing.T) {
	is := authtest.New(t)
	v := newVerifier(t, is, model.IssuerGitHub, auth.Options{AgentClientIDs: []string{"anything"}})
	for _, sub := range []string{
		"repo:octo-org/octo-repo:ref:refs/heads/main",
		"repo:octo-org/octo-repo:environment:prod",
		"repo:octo-org/octo-repo:pull_request",
		"repo:Octo-Org/Octo-Repo:ref:refs/tags/v1", // GitHub names are case-insensitive
		"repo:octo-org@123/octo-repo@456:ref:refs/heads/main",
		"repo:octo-org@123/octo-repo@456:environment:prod",
		"repo:octo-org@123/octo-repo@456:pull_request",
		"repo:octo-org/octo-repo:ref:refs/heads/feature:with:colons",
	} {
		id, err := v.Verify(context.Background(), is.Sign(t, githubClaims(is, sub), ""))
		if err != nil {
			t.Errorf("%s: %v", sub, err)
			continue
		}
		if id.Principal != "github:123/456" || id.CallerType != model.CallerCloudAgent || id.AgentClient {
			t.Errorf("%s: identity %+v", sub, id)
		}
	}
	// An immutable subject is enough without the repository name claims.
	c := githubClaims(is, "repo:octo-org@123/octo-repo@456:ref:refs/heads/main")
	delete(c, "repository")
	delete(c, "repository_owner")
	if _, err := v.Verify(context.Background(), is.Sign(t, c, "")); err != nil {
		t.Errorf("immutable subject without name claims: %v", err)
	}
}

// A token is never matched on names: the same repository name with a different
// repository ID (a deleted and re-created repository, or a transferred name) is a
// different principal, and a subject that disagrees with the ID claims is refused.
func TestGitHubMatchesOnIDsNeverNames(t *testing.T) {
	is := authtest.New(t)
	v := newVerifier(t, is, model.IssuerGitHub, auth.Options{})
	ctx := context.Background()

	impostor := githubClaims(is, "repo:octo-org/octo-repo:ref:refs/heads/main")
	impostor["repository_id"] = "999"
	id, err := v.Verify(ctx, is.Sign(t, impostor, ""))
	if err != nil {
		t.Fatalf("re-created repository's token refused outright: %v", err)
	}
	if id.Principal == "github:123/456" {
		t.Fatal("a repository with the right name and the wrong ID got the original's principal")
	}

	cases := map[string]map[string]any{
		"immutable subject with another repo ID":  githubClaims(is, "repo:octo-org@123/octo-repo@999:ref:refs/heads/main"),
		"immutable subject with another owner ID": githubClaims(is, "repo:octo-org@777/octo-repo@456:ref:refs/heads/main"),
		"legacy subject names another repository": githubClaims(is, "repo:octo-org/other-repo:ref:refs/heads/main"),
		"legacy subject names another owner":      githubClaims(is, "repo:evil/octo-repo:ref:refs/heads/main"),
		"legacy subject without repository claim": func() map[string]any {
			c := githubClaims(is, "repo:octo-org/octo-repo:ref:refs/heads/main")
			delete(c, "repository")
			return c
		}(),
		"repository_owner disagrees": func() map[string]any {
			c := githubClaims(is, "repo:octo-org@123/octo-repo@456:ref:refs/heads/main")
			c["repository_owner"] = "evil"
			return c
		}(),
		"withdrawn hyphen format": githubClaims(is, "repo:octo-org-123/octo-repo-456:ref:refs/heads/main"),
		"mixed formats":           githubClaims(is, "repo:octo-org@123/octo-repo:ref:refs/heads/main"),
		"custom template":         githubClaims(is, "repository_owner_id:123:repository_id:456:environment:prod"),
		"unknown context":         githubClaims(is, "repo:octo-org/octo-repo:job_workflow_ref:x"),
		"empty ref":               githubClaims(is, "repo:octo-org/octo-repo:ref:"),
		"no context":              githubClaims(is, "repo:octo-org/octo-repo"),
		"invalid owner name":      githubClaims(is, "repo:octo org/octo-repo:ref:refs/heads/main"),
		"missing subject":         githubClaims(is, ""),
		"non-numeric subject IDs": githubClaims(is, "repo:octo-org@abc/octo-repo@456:ref:refs/heads/main"),
		"padded subject IDs":      githubClaims(is, "repo:octo-org@0123/octo-repo@456:ref:refs/heads/main"),
		"name-only (no ID claims)": func() map[string]any {
			c := githubClaims(is, "repo:octo-org/octo-repo:pull_request")
			delete(c, "repository_id")
			return c
		}(),
		"owner ID claim missing": func() map[string]any {
			c := githubClaims(is, "repo:octo-org/octo-repo:pull_request")
			delete(c, "repository_owner_id")
			return c
		}(),
		"subject in another format": githubClaims(is, "https://github.com/octo-org/octo-repo"),
	}
	for name, c := range cases {
		if c["sub"] == "" {
			delete(c, "sub")
		}
		if _, err := v.Verify(ctx, is.Sign(t, c, "")); !errors.Is(err, auth.ErrInvalidToken) {
			t.Errorf("%s: err = %v, want ErrInvalidToken", name, err)
		}
	}
}

// The sha claim becomes the identity's commit only as a whole lowercase commit
// ID. Any other value leaves the caller with no verified commit, and never
// refuses the token: the commit matters only to drift uploads.
func TestGitHubCommitClaim(t *testing.T) {
	is := authtest.New(t)
	v := newVerifier(t, is, model.IssuerGitHub, auth.Options{})
	sha1 := "0123456789abcdef0123456789abcdef01234567"
	sha256 := sha1 + "89abcdef0123456789abcdef"
	for name, tc := range map[string]struct {
		claim any
		want  string
	}{
		"sha-1":              {sha1, sha1},
		"sha-256":            {sha256, sha256},
		"absent":             {nil, ""},
		"upper case":         {"0123456789ABCDEF0123456789ABCDEF01234567", ""},
		"abbreviated":        {sha1[:12], ""},
		"too long":           {sha1 + "0", ""},
		"not hex":            {"g123456789abcdef0123456789abcdef01234567", ""},
		"padded":             {" " + sha1, ""},
		"a number":           {12345, ""},
		"a ref, not a sha":   {"refs/heads/main", ""},
		"newline after hash": {sha1 + "\n", ""},
	} {
		c := githubClaims(is, "repo:octo-org/octo-repo:ref:refs/heads/main")
		if tc.claim != nil {
			c["sha"] = tc.claim
		}
		id, err := v.Verify(context.Background(), is.Sign(t, c, ""))
		if err != nil {
			t.Errorf("%s: token refused: %v", name, err)
			continue
		}
		if id.Commit != tc.want {
			t.Errorf("%s: commit %q, want %q", name, id.Commit, tc.want)
		}
	}
	// Other issuers never carry a commit, whatever their claims say.
	g := authtest.New(t)
	gv := newVerifier(t, g, model.IssuerGoogle, auth.Options{})
	c := g.Claims(aud, "user")
	c["email"], c["email_verified"], c["sha"] = "dev@example.com", true, sha1
	if id, err := gv.Verify(context.Background(), g.Sign(t, c, "")); err != nil || id.Commit != "" {
		t.Errorf("google token: %+v, %v", id, err)
	}
}

// The ref and event_name claims become the identity's Ref and Event only when
// well formed; anything else leaves them empty, and never refuses the token.
func TestGitHubRefAndEventClaims(t *testing.T) {
	is := authtest.New(t)
	v := newVerifier(t, is, model.IssuerGitHub, auth.Options{})
	for name, tc := range map[string]struct {
		ref, event         any
		wantRef, wantEvent string
	}{
		"push to main":      {"refs/heads/main", "push", "refs/heads/main", "push"},
		"pull request":      {"refs/pull/7/merge", "pull_request", "refs/pull/7/merge", "pull_request"},
		"absent":            {nil, nil, "", ""},
		"not a ref":         {"main", "push", "", "push"},
		"ref with newline":  {"refs/heads/main\n", "push", "", "push"},
		"ref with space":    {"refs/heads/a b", "push", "", "push"},
		"event upper case":  {"refs/heads/main", "PUSH", "refs/heads/main", ""},
		"event not a name":  {"refs/heads/main", "push; x", "refs/heads/main", ""},
		"ref not a string":  {42, "push", "", "push"},
		"overlong ref":      {"refs/heads/" + strings.Repeat("a", 250), "push", "", "push"},
		"event not astring": {"refs/heads/main", true, "refs/heads/main", ""},
	} {
		c := githubClaims(is, "repo:octo-org/octo-repo:ref:refs/heads/main")
		if tc.ref != nil {
			c["ref"] = tc.ref
		}
		if tc.event != nil {
			c["event_name"] = tc.event
		}
		id, err := v.Verify(context.Background(), is.Sign(t, c, ""))
		if err != nil {
			t.Errorf("%s: token refused: %v", name, err)
			continue
		}
		if id.Ref != tc.wantRef || id.Event != tc.wantEvent {
			t.Errorf("%s: ref %q event %q, want %q %q", name, id.Ref, id.Event, tc.wantRef, tc.wantEvent)
		}
	}
}

// The generic checks hold for GitHub tokens too: audience, expiry, algorithm, and
// a signature by the trusted issuer's own key.
func TestGitHubTokenValidation(t *testing.T) {
	is := authtest.New(t)
	other := authtest.New(t) // its first key has the same key ID ("k0") as is's
	v := newVerifier(t, is, model.IssuerGitHub, auth.Options{})
	ctx := context.Background()
	good := func() map[string]any { return githubClaims(is, "repo:octo-org/octo-repo:ref:refs/heads/main") }
	if _, err := v.Verify(ctx, is.Sign(t, good(), "")); err != nil {
		t.Fatalf("baseline refused: %v", err)
	}
	wrongAud := good()
	wrongAud["aud"] = "sts.amazonaws.com"
	expired := good()
	expired["exp"] = time.Now().Add(-time.Minute).Unix()
	cases := map[string]string{
		"wrong audience":          is.Sign(t, wrongAud, ""),
		"expired":                 is.Sign(t, expired, ""),
		"key from another issuer": other.Sign(t, good(), ""),
		"alg none":                unsigned(t, good()),
	}
	for name, tok := range cases {
		if _, err := v.Verify(ctx, tok); !errors.Is(err, auth.ErrInvalidToken) {
			t.Errorf("%s: err = %v, want ErrInvalidToken", name, err)
		}
	}
}

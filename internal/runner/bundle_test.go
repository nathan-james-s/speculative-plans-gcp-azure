package runner

import (
	"archive/tar"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func rawBundle(t *testing.T, hdrs []tar.Header, bodies []string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, _ := zstd.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for i := range hdrs {
		h := hdrs[i]
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if bodies[i] != "" {
			if _, err := tw.Write([]byte(bodies[i])); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestExtractBundleRejects(t *testing.T) {
	reg := func(name string, mode int64, body string) tar.Header {
		return tar.Header{Name: name, Mode: mode, Size: int64(len(body)), Typeflag: tar.TypeReg}
	}
	cases := map[string]struct {
		hdrs   []tar.Header
		bodies []string
		lim    BundleLimits
	}{
		"symlink":          {[]tar.Header{{Name: "a.tf", Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink}}, []string{""}, DefaultBundleLimits},
		"hard link":        {[]tar.Header{reg("a.tf", 0o644, "x"), {Name: "b.tf", Linkname: "a.tf", Typeflag: tar.TypeLink}}, []string{"x", ""}, DefaultBundleLimits},
		"device":           {[]tar.Header{{Name: "dev", Typeflag: tar.TypeChar}}, []string{""}, DefaultBundleLimits},
		"executable":       {[]tar.Header{reg("run.sh", 0o755, "x")}, []string{"x"}, DefaultBundleLimits},
		"absolute":         {[]tar.Header{reg("/etc/x.tf", 0o644, "x")}, []string{"x"}, DefaultBundleLimits},
		"dot dot":          {[]tar.Header{reg("a/../../x.tf", 0o644, "x")}, []string{"x"}, DefaultBundleLimits},
		"backslash":        {[]tar.Header{reg(`a\..\x.tf`, 0o644, "x")}, []string{"x"}, DefaultBundleLimits},
		"newline in name":  {[]tar.Header{reg("a\n.tf", 0o644, "x")}, []string{"x"}, DefaultBundleLimits},
		"duplicate":        {[]tar.Header{reg("a.tf", 0o644, "x"), reg("a.tf", 0o644, "y")}, []string{"x", "y"}, DefaultBundleLimits},
		"file too large":   {[]tar.Header{reg("a.tf", 0o644, "xxxx")}, []string{"xxxx"}, BundleLimits{MaxFileBytes: 3, MaxTotalBytes: 100, MaxFiles: 10}},
		"total too large":  {[]tar.Header{reg("a.tf", 0o644, "xx"), reg("b.tf", 0o644, "xx")}, []string{"xx", "xx"}, BundleLimits{MaxFileBytes: 3, MaxTotalBytes: 3, MaxFiles: 10}},
		"too many files":   {[]tar.Header{reg("a.tf", 0o644, "x"), reg("b.tf", 0o644, "x")}, []string{"x", "x"}, BundleLimits{MaxFileBytes: 3, MaxTotalBytes: 30, MaxFiles: 1}},
		"terragrunt cache": {[]tar.Header{reg("u/.terragrunt-cache/x/main.tf", 0o644, "x")}, []string{"x"}, DefaultBundleLimits},
		"empty":            {nil, nil, DefaultBundleLimits},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := extractBundle(bytes.NewReader(rawBundle(t, tc.hdrs, tc.bodies)), t.TempDir(), tc.lim)
			var be *bundleError
			if !errors.As(err, &be) {
				t.Fatalf("want a bundle rejection, got %v", err)
			}
		})
	}
	if err := extractBundle(strings.NewReader("not zstd"), t.TempDir(), DefaultBundleLimits); err == nil {
		t.Error("non-zstd input accepted")
	}
}

func TestExtractBundleWritesNothingExecutable(t *testing.T) {
	dst := t.TempDir()
	b := rawBundle(t, []tar.Header{{Name: "u/", Typeflag: tar.TypeDir, Mode: 0o777}, {Name: "u/main.tf", Mode: 0o600, Size: 2, Typeflag: tar.TypeReg}}, []string{"", "{}"})
	if err := extractBundle(bytes.NewReader(b), dst, DefaultBundleLimits); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dst, "u", "main.tf"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 != 0 {
		t.Errorf("extracted file is executable: %v", info.Mode())
	}
}

func TestForbidden(t *testing.T) {
	for _, n := range []string{"TF_CLI_ARGS", "TF_CLI_ARGS_plan", "TF_LOG", "TF_LOG_PATH", "TF_PLUGIN_CACHE_DIR", "TG_TF_PATH",
		"TERRAGRUNT_SOURCE", "HOME", "PATH", "TF_CLI_CONFIG_FILE", "TF_REATTACH_PROVIDERS", "TF_DATA_DIR", "LD_PRELOAD",
		"GITLEAKS_CONFIG", "SSL_CERT_FILE", "HTTPS_PROXY", "", "A=B"} {
		if !Forbidden(n) {
			t.Errorf("%q allowed", n)
		}
	}
	for _, n := range []string{"TF_VAR_api_key", "ARM_CLIENT_ID", "GOOGLE_APPLICATION_CREDENTIALS", "MONGODB_ATLAS_PUBLIC_KEY"} {
		if Forbidden(n) {
			t.Errorf("%q forbidden", n)
		}
	}
}

func TestIsOverrideFile(t *testing.T) {
	for name, want := range map[string]bool{
		"override.tf": true, "x_override.tf": true, "override.tf.json": true, "a_override.tofu": true,
		"x_override.tofu.json": true, "overrides.tf": false, "main.tf": false, "override.hcl": false,
	} {
		if got := isOverrideFile(name); got != want {
			t.Errorf("isOverrideFile(%q) = %v", name, got)
		}
	}
}

func TestStderrErrorsKeepsOnlyErrors(t *testing.T) {
	tg := "21:47:59.123 INFO   Downloading from /secret/path\n21:47:59.143 ERROR  tofu: Error: Invalid backend\n\x1b[31m21:47:59.144 INFO   TIP: docs\x1b[0m\n"
	got := stderrErrors([]byte(tg))
	if got != "Error: Invalid backend" {
		t.Errorf("terragrunt: got %q", got)
	}
	plain := "\nError: Failed to query available provider packages\n\ndetail\n"
	if got := stderrErrors([]byte(plain)); !strings.HasPrefix(got, "Error: Failed") || !strings.Contains(got, "detail") {
		t.Errorf("tofu: got %q", got)
	}
}

func TestSecretLikeName(t *testing.T) {
	for name, want := range map[string]bool{
		"IDENTITY_HEADER": true, "ARM_CLIENT_SECRET": true, "GOOGLE_OAUTH_ACCESS_TOKEN": true,
		"ARM_USE_MSI": false, "ARM_CLIENT_ID": false, "GOOGLE_APPLICATION_CREDENTIALS_FILE": false,
		"IDENTITY_ENDPOINT": false, "ARM_OIDC_TOKEN_FILE_PATH": false,
	} {
		if got := secretLikeName(name); got != want {
			t.Errorf("secretLikeName(%q) = %v", name, got)
		}
	}
}

func TestShimDropsOnlyBackendConfig(t *testing.T) {
	dir := t.TempDir()
	echo := filepath.Join(dir, "echo-args")
	if err := os.WriteFile(echo, []byte("#!/bin/sh\nfor a do printf '%s\\n' \"$a\"; done\n"), 0o700); err != nil { // #nosec G306 -- test
		t.Fatal(err)
	}
	// A rewritten unit whose name is hostile shell text, and a unit that keeps
	// its real backend (a dependency read from state).
	local := filepath.Join(dir, "it's $(touch pwned) *")
	cache := filepath.Join(local, ".terragrunt-cache", "x")
	remote := filepath.Join(dir, "remote")
	for _, d := range []string{cache, remote} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	shim := filepath.Join(dir, "shim")
	if err := writeTofuShim(shim, echo, physical([]string{local})); err != nil {
		t.Fatal(err)
	}
	args := []string{"init", "-backend-config=bucket=x", "-input=false", "with space", "-backend-config=prefix=y"}
	for _, wd := range []string{local, cache} {
		res, err := OSProc{}.Run(t.Context(), Cmd{Path: shim, Args: args, Dir: wd})
		if err != nil {
			t.Fatal(err)
		}
		if got := string(res.Stdout); got != "init\n-input=false\nwith space\n" {
			t.Errorf("in %s the shim passed %q", wd, got)
		}
	}
	res, err := OSProc{}.Run(t.Context(), Cmd{Path: shim, Args: args, Dir: remote})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(res.Stdout); got != strings.Join(args, "\n")+"\n" {
		t.Errorf("outside the rewritten units the shim passed %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
		t.Error("a directory name ran as shell code")
	}
	if err := writeTofuShim(shim, "/bad'path", []string{local}); err == nil {
		t.Error("an unquotable path was accepted")
	}
	if err := writeTofuShim(shim, echo, []string{"relative"}); err == nil {
		t.Error("a relative directory was accepted")
	}
}

package consistency

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Both images carry the licence texts (NOTICE): this repository's LICENSE and
// NOTICE, the Go standard library's licence, every linked Go module's licence
// (images/go-licenses.sh), and in the runner image those of OpenTofu,
// Terragrunt, conftest, gitleaks, and git. The image builds fail when one is
// missing, and images/runner/smoke.sh checks the built images; these tests
// keep the build files, the build contexts, and the smoke script in step, and
// try to break the collection script.

const licenceDir = "/usr/share/licenses/specplan"

func TestImagesCopyTheirLicences(t *testing.T) {
	images := map[string]struct{ binary, licences string }{
		"planapi": {"./cmd/planapi", "/out/licenses"},
		"runner":  {"./cmd/runner", "/out/licenses"},
	}
	for name, want := range images {
		docker := readText(t, "../../images/"+name+"/Dockerfile")
		if !strings.Contains(docker, "sh /usr/local/bin/go-licenses.sh "+want.binary+" "+want.licences) {
			t.Errorf("images/%s/Dockerfile does not collect the Go licences of %s into %s", name, want.binary, want.licences)
		}
		if !strings.Contains(docker, "COPY images/go-licenses.sh /usr/local/bin/go-licenses.sh") {
			t.Errorf("images/%s/Dockerfile does not copy images/go-licenses.sh", name)
		}
		if !strings.Contains(docker, "LICENSE NOTICE ") {
			t.Errorf("images/%s/Dockerfile does not copy the repository's LICENSE and NOTICE", name)
		}
		if !strings.Contains(docker, licenceDir+"/") {
			t.Errorf("images/%s/Dockerfile does not install licences in %s", name, licenceDir)
		}
		ignore := readText(t, "../../images/"+name+"/Dockerfile.dockerignore")
		for _, path := range []string{"LICENSE", "NOTICE", "images/go-licenses.sh"} {
			if !strings.Contains(ignore, "\n!"+path+"\n") {
				t.Errorf("images/%s/Dockerfile.dockerignore leaves %s out of the build context", name, path)
			}
		}
	}

	runner := readText(t, "../../images/runner/Dockerfile")
	for _, want := range []string{
		"unzip -q $f LICENSE -d /licenses/opentofu",
		"https://raw.githubusercontent.com/gruntwork-io/terragrunt/v${TERRAGRUNT_VERSION}/LICENSE.txt",
		"tar -xzf $f -C /licenses/conftest LICENSE",
		"tar -xzf $f -C /licenses/gitleaks LICENSE",
		"COPY --from=tools --chown=root:root /licenses/ " + licenceDir + "/tools/",
		"[ -s /usr/share/doc/git/copyright ]",
	} {
		if !strings.Contains(runner, want) {
			t.Errorf("images/runner/Dockerfile does not contain %q", want)
		}
	}

	// The smoke script checks every one of them in the built images.
	smoke := readText(t, "../../images/runner/smoke.sh")
	for _, want := range []string{
		`check_licenses "$api_tag" /planapi planapi`,
		`check_licenses "$tag" /usr/local/bin/runner runner`,
		`docker cp -q "$c:` + licenceDir + `"`,
		"go version -m /x/binary",
		"tools/opentofu/LICENSE", "tools/terragrunt/LICENSE.txt", "tools/conftest/LICENSE", "tools/gitleaks/LICENSE",
		"/usr/share/doc/git/copyright",
		"for f in LICENSE NOTICE; do",
	} {
		if !strings.Contains(smoke, want) {
			t.Errorf("images/runner/smoke.sh does not check %q", want)
		}
	}
}

// TestGoLicensesScript runs images/go-licenses.sh on a throwaway module whose
// one dependency is a local directory, with and without a licence file. With
// no licence it must fail, naming the module; with one it must copy it and list
// the module as `go version -m` names it.
func TestGoLicensesScript(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not on PATH")
	}
	script, err := filepath.Abs("../../images/go-licenses.sh")
	if err != nil {
		t.Fatal(err)
	}
	goroot, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	stdlibLicence := filepath.Join(strings.TrimSpace(string(goroot)), "LICENSE")
	_, statErr := os.Stat(stdlibLicence)
	hasStdlibLicence := statErr == nil

	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	module := func(t *testing.T, depFiles map[string]string) (dir, out string) {
		dir = t.TempDir()
		write(filepath.Join(dir, "main", "go.mod"), "module example.com/main\n\ngo 1.22\n\nrequire example.com/dep v0.0.0\n\nreplace example.com/dep => ../dep\n")
		write(filepath.Join(dir, "main", "main.go"), "package main\n\nimport \"example.com/dep\"\n\nfunc main() { dep.F() }\n")
		write(filepath.Join(dir, "dep", "go.mod"), "module example.com/dep\n\ngo 1.22\n")
		write(filepath.Join(dir, "dep", "dep.go"), "package dep\n\n// F does nothing.\nfunc F() {}\n")
		for name, text := range depFiles {
			write(filepath.Join(dir, "dep", name), text)
		}
		return dir, filepath.Join(dir, "out")
	}
	run := func(dir, out string) (string, error) {
		cmd := exec.Command("sh", script, ".", out) //nolint:gosec // the repository's own script
		cmd.Dir = filepath.Join(dir, "main")
		cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "GOWORK=off", "GOTOOLCHAIN=local", "CGO_ENABLED=0")
		var buf bytes.Buffer
		cmd.Stdout, cmd.Stderr = &buf, &buf
		err := cmd.Run()
		return buf.String(), err
	}

	t.Run("a module without a licence fails the collection", func(t *testing.T) {
		dir, out := module(t, map[string]string{"README.md": "no licence here\n", "LICENSE": ""})
		got, err := run(dir, out)
		if err == nil {
			t.Fatalf("the script succeeded for a module without a licence file:\n%s", got)
		}
		if !strings.Contains(got, "module example.com/dep v0.0.0 has no LICENSE, COPYING, or NOTICE file") {
			t.Errorf("the script failed without naming the module:\n%s", got)
		}
	})

	t.Run("each licence file of a module is copied", func(t *testing.T) {
		dir, out := module(t, map[string]string{"License.md": "MIT\n", "NOTICE": "notice\n", "COPYING.txt": "copying\n", "README.md": "readme\n"})
		got, err := run(dir, out)
		if !hasStdlibLicence {
			// A Go installation that moved the standard library's LICENSE out
			// of GOROOT (some packagers do): the script must refuse it.
			if err == nil || !strings.Contains(got, "the Go standard library's LICENSE is missing") {
				t.Errorf("with no %s the script must fail naming it; err %v:\n%s", stdlibLicence, err, got)
			}
			t.Logf("%s is missing in this Go installation; checked that the script refuses it", stdlibLicence)
		} else {
			if err != nil {
				t.Fatalf("the script failed: %v\n%s", err, got)
			}
			if b, err := os.ReadFile(filepath.Join(out, "go", "LICENSE")); err != nil || len(b) == 0 { //nolint:gosec // the test's own output
				t.Errorf("the Go standard library's licence was not copied: %v", err)
			}
		}
		list, err := os.ReadFile(filepath.Join(out, "go-modules.txt")) //nolint:gosec // the test's own output
		if err != nil || string(list) != "example.com/dep v0.0.0\n" {
			t.Errorf("go-modules.txt = %q, %v; want the one module as go version -m names it", list, err)
		}
		for name, want := range map[string]string{"License.md": "MIT\n", "NOTICE": "notice\n", "COPYING.txt": "copying\n"} {
			b, err := os.ReadFile(filepath.Join(out, "go-modules", "example.com/dep@v0.0.0", name)) //nolint:gosec // the test's own output
			if err != nil || string(b) != want {
				t.Errorf("%s: %q, %v", name, b, err)
			}
		}
		if _, err := os.Stat(filepath.Join(out, "go-modules", "example.com/dep@v0.0.0", "README.md")); err == nil {
			t.Error("README.md was copied as a licence")
		}
	})
}

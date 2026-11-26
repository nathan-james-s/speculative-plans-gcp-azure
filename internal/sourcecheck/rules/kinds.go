package rules

import (
	"path"
	"strings"
)

// Kind is how the check treats a file.
type Kind int

const (
	// KindUnknown is a file type the platform does not accept.
	KindUnknown Kind = iota
	// KindTofu is OpenTofu native syntax (.tf, .tofu).
	KindTofu
	// KindTofuJSON is OpenTofu JSON syntax (.tf.json, .tofu.json).
	KindTofuJSON
	// KindTerragrunt is Terragrunt configuration in native syntax (.hcl).
	KindTerragrunt
	// KindTerragruntJSON is Terragrunt configuration in JSON syntax (.hcl.json).
	KindTerragruntJSON
	// KindStack is a Terragrunt stack file (terragrunt.stack.hcl).
	KindStack
	// KindValues is a Terragrunt stack values file (terragrunt.values.hcl).
	KindValues
	// KindLock is a dependency lock file (.terraform.lock.hcl).
	KindLock
	// KindTfvars is a variable definitions file (.tfvars).
	KindTfvars
	// KindTfvarsJSON is a variable definitions file in JSON (.tfvars.json).
	KindTfvarsJSON
	// KindTest is an OpenTofu test file. Plans never load test files.
	KindTest
	// KindData is a data file that tools only read through functions: templates,
	// JSON and YAML documents, scripts passed as user data, documentation.
	KindData
	// KindDenied is a file whose name alone is denied (see DeniedName).
	KindDenied
)

// dataExtensions are accepted as data files. Nothing executes or interprets them
// during a plan except through functions the check controls.
var dataExtensions = map[string]bool{
	".tftpl": true, ".tpl": true, ".tmpl": true,
	".json": true, ".yaml": true, ".yml": true,
	".txt": true, ".md": true, ".csv": true, ".xml": true,
	".cfg": true, ".conf": true, ".ini": true,
	".sh": true, ".ps1": true, ".sql": true,
	".pub": true, ".pem": true, ".crt": true, ".cer": true,
}

// toolDirs are directories that tools create or read on their own. A bundle must
// never carry them.
var toolDirs = map[string]string{
	".terraform":        "OpenTofu's working directory",
	".terragrunt-cache": "Terragrunt's download cache",
	".terragrunt-stack": "Terragrunt's generated stack directory",
	"terraform.d":       "an implicit provider plugin directory",
	".terraform.d":      "a provider plugin and credentials directory",
	".git":              "git metadata, which can configure commands git runs",
}

// deniedNames maps file names that are denied outright to their rule and reason.
var deniedNames = map[string][2]string{
	".terraformrc":        {FileCLIConfig, "an OpenTofu/Terraform CLI configuration file"},
	"terraform.rc":        {FileCLIConfig, "an OpenTofu/Terraform CLI configuration file"},
	".tofurc":             {FileCLIConfig, "an OpenTofu CLI configuration file"},
	"tofu.rc":             {FileCLIConfig, "an OpenTofu CLI configuration file"},
	".terragrunt-filters": {FileCLIConfig, "a Terragrunt filters file, which Terragrunt reads on its own"},
	".gitleaks.toml":      {FileGitleaks, "a gitleaks configuration file, which can turn off secret scanning"},
	"gitleaks.toml":       {FileGitleaks, "a gitleaks configuration file, which can turn off secret scanning"},
	".gitleaksignore":     {FileGitleaks, "a gitleaks ignore file, which can turn off secret scanning"},
}

// ToolDir reports whether a directory name is a tool cache or metadata directory,
// and describes it.
func ToolDir(name string) (string, bool) {
	d, ok := toolDirs[name]
	return d, ok
}

// DeniedName reports whether a file name is denied outright, with its rule and a
// description.
func DeniedName(name string) (rule, desc string, ok bool) {
	d, ok := deniedNames[name]
	return d[0], d[1], ok
}

// KindOf classifies a file by its name. Matching is case-sensitive, like the tools.
func KindOf(rel string) Kind {
	name := path.Base(rel)
	if _, _, ok := DeniedName(name); ok {
		return KindDenied
	}
	switch name {
	case ".terraform.lock.hcl":
		return KindLock
	case "terragrunt.stack.hcl":
		return KindStack
	case "terragrunt.values.hcl":
		return KindValues
	}
	switch {
	case hasAnySuffix(name, ".tftest.hcl", ".tofutest.hcl", ".tftest.json", ".tofutest.json"):
		return KindTest
	case hasAnySuffix(name, ".tf.json", ".tofu.json"):
		return KindTofuJSON
	case hasAnySuffix(name, ".tf", ".tofu"):
		return KindTofu
	case strings.HasSuffix(name, ".tfvars.json"):
		return KindTfvarsJSON
	case strings.HasSuffix(name, ".tfvars"):
		return KindTfvars
	case strings.HasSuffix(name, ".hcl.json"):
		return KindTerragruntJSON
	case strings.HasSuffix(name, ".hcl"):
		return KindTerragrunt
	}
	if dataExtensions[path.Ext(name)] {
		return KindData
	}
	return KindUnknown
}

// Bundled reports whether a path belongs in a bundle: infrastructure file types
// and data files, but no tool caches or metadata directories. The bundler uses it
// to choose files; the check rejects any file for which it is false. Files that are
// denied by name (CLI configuration, gitleaks configuration) are bundled so the
// check can report them instead of silently dropping them.
func Bundled(rel string, isDir bool) bool {
	name := path.Base(rel)
	if isDir {
		_, tool := ToolDir(name)
		return !tool
	}
	return KindOf(rel) != KindUnknown
}

// IsTofu reports whether k is OpenTofu configuration.
func (k Kind) IsTofu() bool { return k == KindTofu || k == KindTofuJSON }

// IsTerragrunt reports whether k is a Terragrunt configuration file that
// include, read_terragrunt_config, and dependency may point at.
func (k Kind) IsTerragrunt() bool { return k == KindTerragrunt || k == KindTerragruntJSON }

// IsJSON reports whether k uses JSON syntax.
func (k Kind) IsJSON() bool {
	return k == KindTofuJSON || k == KindTerragruntJSON || k == KindTfvarsJSON
}

func hasAnySuffix(s string, suffixes ...string) bool {
	for _, x := range suffixes {
		if strings.HasSuffix(s, x) {
			return true
		}
	}
	return false
}

// tofuStem returns a tofu file's name without its extension and whether the file is
// a .tofu variant.
func tofuStem(name string) (stem string, tofu bool) {
	for _, ext := range []string{".tofu.json", ".tf.json", ".tofu", ".tf"} {
		if strings.HasSuffix(name, ext) {
			return strings.TrimSuffix(name, ext), strings.HasPrefix(ext, ".tofu")
		}
	}
	return name, false
}

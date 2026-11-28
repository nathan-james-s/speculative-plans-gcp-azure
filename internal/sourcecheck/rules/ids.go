// Package rules holds the static source check's rule sets: file-level rules, the
// OpenTofu and Terragrunt allowlists, and the cross-workspace dependency rule.
// Everything here works on file contents already read into memory; nothing in this
// package touches the filesystem or executes anything.
//
// Every rule ID below is stable: callers, the corpus, and adopters' documentation
// refer to them. Add new IDs; never rename or reuse one.
package rules

// File-level rules.
const (
	// FileParse: a file is not valid HCL, HCL JSON, or JSON.
	FileParse = "file.parse"
	// FileEncoding: a file or path is not valid UTF-8 or contains a NUL byte.
	FileEncoding = "file.encoding"
	// FileUnknownType: a file whose type the platform does not know.
	FileUnknownType = "file.unknown_type"
	// FileSymlink: a symbolic link anywhere in the bundle.
	FileSymlink = "file.symlink"
	// FileHardlink: a regular file with more than one hard link.
	FileHardlink = "file.hardlink"
	// FileSpecial: a device, pipe, socket, or other non-regular file.
	FileSpecial = "file.special"
	// FileToolDir: a tool cache or metadata directory (.terraform, .terragrunt-cache, .git, ...).
	FileToolDir = "file.tool_dir"
	// FileOverride: an OpenTofu override file.
	FileOverride = "file.override"
	// FileShadow: a .tofu file that hides a .tf file of the same name.
	FileShadow = "file.shadow"
	// FileCLIConfig: a project-local CLI or tool configuration file.
	FileCLIConfig = "file.cli_config"
	// FileGitleaks: a gitleaks configuration or ignore file.
	FileGitleaks = "file.gitleaks"
	// FilePathChars: a path containing characters that can break generated code.
	FilePathChars = "file.path_chars"
	// FileTooLarge: a file over the size limit.
	FileTooLarge = "file.too_large"
)

// Generic allowlist rules.
const (
	// BlockNotAllowed: a block type that is not on the allowlist for its position.
	BlockNotAllowed = "hcl.block"
	// AttributeNotAllowed: an argument that is not on the allowlist for its position.
	AttributeNotAllowed = "hcl.attribute"
	// FunctionNotAllowed: a function that is not on the allowlist.
	FunctionNotAllowed = "hcl.function"
	// ProviderFunction: a provider-defined (namespaced) function.
	ProviderFunction = "hcl.provider_function"
)

// Path rules.
const (
	// PathNotStatic: a path argument that cannot be computed without running anything.
	PathNotStatic = "path.not_static"
	// PathOutsideBundle: a path that resolves outside the bundle.
	PathOutsideBundle = "path.outside_bundle"
	// PathParent: an OpenTofu file path that is absolute or uses "..".
	PathParent = "path.parent"
	// PathTarget: a path that names a file of the wrong kind, or a file that is missing.
	PathTarget = "path.target"
)

// Terragrunt rules.
const (
	TGRunCmd          = "tg.run_cmd"
	TGHook            = "tg.hook"
	TGExtraArguments  = "tg.extra_arguments"
	TGSops            = "tg.sops_decrypt_file"
	TGGetEnv          = "tg.get_env"
	TGCloudCall       = "tg.cloud_call"
	TGGenerate        = "tg.generate"
	TGEngine          = "tg.engine"
	TGTerraformBinary = "tg.terraform_binary"
	TGDownloadDir     = "tg.download_dir"
	TGIAM             = "tg.iam"
	TGErrors          = "tg.errors"
	TGDependencyMocks = "tg.dependency_mocks"
	TGStackPath       = "tg.stack_path"
	// TGDependencyOutputs: a value that may carry a dependency's outputs is used
	// in a Terragrunt setting other than an inputs value (a generate or
	// remote_state argument, an input's name, ...), where Terragrunt uses it
	// itself and OpenTofu can't mask it (depoutputs.go).
	TGDependencyOutputs = "tg.dependency_outputs"
	// TGSensitiveInput: a variable that a Terragrunt input sets from an output a
	// dependency's state marks sensitive is not declared sensitive. The runner
	// applies it once it has read the outputs (internal/runner/sensitive.go).
	TGSensitiveInput = "tg.sensitive_input"
)

// Source rules.
const (
	// ModuleSource: a module, terraform.source, or stack source that is not in the
	// bundle and not on the module source allowlist.
	ModuleSource = "source.module"
	// ProviderNotApproved: a provider that is not in the approved catalog.
	ProviderNotApproved = "source.provider"
	// DownloadedModule: a module that `tofu init` (or Terragrunt's
	// terraform.source) downloaded failed the source check; the finding names
	// it, and the findings in its files follow.
	DownloadedModule = "source.downloaded_module"
	// ModuleManifest: OpenTofu's module manifest (.terraform/modules/modules.json)
	// is missing, unreadable, or places a module outside the working directory.
	ModuleManifest = "source.module_manifest"
)

// OpenTofu rules.
const (
	TFDataExternal   = "tf.data_external"
	TFDataHTTP       = "tf.data_http"
	TFRemoteState    = "tf.terraform_remote_state"
	TFNonsensitive   = "tf.nonsensitive"
	TFProviderConfig = "tf.provider_config"
	TFEncryption     = "tf.encryption"
	TFProvisioner    = "tf.provisioner"
	TFEphemeral      = "tf.ephemeral"
	TFDataURL        = "tf.data_url"
	TFModuleSource   = "tf.module_source_literal"
	// TFDataContent: a data source that returns the content of stored objects or
	// secrets, or issues or decrypts credentials, and is not on the catalog's
	// data_source_allowlist.
	TFDataContent = "tf.data_content"
	// TFDataLocalCommand: data "local_command", which the hashicorp/local
	// provider (2.6.0 and later) reads by running a program.
	TFDataLocalCommand = "tf.data_local_command"
	// TFSensitiveShape: the count of a resource, data source, or module, or the
	// for_each of a dynamic block, depends on a value that may be a secret (from
	// state, a data source, a module output, a sensitive or undeclared
	// variable, or a dependency's outputs). The number of instances or blocks is
	// visible in the plan, where redaction cannot hide it (shape.go).
	TFSensitiveShape = "tf.sensitive_shape"
	// TFUnmarkedCopy: code reads a value a provider copied or computed from
	// its arguments, which OpenTofu does not mark sensitive even when the
	// argument is: a terraform_data's output, data "null_data_source", or a
	// time_static whose rfc3339 may be a secret (unmarked.go).
	TFUnmarkedCopy = "tf.unmarked_copy"
)

// Backend rules.
const (
	BackendType       = "backend.type"
	BackendAttribute  = "backend.attribute"
	BackendNonLiteral = "backend.non_literal"
)

// TfvarsExpression: a variable file containing anything but constant values.
const TfvarsExpression = "tfvars.expression"

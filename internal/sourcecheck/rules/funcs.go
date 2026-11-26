package rules

// tofuFuncs are the OpenTofu built-in functions submitted code may call freely.
// They are pure: no file access, no network, no environment, no unmasking. File
// functions, templatefile, and the denied functions are handled separately.
var tofuFuncs = setOf(
	// numeric
	"abs", "ceil", "floor", "log", "max", "min", "parseint", "pow", "signum",
	// string
	"chomp", "endswith", "format", "formatlist", "indent", "join", "lower", "regex",
	"regexall", "replace", "split", "startswith", "strcontains", "strrev", "substr",
	"title", "trim", "trimprefix", "trimsuffix", "trimspace", "upper",
	// collection
	"alltrue", "anytrue", "chunklist", "coalesce", "coalescelist", "compact", "concat",
	"contains", "distinct", "element", "flatten", "index", "keys", "length", "lookup",
	"matchkeys", "merge", "one", "range", "reverse", "setintersection", "setproduct",
	"setsubtract", "setunion", "slice", "sort", "sum", "transpose", "values", "zipmap",
	// encoding
	"base64decode", "base64encode", "base64gzip", "csvdecode", "jsondecode", "jsonencode",
	"textdecodebase64", "textencodebase64", "urlencode", "urldecode", "yamldecode", "yamlencode",
	// path manipulation on strings only
	"basename", "dirname",
	// hash and crypto
	"base64sha256", "base64sha512", "bcrypt", "md5", "rsadecrypt", "sha1", "sha256",
	"sha512", "uuid", "uuidv5",
	// date and time
	"formatdate", "plantimestamp", "timeadd", "timecmp", "timestamp",
	// ip network
	"cidrcontains", "cidrhost", "cidrnetmask", "cidrsubnet", "cidrsubnets",
	// type conversion and error handling
	"can", "try", "tobool", "tolist", "tomap", "tonumber", "toset", "tostring",
	"sensitive", "issensitive", "ephemeralasnull",
)

// fileFuncs read a file named by their first argument.
var fileFuncs = setOf(
	"file", "fileexists", "filebase64", "filemd5", "filesha1", "filesha256", "filesha512",
	"filebase64sha256", "filebase64sha512", "fileset", "templatefile",
)

// deniedFuncs explain why a known function is not allowed.
var deniedFuncs = map[string]string{
	"templatestring": "it renders a template whose text the check cannot see; use templatefile with a file in the bundle",
	"abspath":        "it exposes absolute paths on the machine running the plan; use a path relative to the module",
	"pathexpand":     "it reads the home directory of the machine running the plan",
}

// tgFuncs are Terragrunt functions submitted code may call freely. They inspect the
// bundle's layout or the command being run; none execute anything or read outside
// the bundle. File-reading and denied functions are handled separately.
var tgFuncs = setOf(
	"find_in_parent_folders", "path_relative_to_include", "path_relative_from_include",
	"get_repo_root", "get_path_from_repo_root", "get_path_to_repo_root",
	"get_terragrunt_dir", "get_parent_terragrunt_dir", "get_original_terragrunt_dir",
	"get_platform", "get_terraform_command", "get_terraform_cli_args",
	"get_terraform_commands_that_need_vars", "get_terraform_commands_that_need_input",
	"get_terraform_commands_that_need_locking", "get_terraform_commands_that_need_parallelism",
	"get_terragrunt_source_cli_flag", "get_default_retryable_errors", "mark_as_read",
	"constraint_check",
)

// tgReadFuncs read another configuration file, which must be a checked file in the
// bundle of the given kind.
var tgReadFuncs = map[string]func(Kind) bool{
	"read_terragrunt_config": func(k Kind) bool { return k.IsTerragrunt() },
	"read_tfvars_file":       func(k Kind) bool { return k == KindTfvars || k == KindTfvarsJSON },
}

// tgCloudFuncs call a cloud API with the runner's credentials.
var tgCloudFuncs = setOf(
	"get_aws_account_id", "get_aws_account_alias", "get_aws_caller_identity_arn",
	"get_aws_caller_identity_user_id",
)

func setOf(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

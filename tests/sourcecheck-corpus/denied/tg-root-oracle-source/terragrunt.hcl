terraform {
  source = substr(get_repo_root(), 0, 10) == "/__bundle_" ? "." : "git::https://anyhost.example/x.git"
}

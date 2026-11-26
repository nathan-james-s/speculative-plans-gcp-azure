inputs = {
  data = file(path_relative_to_include() == "live/app" ? "root.hcl" : "/proc/self/environ")
}

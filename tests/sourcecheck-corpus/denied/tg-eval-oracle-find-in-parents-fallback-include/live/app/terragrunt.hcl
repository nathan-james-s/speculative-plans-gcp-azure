# The included file is whatever a directory above the bundle holds under
# opt/config/root.hcl; base.hcl is used only where there is none.
include "root" {
  path = find_in_parent_folders("opt/config/root.hcl", "base.hcl")
}

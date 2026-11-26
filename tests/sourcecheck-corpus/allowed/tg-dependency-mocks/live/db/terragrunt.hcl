terraform {
  source = "../../modules//app"
}

exclude {
  if      = false
  actions = ["destroy"]
}

feature "fast" {
  default = false
}

inputs = {
  fast = feature.fast.value
}

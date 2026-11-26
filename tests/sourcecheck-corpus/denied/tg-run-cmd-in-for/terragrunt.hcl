inputs = {
  xs = [for s in ["a"] : run_cmd("echo", s)]
}

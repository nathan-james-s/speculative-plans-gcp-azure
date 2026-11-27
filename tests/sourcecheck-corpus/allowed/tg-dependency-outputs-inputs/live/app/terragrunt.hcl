dependency "db" {
  config_path = "../db"
}

dependency "net" {
  config_path = "../net"
}

# Dependency outputs as inputs values, as they are or transformed: OpenTofu
# masks a sensitive one through every function, given a variable declared
# sensitive, which the runner requires once it has read the outputs.
inputs = merge(dependency.net.outputs, {
  db_password = dependency.db.outputs.password
  db_upper    = upper(dependency.db.outputs.password)
  db_url      = "postgres://app:${dependency.db.outputs.password}@db"
  tier        = startswith(dependency.net.outputs.subnet_id, "subnet-") ? "a" : "b"
})

data "archive_file" "x" {
  type        = "zip"
  source_dir  = "/home/runner"
  output_path = "${path.module}/x.zip"
}

errors {
  retry "all" {
    retryable_errors   = [".*"]
    max_attempts       = 10
    sleep_interval_sec = 1
  }
}

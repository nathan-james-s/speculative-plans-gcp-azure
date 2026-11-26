# A conditional converts both arms to one type: true ? 1 : "a" is the string "1".
inputs = {
  region = get_env(jsonencode(true ? 1 : "a") == "1" ? "DEPLOY_REGION" : "ARM_CLIENT_SECRET")
}

variable "splunk_hec_token" {
  type      = string
  sensitive = true
}

variable "splunk_team_a_hec_token" {
  type      = string
  sensitive = true
}

# Several HEC tokens, all accepted for inbound data. mainKey is the token Grepr
# sends data to Splunk with.
resource "grepr_splunk_integration" "main" {
  name        = "production_splunk"
  splunk_host = "splunk.example.com"

  keys = {
    mainKey = var.splunk_hec_token
    team_a  = var.splunk_team_a_hec_token
  }
}

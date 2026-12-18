# Cloudflare Access (Zero Trust, free up to 50 users) in front of public apps that
# have no business being reachable anonymously. Login is by email one-time PIN.
# Nothing is created until access_allowed_emails is set (via fnox / TF_VAR_*), so
# allowed addresses never live in git.

variable "access_allowed_emails" {
  type        = list(string)
  default     = []
  sensitive   = true
  description = "Email addresses allowed through Cloudflare Access."
}

variable "access_protected_hosts" {
  type        = list(string)
  default     = ["shelfmark"]
  description = "Subdomains of the zone to put behind Cloudflare Access."
}

locals {
  access_enabled = length(nonsensitive(var.access_allowed_emails)) > 0
}

# If One-time PIN is already enabled in Zero Trust, import it instead:
#   tofu import 'cloudflare_zero_trust_access_identity_provider.otp[0]' 'accounts/<account_id>/<idp_id>'
resource "cloudflare_zero_trust_access_identity_provider" "otp" {
  count      = local.access_enabled ? 1 : 0
  account_id = data.cloudflare_account.account.id
  name       = "One-time PIN"
  type       = "onetimepin"
  config     = {}
}

resource "cloudflare_zero_trust_access_policy" "allowed_emails" {
  count            = local.access_enabled ? 1 : 0
  account_id       = data.cloudflare_account.account.id
  name             = "Allowed emails"
  decision         = "allow"
  session_duration = "720h"
  include          = [for e in nonsensitive(var.access_allowed_emails) : { email = { email = e } }]
}

resource "cloudflare_zero_trust_access_application" "protected" {
  for_each                  = local.access_enabled ? toset(var.access_protected_hosts) : toset([])
  account_id                = data.cloudflare_account.account.id
  name                      = each.value
  type                      = "self_hosted"
  session_duration          = "720h"
  app_launcher_visible      = false
  auto_redirect_to_identity = true
  allowed_idps              = [cloudflare_zero_trust_access_identity_provider.otp[0].id]
  destinations = [
    { type = "public", uri = "${each.value}.${cloudflare_zone.zebernst_dev.name}" }
  ]
  policies = [
    { id = cloudflare_zero_trust_access_policy.allowed_emails[0].id, precedence = 1 }
  ]
}

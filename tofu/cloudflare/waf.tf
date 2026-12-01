# WAF for everything published through the Cloudflare Tunnel (*.zebernst.dev).
# Written to fit the Free plan: managed ruleset, 5 custom rules, 1 rate limiting rule.

locals {

  # Machine clients (webhooks, S3, calendar feeds, status page) that must never get
  # an interactive challenge.
  waf_api_hosts = [
    "flux-webhook.${local.domain}",
    "konflate.${local.domain}",
    "fn.${local.domain}",
    "s3.${local.domain}",
    "status.${local.domain}",
    "kromgo.${local.domain}",
  ]
  waf_api_hosts_expr = join(" ", [for h in local.waf_api_hosts : "\"${h}\""])
}

variable "waf_allowed_countries" {
  type        = list(string)
  default     = []
  description = "ISO country codes allowed through without a managed challenge (e.g. [\"US\"]). Empty disables the geo rule."
}

# Cloudflare Free Managed Ruleset (high-impact, widely exploited CVEs).
resource "cloudflare_ruleset" "waf_managed" {
  kind    = "zone"
  name    = "default"
  phase   = "http_request_firewall_managed"
  zone_id = cloudflare_zone.zebernst_dev.id
  rules = [
    {
      action            = "execute"
      action_parameters = { id = "77454fe2d30c4220b5701f6fdfb893ba" }
      expression        = "true"
      description       = "Cloudflare Free Managed Ruleset"
      enabled           = true
    }
  ]
}

resource "cloudflare_ruleset" "waf_custom" {
  kind    = "zone"
  name    = "default"
  phase   = "http_request_firewall_custom"
  zone_id = cloudflare_zone.zebernst_dev.id
  rules = [
    {
      action      = "block"
      ref         = "block_exploit_probes"
      description = "Block common exploit and secret-file probes (nothing here serves PHP or dotfiles)"
      enabled     = true
      expression = join(" or ", [
        "(http.request.uri.path contains \"/.env\")",
        "(http.request.uri.path contains \"/.git/\")",
        "(http.request.uri.path contains \"/.aws/\")",
        "(http.request.uri.path contains \"/wp-admin\")",
        "(http.request.uri.path contains \"/wp-login\")",
        "(http.request.uri.path contains \"xmlrpc.php\")",
        "(http.request.uri.path contains \"/cgi-bin/\")",
        "(http.request.uri.path contains \"/phpmyadmin\")",
        "(ends_with(http.request.uri.path, \".php\") and http.host ne \"s3.${local.domain}\")",
      ])
    },
    {
      action      = "block"
      ref         = "block_internal_endpoints"
      description = "Block metrics, debug and admin endpoints that should never be public"
      enabled     = true
      expression = join(" or ", [
        "(starts_with(http.request.uri.path, \"/metrics\"))",
        "(starts_with(http.request.uri.path, \"/debug/pprof\"))",
        "(starts_with(http.request.uri.path, \"/actuator\"))",
        "(starts_with(http.request.uri.path, \"/server-status\"))",
      ])
    },
    {
      action      = "managed_challenge"
      ref         = "geo_challenge"
      description = "Challenge browser traffic from outside the allowed countries"
      enabled     = length(var.waf_allowed_countries) > 0
      expression = length(var.waf_allowed_countries) > 0 ? format(
        "(not ip.src.country in {%s}) and (not http.host in {%s}) and (not cf.client.bot)",
        join(" ", [for c in var.waf_allowed_countries : "\"${c}\""]),
        local.waf_api_hosts_expr,
      ) : "false"
    },
  ]
}

# Free plan allows one rate limiting rule (path-only expression, 10s period).
resource "cloudflare_ruleset" "rate_limit" {
  kind    = "zone"
  name    = "default"
  phase   = "http_ratelimit"
  zone_id = cloudflare_zone.zebernst_dev.id
  rules = [
    {
      action      = "block"
      ref         = "login_rate_limit"
      description = "Slow down credential stuffing against login endpoints"
      enabled     = true
      expression  = "(http.request.uri.path contains \"/login\") or (http.request.uri.path contains \"/auth\")"
      ratelimit = {
        characteristics     = ["cf.colo.id", "ip.src"]
        period              = 10
        requests_per_period = 20
        mitigation_timeout  = 10
      }
    }
  ]
}

resource "cloudflare_zone_setting" "min_tls_version" {
  zone_id    = cloudflare_zone.zebernst_dev.id
  setting_id = "min_tls_version"
  value      = "1.2"
}

resource "cloudflare_zone_setting" "always_use_https" {
  zone_id    = cloudflare_zone.zebernst_dev.id
  setting_id = "always_use_https"
  value      = "on"
}

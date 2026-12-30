target "_ci" {}

variable "APP" {
  default = "mcp-server-time"
}

variable "VERSION" {
  // renovate: datasource=pypi depName=mcp-server-time
  default = "2026.12.25"
}

group "default" {
  targets = ["image-local"]
}

target "image" {
  inherits = ["_ci"]
  args = {
    VERSION = "${VERSION}"
  }
}

target "image-local" {
  inherits = ["image"]
  output   = ["type=docker"]
  tags     = ["${APP}:${VERSION}"]
}

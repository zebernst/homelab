target "_ci" {}

variable "APP" {
  default = "claude-harness"
}

// kagent's version, published as the image tag.
variable "VERSION" {
  // renovate: datasource=docker depName=ghcr.io/kagent-dev/kagent/claude-harness
  default = "1.1.1"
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

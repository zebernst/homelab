target "_ci" {}

variable "APP" {
  default = "claude-harness"
}

// Bump with the kagent version, or add a suffix when the wrapper changes; published as the image tag.
variable "VERSION" {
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

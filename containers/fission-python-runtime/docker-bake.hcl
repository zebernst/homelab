target "_ci" {}

group "default" {
  targets = ["image"]
}

target "image" {
  inherits = ["_ci"]
}

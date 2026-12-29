data "acloud_nodepool" "workers" {
  organisation = "example-org"
  environment  = "production"
  cluster      = "orders"
  name         = "workers"
}

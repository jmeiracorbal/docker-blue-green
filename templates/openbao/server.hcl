disable_mlock = true
ui = false
api_addr = "https://127.0.0.1:8200"
cluster_addr = "https://127.0.0.1:8201"

storage "raft" {
  path = "/openbao/data"
  node_id = "bluegreen"
}

listener "tcp" {
  address = "0.0.0.0:8200"
  cluster_address = "0.0.0.0:8201"
  tls_cert_file = "/openbao/tls/server.pem"
  tls_key_file = "/openbao/tls/server-key.pem"
  tls_min_version = "tls12"
}

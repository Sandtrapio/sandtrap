variable "kubeconfig_path" {
  description = "K3s kubeconfig path on the dedicated Ubuntu host."
  type        = string
  default     = "/etc/rancher/k3s/k3s.yaml"
}

variable "platform_namespace" {
  type    = string
  default = "sandtrap-system"
}

variable "data_path" {
  description = "K3s local-path storage root protected by the existing host backup process."
  type        = string
  default     = "/var/lib/rancher/k3s/storage"
}

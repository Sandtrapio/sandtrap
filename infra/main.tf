resource "kubernetes_namespace_v1" "platform" {
  metadata { name = var.platform_namespace }
}

resource "helm_release" "cloudnative_pg" {
  name             = "cloudnative-pg"
  namespace        = kubernetes_namespace_v1.platform.metadata[0].name
  repository       = "https://cloudnative-pg.github.io/charts"
  chart            = "cloudnative-pg"
  version          = "0.28.2"
  create_namespace = false

  values = [yamlencode({
    config = {
      clusterWide = false
    }
  })]
}

resource "helm_release" "postgresql" {
  name             = "sandtrap-postgresql"
  namespace        = kubernetes_namespace_v1.platform.metadata[0].name
  repository       = "https://cloudnative-pg.github.io/charts"
  chart            = "cluster"
  version          = "0.6.1"
  create_namespace = false

  values = [yamlencode({
    type = "postgresql"
    mode = "standalone"

    fullnameOverride = "sandtrap-postgresql"

    version = {
      postgresql = "17"
    }

    cluster = {
      instances             = 1
      enablePDB             = false
      enableSuperuserAccess = true
      imageName             = "ghcr.io/cloudnative-pg/postgresql:17-standard-trixie@sha256:6b7e6a1267254902840efa9936bbeb0a398a79b5b9cb2e82218e4a92b602e97c"

      initdb = {
        database = "sandtrap_control"
        owner    = "sandtrap_migrator"
        secret = {
          name = "sandtrap-postgresql-migrator"
        }
      }

      roles = [
        {
          name            = "sandtrap_migrator"
          ensure          = "present"
          login           = true
          superuser       = false
          createdb        = false
          createrole      = false
          inherit         = true
          replication     = false
          bypassrls       = false
          connectionLimit = 2
          passwordSecret = {
            name = "sandtrap-postgresql-migrator"
          }
        },
        {
          name            = "sandtrap_controller"
          ensure          = "present"
          login           = true
          superuser       = false
          createdb        = false
          createrole      = false
          inherit         = true
          replication     = false
          bypassrls       = false
          connectionLimit = 20
          passwordSecret = {
            name = "sandtrap-postgresql-controller"
          }
        },
        {
          name            = "sandtrap_backup"
          ensure          = "present"
          login           = true
          superuser       = false
          createdb        = false
          createrole      = false
          inherit         = true
          replication     = false
          bypassrls       = false
          connectionLimit = 2
          passwordSecret = {
            name = "sandtrap-postgresql-backup"
          }
        }
      ]

      storage = {
        storageClass = "local-path"
        size         = "20Gi"
      }

      resources = {
        requests = {
          cpu    = "250m"
          memory = "512Mi"
        }
        limits = {
          cpu    = "1"
          memory = "2Gi"
        }
      }
    }

    backups = {
      enabled = false
    }
  })]

  depends_on = [helm_release.cloudnative_pg]
}

resource "helm_release" "argocd" {
  name             = "argocd"
  namespace        = "argocd"
  repository       = "https://argoproj.github.io/argo-helm"
  chart            = "argo-cd"
  version          = "7.7.11"
  create_namespace = true

  values = [yamlencode({
    fullnameOverride = "argocd"
    server = {
      service = {
        type         = "NodePort"
        nodePortHttp = 30080
      }
      extraArgs = ["--insecure"]
    }
    configs = {
      params = {
        "server.insecure" = true
      }
    }
  })]
}

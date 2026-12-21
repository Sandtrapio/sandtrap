package image

const (
	DefaultRepository    = "ghcr.io/sandtrapio/sandtrap-controller"
	DefaultTag           = "0.1.0"
	defaultNamespace     = "sandtrap-system"
	defaultTimeout       = "2m"
	defaultDesktopDocker = "/mnt/c/Program Files/Docker/Docker/resources/bin/docker.exe"
	valuesPath           = "deploy/charts/sandtrap-controller/values.yaml"
)

// DefaultImage returns the default controller image reference.
func DefaultImage() string {
	return DefaultRepository + ":" + DefaultTag
}

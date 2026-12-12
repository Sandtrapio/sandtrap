package controllerclient

import (
	"os"
	"os/user"
)

// DefaultURL is the controller address the runbook port-forwards to.
const DefaultURL = "http://127.0.0.1:8080"

// LocalActor derives the actor ID from the local OS user.
func LocalActor() string {
	current, err := user.Current()
	if err == nil && current.Username != "" {
		return current.Username
	}
	return "unknown-local-user"
}

// ResolveURL returns flagValue, else SANDTRAP_CONTROLLER_URL, else DefaultURL.
func ResolveURL(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	if env := os.Getenv("SANDTRAP_CONTROLLER_URL"); env != "" {
		return env
	}
	return DefaultURL
}

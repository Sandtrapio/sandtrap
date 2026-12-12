package controllerclient

import "testing"

func TestResolveURLPrecedence(t *testing.T) {
	t.Setenv("SANDTRAP_CONTROLLER_URL", "")
	if got := ResolveURL(""); got != DefaultURL {
		t.Fatalf("default = %q", got)
	}
	t.Setenv("SANDTRAP_CONTROLLER_URL", "http://env:1")
	if got := ResolveURL(""); got != "http://env:1" {
		t.Fatalf("env = %q", got)
	}
	if got := ResolveURL("http://flag:2"); got != "http://flag:2" {
		t.Fatalf("flag = %q", got)
	}
}

func TestLocalActorIsNotEmpty(t *testing.T) {
	if LocalActor() == "" {
		t.Fatal("actor is empty")
	}
}

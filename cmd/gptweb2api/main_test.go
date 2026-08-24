package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExpandHomeLeavesAbsolutePath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	if got := expandHome(path); got != path {
		t.Fatalf("got %q want %q", got, path)
	}
}

func TestExpandHomeExpandsTilde(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	want := filepath.Join(home, "auth.json")
	if got := expandHome("~/auth.json"); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestAuthSourcePrecedence(t *testing.T) {
	tests := []struct {
		name        string
		accessToken string
		oauthFile   string
		cookie      string
		want        string
	}{
		{name: "none", want: "none"},
		{name: "cookie", cookie: "session=value", want: "cookie"},
		{name: "oauth file", oauthFile: "auth.json", cookie: "session=value", want: "oauth-file"},
		{name: "oauth env", accessToken: "token", oauthFile: "auth.json", cookie: "session=value", want: "oauth-env"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := authSource(tc.accessToken, tc.oauthFile, tc.cookie); got != tc.want {
				t.Fatalf("got=%q want=%q", got, tc.want)
			}
		})
	}
}

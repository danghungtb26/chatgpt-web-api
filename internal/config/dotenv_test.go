package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadEnvFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("# local\nGPTWEB_TEST_A=one\nGPTWEB_TEST_B=\"two words\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GPTWEB_TEST_A", "parent")
	os.Unsetenv("GPTWEB_TEST_B")
	t.Cleanup(func() { os.Unsetenv("GPTWEB_TEST_B") })
	if err := LoadEnvFile(path, true); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("GPTWEB_TEST_A"); got != "parent" {
		t.Fatalf("parent environment overwritten: %q", got)
	}
	if got := os.Getenv("GPTWEB_TEST_B"); got != "two words" {
		t.Fatalf("quoted value=%q", got)
	}
}

func TestLoadEnvFileOptionalMissing(t *testing.T) {
	if err := LoadEnvFile(filepath.Join(t.TempDir(), "missing"), false); err != nil {
		t.Fatal(err)
	}
}

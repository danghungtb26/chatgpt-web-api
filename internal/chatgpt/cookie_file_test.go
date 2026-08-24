package chatgpt

import "testing"

func TestParseCookieFileBrowserExport(t *testing.T) {
	raw := []byte(`[{"domain":".chatgpt.com","name":"session","value":"abc"},{"domain":"example.com","name":"other","value":"no"}]`)
	got, err := ParseCookieFile(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got != "session=abc" {
		t.Fatalf("got %q", got)
	}
}

func TestParseCookieFilePlain(t *testing.T) {
	got, err := ParseCookieFile([]byte("Cookie: session=abc"))
	if err != nil || got != "Cookie: session=abc" {
		t.Fatalf("got=%q err=%v", got, err)
	}
}

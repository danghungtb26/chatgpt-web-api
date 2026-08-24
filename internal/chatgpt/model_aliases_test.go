package chatgpt

import "testing"

func TestResolveWebModelSlugAcceptsPublicAndNativeIDs(t *testing.T) {
	cases := map[string]string{
		"gpt-5.6":          "gpt-5.6-sol-wm",
		"gpt-5-6":          "gpt-5-6",
		"gpt-5-6-sol-wm":   "gpt-5-6-sol-wm",
		"gpt-5.6-thinking": "gpt-5-6-thinking",
		"gpt-5-6-thinking": "gpt-5-6-thinking",
		"gpt-5.5":          "gpt-5-5",
		"o3":               "o3",
		"future-model":     "future-model",
	}
	for in, want := range cases {
		if got := resolveWebModelSlug(in); got != want {
			t.Fatalf("resolveWebModelSlug(%q)=%q want %q", in, got, want)
		}
	}
}

func TestPublicModelIDMapsKnownWebSlugsBackToFriendlyIDs(t *testing.T) {
	if got := publicModelID("gpt-5.6-sol-wm"); got != "gpt-5.6" {
		t.Fatalf("got %q", got)
	}
	if got := publicModelID("gpt-5-6"); got != "gpt-5-6" {
		t.Fatalf("generic Web router should remain explicit, got %q", got)
	}
	if got := publicModelID("gpt-5-6-pro"); got != "gpt-5.6-pro" {
		t.Fatalf("got %q", got)
	}
	if got := publicModelID("unknown-slug"); got != "unknown-slug" {
		t.Fatalf("got %q", got)
	}
}

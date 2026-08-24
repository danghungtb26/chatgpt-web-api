package chatgpt

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestParseModelCatalogFiltersUnavailableAndDeduplicates(t *testing.T) {
	models, err := parseModelCatalog([]byte(`{"models":[
		{"slug":"gpt-5.6-sol-wm","title":"GPT-5.6 Sol"},
		{"slug":"gpt-5-6-pro","title":"GPT-5.6 Pro"},
		{"id":"gpt-5-6-thinking","display_name":"GPT-5.6 Thinking"},
		{"slug":"hidden","title":"Hidden","hidden":true},
		{"slug":"off","title":"Off","enabled":false},
		{"slug":"gpt-5-6-pro","title":"Duplicate"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 3 {
		t.Fatalf("models=%#v", models)
	}
	if models[0].ID != "gpt-5.6" || models[1].ID != "gpt-5.6-pro" || models[2].ID != "gpt-5.6-thinking" {
		t.Fatalf("models=%#v", models)
	}
}

func TestModelsUsesOAuthAndCachesCatalog(t *testing.T) {
	calls := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/backend-api/models" {
			http.NotFound(w, r)
			return
		}
		calls++
		if got := r.Header.Get("Authorization"); got != "Bearer oauth-access" {
			t.Fatalf("authorization=%q", got)
		}
		if got := r.Header.Get("ChatGPT-Account-ID"); got != "acct-123" {
			t.Fatalf("account=%q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[{"slug":"gpt-5-6-pro","title":"GPT-5.6 Pro"}]}`))
	}))
	defer ts.Close()

	c := New(Config{BaseURL: ts.URL, AccessToken: "oauth-access", AccountID: "acct-123", Timeout: 5 * time.Second})
	for i := 0; i < 2; i++ {
		models, err := c.Models(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(models) != 1 || models[0].ID != "gpt-5.6-pro" {
			t.Fatalf("models=%#v", models)
		}
	}
	if calls != 1 {
		t.Fatalf("catalog calls=%d", calls)
	}
}

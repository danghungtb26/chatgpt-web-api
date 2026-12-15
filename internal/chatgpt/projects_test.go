package chatgpt

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProjectsUsesConfiguredAccountAndPaginates(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/backend-api/gizmos/snorlax/sidebar" || r.Header.Get("Authorization") != "Bearer access" || r.Header.Get("ChatGPT-Account-ID") != "account" {
			t.Error("incorrect upstream request")
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("cursor") == "" {
			_, _ = w.Write([]byte(`{"items":[{"gizmo":{"gizmo":{"id":"g-p-first","display":{"name":"First"}}}}],"cursor":"next"}`))
			return
		}
		if r.URL.Query().Get("cursor") != "next" {
			t.Error("wrong cursor")
		}
		_, _ = w.Write([]byte(`{"items":[{"gizmo":{"gizmo":{"id":"g-p-second","display":{"name":"Second"}}}}],"cursor":null}`))
	}))
	defer server.Close()
	c := New(Config{BaseURL: server.URL, AccessToken: "access", AccountID: "account"})
	projects, err := c.Projects(context.Background())
	if err != nil || len(projects) != 2 || projects[1].ID != "g-p-second" {
		t.Fatalf("projects=%+v err=%v", projects, err)
	}
}

func TestProjectConversationVerifiedBeforeOutput(t *testing.T) {
	for _, actual := range []string{"g-p-expected", "g-p-other"} {
		t.Run(actual, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/backend-api/f/conversation":
					var body map[string]any
					if json.NewDecoder(r.Body).Decode(&body) != nil || body["gizmo_id"] != "g-p-expected" || body["conversation_mode"].(map[string]any)["kind"] != "gizmo_interaction" {
						t.Error("missing project ID")
					}
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "data: {\"p\":\"\",\"o\":\"add\",\"v\":{\"message\":{\"id\":\"assistant-1\",\"author\":{\"role\":\"assistant\"},\"content\":{\"parts\":[\"ok\"]},\"status\":\"finished_successfully\"},\"conversation_id\":\"conv-web\"}}\n\ndata: [DONE]\n\n")
				case "/backend-api/conversation/conv-web":
					_ = json.NewEncoder(w).Encode(map[string]string{"conversation_id": "conv-web", "gizmo_id": actual})
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			c := New(Config{BaseURL: server.URL, AccessToken: "access"})
			got := ""
			err := c.Stream(context.Background(), Request{ProjectID: "g-p-expected", ConversationID: "conv-web", ParentMessageID: "parent", Turns: []Turn{{Role: "user", Text: "hi"}}}, func(e Event) error { got += e.Text; return nil })
			if actual == "g-p-expected" && (err != nil || got != "ok") {
				t.Fatalf("err=%v text=%q", err, got)
			}
			if actual != "g-p-expected" && (err == nil || got != "") {
				t.Fatalf("unverified output: err=%v text=%q", err, got)
			}
		})
	}
}

func TestFreshProjectConversationUsesGizmoInteraction(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/backend-api/f/conversation":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			mode, ok := body["conversation_mode"].(map[string]any)
			if !ok || mode["kind"] != "gizmo_interaction" || mode["gizmo_id"] != "g-p-expected" || body["gizmo_id"] != "g-p-expected" {
				t.Errorf("incorrect project mode: %+v", mode)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"p\":\"\",\"o\":\"add\",\"v\":{\"message\":{\"id\":\"assistant-1\",\"author\":{\"role\":\"assistant\"},\"content\":{\"parts\":[\"ok\"]},\"status\":\"finished_successfully\"},\"conversation_id\":\"conv-web\"}}\n\ndata: [DONE]\n\n")
		case "/backend-api/conversation/conv-web":
			_ = json.NewEncoder(w).Encode(map[string]string{"conversation_id": "conv-web", "gizmo_id": "g-p-expected"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	c := New(Config{BaseURL: server.URL, AccessToken: "access"})
	if err := c.Stream(context.Background(), Request{ProjectID: "g-p-expected", Turns: []Turn{{Role: "user", Text: "hi"}}}, func(Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
}

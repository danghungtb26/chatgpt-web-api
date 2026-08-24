package openai

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestResponsesRetrieveAndDeleteStoredResponse(t *testing.T) {
	store, err := NewResponseContinuationStore("")
	if err != nil {
		t.Fatal(err)
	}
	h := Handler{Backend: &captureResponsesBackend{}, ResponseContinuations: store}.Routes()

	createdRecorder := httptest.NewRecorder()
	h.ServeHTTP(createdRecorder, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"auto","input":"hi","store":true}`)))
	if createdRecorder.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", createdRecorder.Code, createdRecorder.Body.String())
	}
	var created ResponsesResponse
	if err := json.Unmarshal(createdRecorder.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	retrievedRecorder := httptest.NewRecorder()
	h.ServeHTTP(retrievedRecorder, httptest.NewRequest(http.MethodGet, "/v1/responses/"+created.ID, nil))
	if retrievedRecorder.Code != http.StatusOK {
		t.Fatalf("retrieve status=%d body=%s", retrievedRecorder.Code, retrievedRecorder.Body.String())
	}
	var retrieved ResponsesResponse
	if err := json.Unmarshal(retrievedRecorder.Body.Bytes(), &retrieved); err != nil {
		t.Fatal(err)
	}
	if retrieved.ID != created.ID || retrieved.Output[0].Content[0].Text != "hello world" {
		t.Fatalf("retrieved=%#v", retrieved)
	}

	deletedRecorder := httptest.NewRecorder()
	h.ServeHTTP(deletedRecorder, httptest.NewRequest(http.MethodDelete, "/v1/responses/"+created.ID, nil))
	if deletedRecorder.Code != http.StatusOK || !strings.Contains(deletedRecorder.Body.String(), `"deleted":true`) {
		t.Fatalf("delete status=%d body=%s", deletedRecorder.Code, deletedRecorder.Body.String())
	}

	missingRecorder := httptest.NewRecorder()
	h.ServeHTTP(missingRecorder, httptest.NewRequest(http.MethodGet, "/v1/responses/"+created.ID, nil))
	if missingRecorder.Code != http.StatusNotFound || !strings.Contains(missingRecorder.Body.String(), "response_not_found") {
		t.Fatalf("missing status=%d body=%s", missingRecorder.Code, missingRecorder.Body.String())
	}
}

func TestResponsesStoreFalseKeepsContinuationWithoutRetrieval(t *testing.T) {
	store, err := NewResponseContinuationStore("")
	if err != nil {
		t.Fatal(err)
	}
	h := Handler{Backend: &captureResponsesBackend{}, ResponseContinuations: store}.Routes()
	recorder := httptest.NewRecorder()
	h.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"auto","input":"hi","store":false}`)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var created ResponsesResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.Get(created.ID); !ok {
		t.Fatal("store=false should retain the private continuation mapping")
	}
	if _, ok := store.GetResponse(created.ID); ok {
		t.Fatal("store=false must not retain the response body")
	}
}

func TestResponsesListInputItemsPagination(t *testing.T) {
	store, err := NewResponseContinuationStore("")
	if err != nil {
		t.Fatal(err)
	}
	h := Handler{Backend: &captureResponsesBackend{}, ResponseContinuations: store}.Routes()
	createdRecorder := httptest.NewRecorder()
	h.ServeHTTP(createdRecorder, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"auto","instructions":"be concise","input":"question"}`)))
	if createdRecorder.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", createdRecorder.Code, createdRecorder.Body.String())
	}
	var created ResponsesResponse
	if err := json.Unmarshal(createdRecorder.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	firstPageRecorder := httptest.NewRecorder()
	h.ServeHTTP(firstPageRecorder, httptest.NewRequest(http.MethodGet, "/v1/responses/"+created.ID+"/input_items?order=asc&limit=1", nil))
	if firstPageRecorder.Code != http.StatusOK {
		t.Fatalf("first page status=%d body=%s", firstPageRecorder.Code, firstPageRecorder.Body.String())
	}
	var firstPage ResponsesInputItemList
	if err := json.Unmarshal(firstPageRecorder.Body.Bytes(), &firstPage); err != nil {
		t.Fatal(err)
	}
	if len(firstPage.Data) != 1 || firstPage.Data[0].Role != "system" || !firstPage.HasMore || firstPage.LastID == nil {
		t.Fatalf("first page=%#v", firstPage)
	}
	detailRecorder := httptest.NewRecorder()
	detailPath := "/v1/responses/" + created.ID + "/input_items/" + firstPage.Data[0].ID
	h.ServeHTTP(detailRecorder, httptest.NewRequest(http.MethodGet, detailPath, nil))
	if detailRecorder.Code != http.StatusOK {
		t.Fatalf("detail status=%d body=%s", detailRecorder.Code, detailRecorder.Body.String())
	}
	var detail ResponsesInputItem
	if err := json.Unmarshal(detailRecorder.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.ID != firstPage.Data[0].ID || detail.Role != "system" {
		t.Fatalf("detail=%#v", detail)
	}

	secondPageRecorder := httptest.NewRecorder()
	h.ServeHTTP(secondPageRecorder, httptest.NewRequest(http.MethodGet, "/v1/responses/"+created.ID+"/input_items?order=asc&limit=1&after="+*firstPage.LastID, nil))
	if secondPageRecorder.Code != http.StatusOK {
		t.Fatalf("second page status=%d body=%s", secondPageRecorder.Code, secondPageRecorder.Body.String())
	}
	var secondPage ResponsesInputItemList
	if err := json.Unmarshal(secondPageRecorder.Body.Bytes(), &secondPage); err != nil {
		t.Fatal(err)
	}
	if len(secondPage.Data) != 1 || secondPage.Data[0].Role != "user" || secondPage.Data[0].Content[0].Text != "question" || secondPage.HasMore {
		t.Fatalf("second page=%#v", secondPage)
	}
}

func TestResponsesRetrieveInputItemErrors(t *testing.T) {
	store, err := NewResponseContinuationStore("")
	if err != nil {
		t.Fatal(err)
	}
	h := Handler{Backend: &captureResponsesBackend{}, ResponseContinuations: store}.Routes()
	missingResponse := httptest.NewRecorder()
	h.ServeHTTP(missingResponse, httptest.NewRequest(http.MethodGet, "/v1/responses/resp_missing/input_items/msg_missing", nil))
	if missingResponse.Code != http.StatusNotFound || !strings.Contains(missingResponse.Body.String(), "response_not_found") {
		t.Fatalf("missing response status=%d body=%s", missingResponse.Code, missingResponse.Body.String())
	}

	createdRecorder := httptest.NewRecorder()
	h.ServeHTTP(createdRecorder, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"auto","input":"hi"}`)))
	var created ResponsesResponse
	if err := json.Unmarshal(createdRecorder.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	missingItem := httptest.NewRecorder()
	h.ServeHTTP(missingItem, httptest.NewRequest(http.MethodGet, "/v1/responses/"+created.ID+"/input_items/msg_missing", nil))
	if missingItem.Code != http.StatusNotFound || !strings.Contains(missingItem.Body.String(), "input_item_not_found") {
		t.Fatalf("missing item status=%d body=%s", missingItem.Code, missingItem.Body.String())
	}
}

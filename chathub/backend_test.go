package main

import (
 "context"
 "encoding/json"
 "net/http"
 "net/http/httptest"
 "strings"
 "testing"
)
func TestHTTPBackend(t *testing.T){
 calls:=0
 var meta map[string]string
 s:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
  calls++
  if r.Header.Get("Authorization")!="Bearer backend-key"{t.Error("missing auth")}
  w.Header().Set("Content-Type","application/json")
  switch r.Method+" "+r.URL.Path{
  case "POST /v1/conversations":
   var p struct{Metadata map[string]string `json:"metadata"`}
   if json.NewDecoder(r.Body).Decode(&p)!=nil{t.Error("invalid request")}
   meta=p.Metadata
   _=json.NewEncoder(w).Encode(conversation{ID:"conv_fixture",Metadata:meta})
  case "GET /v1/conversations/conv_fixture":
   _=json.NewEncoder(w).Encode(conversation{ID:"conv_fixture",Metadata:meta})
  case "POST /v1/responses":
   var p struct{Conversation,Model,Input string}
   if json.NewDecoder(r.Body).Decode(&p)!=nil||p.Conversation!="conv_fixture"||p.Model!="fixture-model"||p.Input!="question"{t.Error("wrong response input")}
   _,_=w.Write([]byte(`{"id":"resp_1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer"}]}]}`))
  default:w.WriteHeader(404)
  }
 }))
 defer s.Close()
 b,e:=newHTTPBackend(s.URL+"/v1","backend-key","fixture-model");if e!=nil{t.Fatal(e)}
 ctx:=context.Background()
 id,e:=b.Create(ctx,"scope","binding");if e!=nil||id!="conv_fixture"{t.Fatalf("create: %s %v",id,e)}
 answer,e:=b.Ask(ctx,id,"scope","binding","question","","");if e!=nil||answer!="answer"{t.Fatalf("ask: %s %v",answer,e)}
 if _,e=b.Ask(ctx,id,"scope","wrong","question","","");e==nil{t.Fatal("wrong binding accepted")}
 if calls!=4{t.Fatalf("expected no generation for wrong binding, got %d calls",calls)}
}
func TestBackendRejectsUnsafeURL(t *testing.T){
 for _,u:=range []string{"http://example.com/v1","https://user:secret@example.com/v1","https://example.com/v1?token=secret","ftp://localhost/v1"}{
  _,e:=newHTTPBackend(u,"test-key","test-model");if e==nil||strings.Contains(e.Error(),"secret"){t.Fatal("invalid URL accepted or secret leaked")}
 }
}
func TestBackendForwardsModelAndHighEffort(t *testing.T){
 s:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
  w.Header().Set("Content-Type","application/json")
  if r.Method=="GET"{_ = json.NewEncoder(w).Encode(conversation{ID:"conv_test",Metadata:map[string]string{"chathub_binding":"binding"}});return}
  var p struct{Model string `json:"model"`; Reasoning struct{Effort string `json:"effort"`} `json:"reasoning"`}
  if json.NewDecoder(r.Body).Decode(&p)!=nil||p.Model!="gpt-6.2-sol"||p.Reasoning.Effort!="high"{t.Error("model or effort missing")}
  _,_=w.Write([]byte(`{"id":"resp_1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer"}]}]}`))
 }));defer s.Close()
 b,e:=newHTTPBackend(s.URL,"key","auto");if e!=nil{t.Fatal(e)}
 if _,e=b.Ask(context.Background(),"conv_test","","binding","hi","gpt-6.2-sol","high");e!=nil{t.Fatal(e)}
}
func TestBackendDefaultsModelAndHighEffort(t *testing.T){
 s:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
  w.Header().Set("Content-Type","application/json")
  if r.Method=="GET"{_ = json.NewEncoder(w).Encode(conversation{ID:"conv_test",Metadata:map[string]string{"chathub_binding":"binding"}});return}
  var p struct{Model string `json:"model"`; Reasoning struct{Effort string `json:"effort"`} `json:"reasoning"`}
  if json.NewDecoder(r.Body).Decode(&p)!=nil||p.Model!="gpt-6-2-thinking"||p.Reasoning.Effort!="high"{t.Errorf("default model or effort missing: %+v",p)}
  _,_=w.Write([]byte(`{"id":"resp_1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer"}]}]}`))
 }));defer s.Close()
 b,e:=newHTTPBackend(s.URL,"key","gpt-6-2-thinking");if e!=nil{t.Fatal(e)}
 if _,e=b.Ask(context.Background(),"conv_test","","binding","hi","","");e!=nil{t.Fatal(e)}
}
func TestBackendStopsOnDenial(t *testing.T){
 calls:=0
 s:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){calls++;w.WriteHeader(403)}))
 defer s.Close()
 b,e:=newHTTPBackend(s.URL,"test-key","test-model");if e!=nil{t.Fatal(e)}
 if _,e=b.Create(context.Background(),"scope","binding");e==nil||calls!=1{t.Fatal("denial retried or ignored")}
}

func TestBackendWithoutProject(t *testing.T){
 var meta map[string]string
 s:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
  w.Header().Set("Content-Type","application/json")
  switch r.Method+" "+r.URL.Path{
  case "POST /conversations":
   var p struct{Metadata map[string]string `json:"metadata"`}
   if json.NewDecoder(r.Body).Decode(&p)!=nil{t.Error("invalid request")}
   meta=p.Metadata
   if _,ok:=meta["chathub_scope"];ok{t.Error("project scope must be omitted")}
   if meta["chathub_binding"]!="binding"{t.Error("binding missing")}
   _=json.NewEncoder(w).Encode(conversation{ID:"conv_fixture",Metadata:meta})
  case "GET /conversations/conv_fixture":
   _=json.NewEncoder(w).Encode(conversation{ID:"conv_fixture",Metadata:meta})
  case "POST /responses":
   _,_=w.Write([]byte(`{"id":"resp_1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer"}]}]}`))
  default:w.WriteHeader(404)
  }
 }))
 defer s.Close()
 b,e:=newHTTPBackend(s.URL,"test-key","test-model");if e!=nil{t.Fatal(e)}
 id,e:=b.Create(context.Background(),"","binding");if e!=nil{t.Fatal(e)}
 answer,e:=b.Ask(context.Background(),id,"","binding","question","","");if e!=nil||answer!="answer"{t.Fatalf("ask: %s %v",answer,e)}
 if _,e=b.Ask(context.Background(),id,"wrong","binding","question","","");e==nil{t.Fatal("wrong scope accepted")}
}

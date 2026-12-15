package main

import (
 "context"
 "crypto/subtle"
 "encoding/json"
 "errors"
 "io"
 "log"
 "net/http"
 "os"
 "os/signal"
 "strings"
 "syscall"
 "time"
)

func writeJSON(w http.ResponseWriter,status int,v any){
 w.Header().Set("Content-Type","application/json")
 w.Header().Set("Cache-Control","no-store")
 w.WriteHeader(status);_ =json.NewEncoder(w).Encode(v)
}
func decodeBody(w http.ResponseWriter,r *http.Request,v any)bool{
 d:=json.NewDecoder(http.MaxBytesReader(w,r.Body,1<<20));d.DisallowUnknownFields()
 return d.Decode(v)==nil&&d.Decode(new(any))==io.EOF
}
func safeError(e error)string{
 for _,v:=range []error{errInvalid,errNotMapped,errConflict,errPending,errProjectNotFound,errProjectAmbiguous,errUpstream,context.DeadlineExceeded,context.Canceled}{if errors.Is(e,v){return v.Error()}}
 return "INTERNAL_ERROR"
}
func routerError(w http.ResponseWriter,e error){
 status:=500
 switch{case errors.Is(e,errInvalid):status=400;case errors.Is(e,errNotMapped)||errors.Is(e,errProjectNotFound):status=404;case errors.Is(e,errConflict)||errors.Is(e,errPending)||errors.Is(e,errProjectAmbiguous):status=409;case errors.Is(e,errUpstream):status=502;case errors.Is(e,context.DeadlineExceeded):status=504}
 writeJSON(w,status,map[string]string{"error":safeError(e)})
}
func routes(r *Router,key string)http.Handler{
 mux:=http.NewServeMux()
 mux.HandleFunc("GET /healthz",func(w http.ResponseWriter,_ *http.Request){writeJSON(w,200,map[string]bool{"ok":true})})
 protect:=func(fn http.HandlerFunc)http.HandlerFunc{return func(w http.ResponseWriter,req *http.Request){
  if req.Header.Get("Origin")!=""{writeJSON(w,403,map[string]string{"error":"origin not allowed"});return}
  if key==""||subtle.ConstantTimeCompare([]byte(req.Header.Get("Authorization")),[]byte("Bearer "+key))!=1{writeJSON(w,401,map[string]string{"error":"unauthorized"});return}
  ctx,cancel:=context.WithTimeout(req.Context(),25*time.Minute);defer cancel()
  fn(w,req.WithContext(ctx))
 }}
 mux.HandleFunc("GET /api/v1/projects",protect(func(w http.ResponseWriter,q *http.Request){v,e:=r.projects(q.Context());if e!=nil{routerError(w,e);return};writeJSON(w,200,v)}))
 mux.HandleFunc("PUT /api/v1/projects",protect(func(w http.ResponseWriter,q *http.Request){var p Project;if !decodeBody(w,q,&p){routerError(w,errInvalid);return};v,e:=r.putProject(q.Context(),p);if e!=nil{routerError(w,e);return};writeJSON(w,200,v)}))
 mux.HandleFunc("GET /api/v1/repository-mappings",protect(func(w http.ResponseWriter,q *http.Request){v,e:=r.repositories(q.Context());if e!=nil{routerError(w,e);return};writeJSON(w,200,v)}))
 mux.HandleFunc("PUT /api/v1/repository-mappings",protect(func(w http.ResponseWriter,q *http.Request){var m RepositoryMapping;if !decodeBody(w,q,&m){routerError(w,errInvalid);return};v,e:=r.putRepository(q.Context(),m);if e!=nil{routerError(w,e);return};writeJSON(w,200,v)}))
 mux.HandleFunc("DELETE /api/v1/repository-mappings",protect(func(w http.ResponseWriter,q *http.Request){if e:=r.deleteRepository(q.Context(),q.URL.Query().Get("repository"));e!=nil{routerError(w,e);return};w.WriteHeader(204)}))
 mux.HandleFunc("GET /api/v1/conversation-mappings",protect(func(w http.ResponseWriter,q *http.Request){v,e:=r.mappings(q.Context());if e!=nil{routerError(w,e);return};writeJSON(w,200,v)}))
 mux.HandleFunc("POST /api/v1/ask",protect(func(w http.ResponseWriter,q *http.Request){var a AskRequest;if !decodeBody(w,q,&a){routerError(w,errInvalid);return};v,e:=r.Ask(q.Context(),a);if e!=nil{routerError(w,e);return};writeJSON(w,200,v)}))
 mux.HandleFunc("/mcp",protect(func(w http.ResponseWriter,q *http.Request){serveMCP(w,q,r)}))
 return mux
}
func env(name,fallback string)string{if s:=os.Getenv(name);s!=""{return s};return fallback}
func main(){
 key:=os.Getenv("CHATHUB_API_KEY")
 if len(strings.TrimSpace(key))<32||strings.ContainsAny(key,"\r\n"){log.Fatal("CHATHUB_API_KEY must contain at least 32 characters")}
 b,e:=newHTTPBackend(os.Getenv("CHATHUB_BACKEND_URL"),os.Getenv("CHATHUB_BACKEND_KEY"),os.Getenv("CHATHUB_MODEL"));if e!=nil{log.Fatal(e)}
 if key==b.key{log.Fatal("use separate gateway and backend keys")}
 r,e:=openRouter(env("CHATHUB_DB_PATH","chathub.db"),b);if e!=nil{log.Fatal("could not open mapping database")};defer r.db.Close()
 srv:=&http.Server{Addr:env("CHATHUB_LISTEN","127.0.0.1:8080"),Handler:routes(r,key),ReadHeaderTimeout:5*time.Second,ReadTimeout:15*time.Second,WriteTimeout:26*time.Minute,IdleTimeout:30*time.Second}
 ctx,stop:=signal.NotifyContext(context.Background(),os.Interrupt,syscall.SIGTERM);defer stop()
 done:=make(chan error,1);go func(){done<-srv.ListenAndServe()}()
 select{case e:=<-done:if !errors.Is(e,http.ErrServerClosed){log.Fatal("server failed")}
 case <-ctx.Done():shutdown,cancel:=context.WithTimeout(context.Background(),20*time.Second);defer cancel();if srv.Shutdown(shutdown)!=nil{_ =srv.Close()}}
}

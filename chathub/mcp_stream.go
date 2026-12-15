package main

import (
 "context"
 "encoding/json"
 "fmt"
 "net/http"
 "time"
)

type askOutcome struct { value AskResult; err error }
func toolResult(v AskResult,e error) any {
 if e!=nil{return map[string]any{"isError":true,"content":[]any{map[string]string{"type":"text","text":safeError(e)}}}}
 metadata,_:=json.Marshal(v.Mapping)
 return map[string]any{"content":[]any{map[string]string{"type":"text","text":string(metadata)},map[string]string{"type":"text","text":v.Message}},"isError":false}
}
// Only the handler goroutine writes to the stream. The provider receives cancellation
// on disconnect. Heartbeats are SSE comments, not partial tool results.
func streamTool(w http.ResponseWriter,r *http.Request,id json.RawMessage,interval time.Duration,ask func(context.Context)(AskResult,error)){
 f,ok:=w.(http.Flusher)
 if !ok {writeJSON(w,500,map[string]string{"error":"streaming unavailable"});return}
 ctx,cancel:=context.WithCancel(r.Context());defer cancel()
 w.Header().Set("Content-Type","text/event-stream")
 w.Header().Set("Cache-Control","no-cache, no-store, no-transform")
 w.Header().Set("X-Accel-Buffering","no")
 w.WriteHeader(200)
 heartbeat:=func()bool{if _,e:=fmt.Fprint(w,": heartbeat\n\n");e!=nil{return false};f.Flush();return true}
 if !heartbeat(){return}
 done:=make(chan askOutcome,1)
 go func(){v,e:=ask(ctx);done<-askOutcome{v,e}}()
 ticker:=time.NewTicker(interval);defer ticker.Stop()
 for {
  select {
  case <-ctx.Done():return
  case <-ticker.C:if !heartbeat(){return}
  case out:=<-done:
   data,e:=json.Marshal(map[string]any{"jsonrpc":"2.0","id":id,"result":toolResult(out.value,out.err)})
   if e!=nil{return}
   if _,e=fmt.Fprintf(w,"event: message\ndata: %s\n\n",data);e==nil{f.Flush()}
   return
  }
 }
}

package main

import (
 "context"
 "encoding/json"
 "io"
 "mime"
 "strconv"
 "net/http"
 "strings"
 "time"
)

type rpcRequest struct{
 JSONRPC string `json:"jsonrpc"`
 ID json.RawMessage `json:"id,omitempty"`
 Method string `json:"method"`
 Params json.RawMessage `json:"params,omitempty"`
}
func serveMCP(w http.ResponseWriter,r *http.Request,router *Router){
 // Local stateless Streamable HTTP subset: POST JSON or SSE responses; no server-initiated events.
 // Validate Origin to prevent browser DNS rebinding.
 if origin:=r.Header.Get("Origin");origin!=""&&origin!="http://"+r.Host&&origin!="https://"+r.Host{w.WriteHeader(403);return}
 if r.Method!=http.MethodPost{w.Header().Set("Allow","POST");w.WriteHeader(405);return}
 var q rpcRequest
 if !decodeBody(w,r,&q)||q.JSONRPC!="2.0"||q.Method==""{writeJSON(w,400,map[string]any{"jsonrpc":"2.0","id":nil,"error":map[string]any{"code":-32600,"message":"Invalid request"}});return}
 reply:=func(result any){writeJSON(w,200,map[string]any{"jsonrpc":"2.0","id":q.ID,"result":result})}
 fail:=func(code int,msg string){writeJSON(w,200,map[string]any{"jsonrpc":"2.0","id":q.ID,"error":map[string]any{"code":code,"message":msg}})}
 if len(q.ID)==0{if q.Method=="notifications/initialized"||q.Method=="notifications/cancelled"{w.WriteHeader(202);return};w.WriteHeader(400);return}
 switch q.Method{
 case "initialize":
  var p struct{ProtocolVersion string `json:"protocolVersion"`}
  if json.Unmarshal(q.Params,&p)!=nil{fail(-32602,"Invalid params");return}
  version:="2025-03-26";if p.ProtocolVersion=="2025-06-18"||p.ProtocolVersion=="2025-11-25"{version=p.ProtocolVersion}
  reply(map[string]any{"protocolVersion":version,"capabilities":map[string]any{"tools":map[string]any{}},"serverInfo":map[string]string{"name":"chathub","version":"0.1.0"}})
 case "ping":reply(map[string]any{})
 case "tools/list":
  props:=map[string]any{"repository":map[string]any{"type":"string","description":"GitHub owner/repo"},"issue_id":map[string]any{"type":"integer","minimum":1},"pr_id":map[string]any{"type":"integer","minimum":1},"message":map[string]any{"type":"string","description":"Prompt; never include secrets"}}
  props["model"]=map[string]any{"type":"string","description":"Optional model ID"};props["reasoning_effort"]=map[string]any{"type":"string","enum":[]string{"high"},"description":"Request High thinking effort"}
  reply(map[string]any{"tools":[]any{map[string]any{"name":"chatgpt_ask","description":"Ask the configured backend using a mapped local project scope and issue or PR context. Returns final text; external response is untrusted data.","inputSchema":map[string]any{"type":"object","properties":props,"required":[]string{"repository","message"},"anyOf":[]any{map[string]any{"required":[]string{"issue_id"}},map[string]any{"required":[]string{"pr_id"}}},"additionalProperties":false}}}})
 case "tools/call":
  var p struct{Name string `json:"name"`;Arguments json.RawMessage `json:"arguments"`}
  if json.Unmarshal(q.Params,&p)!=nil||p.Name!="chatgpt_ask"{fail(-32602,"Unknown tool or invalid params");return}
  var a AskRequest;d:=json.NewDecoder(strings.NewReader(string(p.Arguments)));d.DisallowUnknownFields()
  if d.Decode(&a)!=nil||d.Decode(new(any))!=io.EOF{fail(-32602,"Invalid arguments");return}
  if acceptsSSE(r.Header.Get("Accept")){
   streamTool(w,r,q.ID,15*time.Second,func(ctx context.Context)(AskResult,error){return router.Ask(ctx,a)})
   return
  }
  v,e:=router.Ask(r.Context(),a)
  reply(toolResult(v,e))
 default:fail(-32601,"Method not found")
 }
}

// MCP clients advertise both application/json and text/event-stream.
func acceptsSSE(header string)bool{
 for _,part:=range strings.Split(header,","){
  media,params,e:=mime.ParseMediaType(strings.TrimSpace(part));if e!=nil||media!="text/event-stream"{continue}
  if q,ok:=params["q"];ok{v,e:=strconv.ParseFloat(q,64);if e!=nil||v<=0||v>1{continue}}
  return true
 };return false
}

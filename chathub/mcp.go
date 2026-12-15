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
  props:=map[string]any{"repository":map[string]any{"type":"string","description":"GitHub repository in owner/repo format"},"issue_id":map[string]any{"type":"integer","minimum":1,"description":"Issue number; provide issue_id or pr_id"},"pr_id":map[string]any{"type":"integer","minimum":1,"description":"Pull request number; provide pr_id or issue_id"},"message":map[string]any{"type":"string","description":"Question or prompt; never include secrets"}}
  props["model"]=map[string]any{"type":"string","description":"Optional model ID; defaults to the configured ChatHub model"};props["reasoning_effort"]=map[string]any{"type":"string","enum":[]string{"high"},"description":"Optional thinking effort; defaults to high"}
  mappingProps:=map[string]any{"action":map[string]any{"type":"string","enum":[]string{"list","set","projects"},"description":"set creates or overwrites the repository mapping"},"repository":map[string]any{"type":"string","description":"GitHub owner/repo; optional filter for list"},"project_id":map[string]any{"type":"string"},"project_name":map[string]any{"type":"string"}}
  reply(map[string]any{"tools":[]any{map[string]any{"name":"chatgpt_ask","description":"Ask a question with repository and issue_id or pr_id. Example: {\"repository\":\"owner/repo\",\"pr_id\":55,\"message\":\"Review this PR\"}.","inputSchema":map[string]any{"type":"object","properties":props,"required":[]string{"repository","message"},"additionalProperties":false}},map[string]any{"name":"repository_mapping","description":"List ChatGPT projects or repository mappings, or set the project for a repository.","inputSchema":map[string]any{"type":"object","properties":mappingProps,"required":[]string{"action"},"additionalProperties":false}}}})
 case "tools/call":
  var p struct{Name string `json:"name"`;Arguments json.RawMessage `json:"arguments"`}
  if json.Unmarshal(q.Params,&p)!=nil{fail(-32602,"Unknown tool or invalid params");return}
  if p.Name=="repository_mapping" {
   var a struct{Action string `json:"action"`;Repository string `json:"repository"`;ProjectID string `json:"project_id"`;ProjectName string `json:"project_name"`}
   d:=json.NewDecoder(strings.NewReader(string(p.Arguments)));d.DisallowUnknownFields();if d.Decode(&a)!=nil||d.Decode(new(any))!=io.EOF{fail(-32602,"Invalid arguments");return}
   var result any;var e error
   switch a.Action {
   case "projects": if a.Repository!=""||a.ProjectID!=""||a.ProjectName!=""{e=errInvalid}else{result,e=router.projects(r.Context())}
   case "list":
    if a.ProjectID!=""||a.ProjectName!=""||(a.Repository!=""&&!repoPattern.MatchString(normRepo(a.Repository))){e=errInvalid;break}
    var rows []RepositoryMapping;rows,e=router.repositories(r.Context());if e==nil&&a.Repository!=""{filtered:=[]RepositoryMapping{};for _,m:=range rows{if m.Repository==normRepo(a.Repository){filtered=append(filtered,m)}};rows=filtered};result=rows
   case "set": result,e=router.putRepository(r.Context(),RepositoryMapping{Repository:a.Repository,ProjectID:a.ProjectID,ProjectName:a.ProjectName})
   default:e=errInvalid
   }
   if e!=nil{reply(map[string]any{"isError":true,"content":[]any{map[string]string{"type":"text","text":safeError(e)}}});return};encoded,e:=json.Marshal(result);if e!=nil{fail(-32603,"Internal error");return};reply(map[string]any{"isError":false,"content":[]any{map[string]string{"type":"text","text":string(encoded)}}});return
  }
  if p.Name!="chatgpt_ask"{fail(-32602,"Unknown tool or invalid params");return}
  var a AskRequest;d:=json.NewDecoder(strings.NewReader(string(p.Arguments)));d.DisallowUnknownFields()
  if d.Decode(&a)!=nil||d.Decode(new(any))!=io.EOF{fail(-32602,"Invalid arguments: use repository, message, issue_id or pr_id, and optional model and reasoning_effort");return}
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

package main

import (
 "bytes"
 "context"
 "encoding/json"
 "errors"
 "io"
 "mime"
 "net"
 "net/http"
 "net/url"
 "strings"
 "time"
)

type httpBackend struct{
 base,key,model string
 client *http.Client
}

func newHTTPBackend(raw,key,model string)(*httpBackend,error){
 u,e:=url.Parse(strings.TrimRight(strings.TrimSpace(raw),"/"))
 if e!=nil||u.Hostname()==""||u.User!=nil||u.RawQuery!=""||u.Fragment!=""||(u.Scheme!="https"&&u.Scheme!="http"){return nil,errors.New("CHATHUB_BACKEND_URL must be a trusted compatible API base URL")}
 // Cleartext is allowed only for loopback. In Docker use a TLS backend or
 // a trusted local proxy; credentials must not travel over an external HTTP link.
 if u.Scheme=="http"&&u.Hostname()!="localhost"{
  ip:=net.ParseIP(u.Hostname());if ip==nil||!ip.IsLoopback(){return nil,errors.New("non-loopback backend requires HTTPS")}
 }
 if strings.TrimSpace(key)==""||strings.ContainsAny(key,"\r\n")||strings.TrimSpace(model)==""{return nil,errors.New("backend key and model are required")}
 return &httpBackend{base:u.String(),key:key,model:model,client:&http.Client{
  Transport:&http.Transport{ForceAttemptHTTP2:true,IdleConnTimeout:90*time.Second},
  CheckRedirect:func(*http.Request,[]*http.Request)error{return http.ErrUseLastResponse},
 }},nil
}
func validConversation(s string)bool{return strings.HasPrefix(s,"conv_")&&len(s)>5&&idPattern.MatchString(s)}
type conversation struct{ID string `json:"id"`;Metadata map[string]string `json:"metadata"`}
func (b *httpBackend) Projects(ctx context.Context)([]Project,error){
 var projects []Project
 if e:=b.request(ctx,http.MethodGet,"/chatgpt/projects",nil,&projects);e!=nil||projects==nil{return nil,errUpstream}
 return projects,nil
}
func (b *httpBackend) request(ctx context.Context,method,path string,payload,out any)error{
 var body io.Reader
 if payload!=nil{v,e:=json.Marshal(payload);if e!=nil{return errUpstream};body=bytes.NewReader(v)}
 req,e:=http.NewRequestWithContext(ctx,method,b.base+path,body);if e!=nil{return errUpstream}
 req.Header.Set("Authorization","Bearer "+b.key);req.Header.Set("Accept","application/json")
 if payload!=nil{req.Header.Set("Content-Type","application/json")}
 res,e:=b.client.Do(req);if e!=nil{return errUpstream};defer res.Body.Close()
 if res.StatusCode<200||res.StatusCode>=300{return errUpstream}
 mt,_,_:=mime.ParseMediaType(res.Header.Get("Content-Type"));if mt!="application/json"{return errUpstream}
 const limit=8<<20
 raw,e:=io.ReadAll(io.LimitReader(res.Body,limit+1));if e!=nil||len(raw)>limit||json.Unmarshal(raw,out)!=nil{return errUpstream}
 return nil
}
func matches(c conversation,id,scope,binding string)bool{
 return validConversation(c.ID)&&(id==""||c.ID==id)&&c.Metadata["chathub_scope"]==scope&&c.Metadata["chathub_binding"]==binding
}
func (b *httpBackend) Create(ctx context.Context,scope,binding string)(string,error){
 var c conversation
 metadata:=map[string]string{"chathub_binding":binding}
 if scope!=""{metadata["chathub_scope"]=scope}
 if e:=b.request(ctx,http.MethodPost,"/conversations",map[string]any{"metadata":metadata},&c);e!=nil{return "",e}
 if !matches(c,"",scope,binding){return "",errUpstream};return c.ID,nil
}
func (b *httpBackend) Ask(ctx context.Context,id,scope,binding,message,model,effort string)(string,error){
 if !validConversation(id){return "",errUpstream}
 var c conversation
 if e:=b.request(ctx,http.MethodGet,"/conversations/"+id,nil,&c);e!=nil{return "",e}
 if !matches(c,id,scope,binding){return "",errUpstream}
 var result struct{
  ID string `json:"id"`
  Status string `json:"status"`
  Output []struct{
   Type string `json:"type"`
   Role string `json:"role"`
   Content []struct{Type string `json:"type"`;Text string `json:"text"`} `json:"content"`
  } `json:"output"`
 }
 if model==""{model=b.model};if effort==""{effort="high"};payload:=map[string]any{"model":model,"input":message,"conversation":id,"stream":false,"reasoning":map[string]string{"effort":effort}}
 if e:=b.request(ctx,http.MethodPost,"/responses",payload,&result);e!=nil{return "",e}
 if result.Status!="completed"||result.ID==""{return "",errUpstream}
 var text strings.Builder
 for _,item:=range result.Output{if item.Type!="message"||item.Role!="assistant"{continue};for _,part:=range item.Content{if part.Type=="output_text"{text.WriteString(part.Text)}}}
 if strings.TrimSpace(text.String())==""{return "",errUpstream}
 return text.String(),nil
}

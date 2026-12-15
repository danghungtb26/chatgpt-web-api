package main

import (
 "context"
 "database/sql"
 "encoding/json"
 "errors"
 "net/http/httptest"
 "path/filepath"
 "strings"
 "testing"
)

type fakeBackend struct{creates,asks int; fail bool; projects []Project}
func (b *fakeBackend) Projects(context.Context)([]Project,error){return b.projects,nil}
func (b *fakeBackend) Create(_ context.Context,scope,binding string)(string,error){
 b.creates++;if binding==""{return "",errUpstream};return "conv_test",nil
}
func (b *fakeBackend) Ask(_ context.Context,id,scope,binding,msg,model,effort string)(string,error){
 b.asks++;if b.fail{return "",errUpstream};if id!="conv_test"||binding==""{return "",errUpstream};return "answer",nil
}
func setup(t *testing.T,b Backend)(*Router,string){
 t.Helper();path:=filepath.Join(t.TempDir(),"mapping.db")
 if f,ok:=b.(*fakeBackend);ok{f.projects=[]Project{{ID:"local-erp",Name:"ERP"},{ID:"other",Name:"Other"}}}
 r,e:=openRouter(path,b);if e!=nil{t.Fatal(e)}
 t.Cleanup(func(){r.db.Close()})
 ctx:=context.Background()
 if _,e=r.putProject(ctx,Project{ID:"local-erp",Name:"ERP"});e!=nil{t.Fatal(e)}
 if _,e=r.putRepository(ctx,RepositoryMapping{Repository:"Owner/Repo",ProjectName:"ERP"});e!=nil{t.Fatal(e)}
 return r,path
}
func TestMappingContinuationAndReopen(t *testing.T){
 b:=&fakeBackend{};r,path:=setup(t,b);ctx:=context.Background()
 first,e:=r.Ask(ctx,AskRequest{Repository:"owner/repo",IssueID:5,Message:"first"})
 if e!=nil||first.State!="ready"||first.ProjectID!="local-erp"{t.Fatalf("first: %+v, %v",first,e)}
 second,e:=r.Ask(ctx,AskRequest{Repository:"OWNER/REPO",IssueID:5,PRID:9,Message:"second"})
 if e!=nil||second.ID!=first.ID||second.PRID!=9||second.ConversationID!=first.ConversationID{t.Fatalf("second: %+v, %v",second,e)}
 if b.creates!=1||b.asks!=2{t.Fatal("conversation was not reused")}
 if _,e=r.putProject(ctx,Project{ID:"other",Name:"Other"});e!=nil{t.Fatal(e)}
 if _,e=r.putRepository(ctx,RepositoryMapping{Repository:"owner/repo",ProjectID:"other"});e!=nil{t.Fatal(e)}
 if e=r.db.Close();e!=nil{t.Fatal(e)}
 r2,e:=openRouter(path,b);if e!=nil{t.Fatal(e)};defer r2.db.Close()
 third,e:=r2.Ask(ctx,AskRequest{Repository:"owner/repo",PRID:9,Message:"third"})
 if e!=nil||third.ProjectID!="local-erp"||third.ID!=first.ID{t.Fatalf("third: %+v, %v",third,e)}
 if _,e=r2.Ask(ctx,AskRequest{Repository:"owner/repo",IssueID:5,PRID:10,Message:"conflict"});!errors.Is(e,errConflict){t.Fatalf("expected conflict: %v",e)}
}
func TestPendingSurvivesRestart(t *testing.T){
 b:=&fakeBackend{};r,path:=setup(t,b);ctx:=context.Background()
 a:=AskRequest{Repository:"owner/repo",IssueID:1,Message:"hello"}
 if _,e:=r.Ask(ctx,a);e!=nil{t.Fatal(e)}
 b.fail=true
 if _,e:=r.Ask(ctx,a);!errors.Is(e,errPending){t.Fatalf("want pending: %v",e)}
 if e:=r.db.Close();e!=nil{t.Fatal(e)}
 r2,e:=openRouter(path,b);if e!=nil{t.Fatal(e)};defer r2.db.Close()
 b.fail=false
 if _,e=r2.Ask(ctx,a);!errors.Is(e,errPending){t.Fatalf("pending turn was retried: %v",e)}
 if b.creates!=1||b.asks!=2{t.Fatal("unexpected duplicate")}
 rows,e:=r2.mappings(ctx);if e!=nil||len(rows)!=1||rows[0].State!="pending"||rows[0].ConversationID!="conv_test"{t.Fatalf("bad mapping: %+v %v",rows,e)}
}
func TestChatGPTProjectMappingUsesRemoteCatalog(t *testing.T){
 b:=&fakeBackend{};r,_:=setup(t,b);ctx:=context.Background()
 b.projects=[]Project{{ID:"g-p-real",Name:"Real project"}}
 m,e:=r.putRepository(ctx,RepositoryMapping{Repository:"owner/repo",ProjectName:"Real project"})
 if e!=nil||m.ProjectID!="g-p-real"{t.Fatalf("mapping: %+v %v",m,e)}
 result,e:=r.Ask(ctx,AskRequest{Repository:"owner/repo",IssueID:42,Message:"hello"});if e!=nil||result.ProjectID!="g-p-real"{t.Fatalf("project conversation: %+v %v",result,e)}
}
func TestNewMappingPendingPersistsID(t *testing.T){
 b:=&fakeBackend{fail:true};r,_:=setup(t,b)
 a:=AskRequest{Repository:"owner/repo",IssueID:1,Message:"hello"}
 for i:=0;i<2;i++{if _,e:=r.Ask(context.Background(),a);!errors.Is(e,errPending){t.Fatal(e)}}
 if b.creates!=1||b.asks!=1{t.Fatal("unexpected duplicate")}
 rows,e:=r.mappings(context.Background());if e!=nil||len(rows)!=1||rows[0].ConversationID!="conv_test"{t.Fatalf("lost created ID: %+v %v",rows,e)}
}
func TestRESTAndMCP(t *testing.T){
 b:=&fakeBackend{};r,_:=setup(t,b);h:=routes(r,"test-key")
 if _,e:=r.putProject(context.Background(),Project{ID:"other",Name:"Other"});e!=nil{t.Fatal(e)}
 for _,tc:=range []struct{method,path,body,key,origin,accept string;status int;contains string}{
  {"GET","/api/v1/projects","","","","",401,"unauthorized"},
  {"GET","/api/v1/projects","","test-key","https://untrusted.example","",403,"origin"},
  {"GET","/api/v1/projects","","test-key","","",200,"local-erp"},
  {"POST","/api/v1/ask",`{"repository":"owner/repo","issue_id":1,"message":"hello"}`,"test-key","","",200,"conv_test"},
  {"POST","/mcp",`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,"test-key","","",200,"chatgpt_ask"},
  {"POST","/mcp",`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,"test-key","","",200,"repository_mapping"},
  {"POST","/mcp",`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"repository_mapping","arguments":{"action":"projects"}}}`,"test-key","","",200,"local-erp"},
  {"POST","/mcp",`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"repository_mapping","arguments":{"action":"set","repository":"owner/another","project_id":"local-erp"}}}`,"test-key","","",200,"owner/another"},
  {"POST","/mcp",`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"repository_mapping","arguments":{"action":"set","repository":"OWNER/ANOTHER","project_id":"other"}}}`,"test-key","","",200,"other"},
  {"POST","/mcp",`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"repository_mapping","arguments":{"action":"list","repository":"OWNER/ANOTHER"}}}`,"test-key","","",200,"owner/another"},
  {"POST","/mcp",`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"repository_mapping","arguments":{"action":"set","repository":"owner/another","project_id":"missing"}}}`,"test-key","","",200,"PROJECT_NOT_FOUND"},
  {"POST","/mcp",`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"chatgpt_ask","arguments":{"repository":"owner/repo","issue_id":1,"message":"next"}}}`,"test-key","","application/json, text/event-stream",200,"event: message"},
 }{
  q:=httptest.NewRequest(tc.method,tc.path,strings.NewReader(tc.body))
  if tc.key!=""{q.Header.Set("Authorization","Bearer "+tc.key)}
  if tc.origin!=""{q.Header.Set("Origin",tc.origin)}
  q.Header.Set("Accept",tc.accept)
  w:=httptest.NewRecorder();h.ServeHTTP(w,q)
  if w.Code!=tc.status||!strings.Contains(w.Body.String(),tc.contains){t.Fatalf("%s %s: %d %s",tc.method,tc.path,w.Code,w.Body.String())}
 }
 rows,e:=r.repositories(context.Background());if e!=nil{t.Fatal(e)}
 if len(rows)!=2||rows[0].Repository!="owner/another"||rows[0].ProjectID!="other"{t.Fatalf("repository mapping was not overwritten: %+v",rows)}
 if b.creates!=1||b.asks!=2{t.Fatal("REST/MCP did not share mapping")}
 if !acceptsSSE("application/json, text/event-stream")||acceptsSSE("text/event-stream;q=0"){t.Fatal("incorrect SSE negotiation")}
}
func TestMCPAskSchemaAndPRWithoutModel(t *testing.T){
 b:=&fakeBackend{};r,_:=setup(t,b);h:=routes(r,"test-key")
 call:=func(body string)*httptest.ResponseRecorder{q:=httptest.NewRequest("POST","/mcp",strings.NewReader(body));q.Header.Set("Authorization","Bearer test-key");w:=httptest.NewRecorder();h.ServeHTTP(w,q);return w}
 w:=call(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
 var result struct{Result struct{Tools []struct{Name string `json:"name"`;InputSchema map[string]any `json:"inputSchema"`} `json:"tools"`} `json:"result"`}
 if e:=json.Unmarshal(w.Body.Bytes(),&result);e!=nil{t.Fatal(e)}
 var schema map[string]any;for _,tool:=range result.Result.Tools{if tool.Name=="chatgpt_ask"{schema=tool.InputSchema}}
 if schema==nil||schema["anyOf"]!=nil||schema["properties"]==nil{t.Fatalf("schema is not directly usable: %+v",schema)}
 w=call(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"chatgpt_ask","arguments":{"repository":"owner/repo","pr_id":55,"message":"Review PR"}}}`)
 if !strings.Contains(w.Body.String(),"conv_test")||b.creates!=1{t.Fatalf("PR request failed: %s",w.Body.String())}
}
func TestUnknownProjectAndConflictingMappings(t *testing.T){
 b:=&fakeBackend{};r,_:=setup(t,b);ctx:=context.Background()
 if _,e:=r.putRepository(ctx,RepositoryMapping{Repository:"owner/new",ProjectName:"Missing"});!errors.Is(e,errProjectNotFound){t.Fatal(e)}
 if _,e:=r.putProject(ctx,Project{ID:"another",Name:"ERP"});e!=nil{t.Fatal(e)}
 b.projects=append(b.projects,Project{ID:"another",Name:"ERP"})
 if _,e:=r.putRepository(ctx,RepositoryMapping{Repository:"owner/new",ProjectName:"ERP"});!errors.Is(e,errProjectAmbiguous){t.Fatal(e)}
 if _,e:=r.Ask(ctx,AskRequest{Repository:"owner/repo",IssueID:1,Message:"one"});e!=nil{t.Fatal(e)}
 if _,e:=r.Ask(ctx,AskRequest{Repository:"owner/repo",PRID:2,Message:"two"});e!=nil{t.Fatal(e)}
 if _,e:=r.Ask(ctx,AskRequest{Repository:"owner/repo",IssueID:1,PRID:2,Message:"merge"});!errors.Is(e,errConflict){t.Fatal(e)}
}

func TestNoProjectFallback(t *testing.T){
 b:=&fakeBackend{};r,path:=setup(t,b);ctx:=context.Background()
 first,e:=r.Ask(ctx,AskRequest{Repository:"owner/unmapped",IssueID:7,Message:"first"})
 if e!=nil||first.ProjectID!=""||first.State!="ready"{t.Fatalf("unmapped: %+v %v",first,e)}
 var isNull bool
 if e=r.db.QueryRow("SELECT project_id IS NULL FROM mappings WHERE id=?",first.ID).Scan(&isNull);e!=nil||!isNull{t.Fatalf("expected SQL NULL: %v",e)}
 if _,e=r.putRepository(ctx,RepositoryMapping{Repository:"owner/unmapped",ProjectID:"local-erp"});e!=nil{t.Fatal(e)}
 if e=r.db.Close();e!=nil{t.Fatal(e)}
 r2,e:=openRouter(path,b);if e!=nil{t.Fatal(e)};defer r2.db.Close()
 second,e:=r2.Ask(ctx,AskRequest{Repository:"owner/unmapped",IssueID:7,PRID:8,Message:"next"})
 if e!=nil||second.ID!=first.ID||second.ProjectID!=""||second.ConversationID!=first.ConversationID{t.Fatalf("changed old scope: %+v %v",second,e)}
 third,e:=r2.Ask(ctx,AskRequest{Repository:"owner/unmapped",IssueID:9,Message:"new"})
 if e!=nil||third.ProjectID!="local-erp"{t.Fatalf("new scope: %+v %v",third,e)}
 if b.creates!=2||b.asks!=3{t.Fatal("unexpected backend calls")}
}
func TestOptionalProjectMigration(t *testing.T){
 path:=filepath.Join(t.TempDir(),"legacy.db")
 db,e:=sql.Open("sqlite",path);if e!=nil{t.Fatal(e)}
 for _,q:=range []string{
  "CREATE TABLE projects(id TEXT PRIMARY KEY,name TEXT NOT NULL)",
  "CREATE TABLE repositories(repository TEXT PRIMARY KEY,project_id TEXT NOT NULL REFERENCES projects(id))",
  "CREATE TABLE mappings(id INTEGER PRIMARY KEY,repository TEXT NOT NULL,issue_id INTEGER,pr_id INTEGER,project_id TEXT NOT NULL REFERENCES projects(id),conversation_id TEXT NOT NULL DEFAULT '',binding TEXT NOT NULL UNIQUE,state TEXT NOT NULL CHECK(state IN ('pending','ready')),CHECK(issue_id IS NOT NULL OR pr_id IS NOT NULL))",
  "CREATE UNIQUE INDEX issue_mapping ON mappings(repository,issue_id) WHERE issue_id IS NOT NULL",
  "CREATE UNIQUE INDEX pr_mapping ON mappings(repository,pr_id) WHERE pr_id IS NOT NULL",
  "INSERT INTO projects VALUES('erp','ERP')",
  "INSERT INTO repositories VALUES('owner/old','erp')",
  "INSERT INTO mappings VALUES(42,'owner/old',1,2,'erp','conv_test','original-binding','ready')",
  "INSERT INTO mappings VALUES(43,'owner/old',3,NULL,'erp','','pending-binding','pending')",
 }{if _,e=db.Exec(q);e!=nil{db.Close();t.Fatal(e)}}
 if e=db.Close();e!=nil{t.Fatal(e)}
 b:=&fakeBackend{};r,e:=openRouter(path,b);if e!=nil{t.Fatal(e)};defer r.db.Close()
 ctx:=context.Background()
 rows,e:=r.mappings(ctx)
 if e!=nil||len(rows)!=2||rows[0].ID!=42||rows[0].binding!="original-binding"||rows[0].ProjectID!="erp"||rows[1].State!="pending"{t.Fatalf("migration lost data: %+v %v",rows,e)}
 if _,e=r.Ask(ctx,AskRequest{Repository:"owner/old",IssueID:3,Message:"pending"});!errors.Is(e,errPending){t.Fatal("pending reservation lost")}
 v,e:=r.Ask(ctx,AskRequest{Repository:"owner/old",PRID:2,Message:"continue"})
 if e!=nil||v.ID!=42||v.ProjectID!="erp"{t.Fatalf("legacy continuation: %+v %v",v,e)}
 v,e=r.Ask(ctx,AskRequest{Repository:"owner/new",IssueID:1,Message:"new"})
 if e!=nil||v.ProjectID!=""{t.Fatalf("new fallback: %+v %v",v,e)}
 if _,e=r.db.Exec("INSERT INTO mappings(repository,issue_id,binding,state) VALUES('owner/new',1,'duplicate','pending')");e==nil{t.Fatal("unique index not restored")}
}

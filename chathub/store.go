package main

import (
 "context"
 "crypto/rand"
 "database/sql"
 "encoding/hex"
 "errors"
 "regexp"
 "strings"
 "time"

 _ "modernc.org/sqlite"
)

var (
 errInvalid=errors.New("INVALID_ARGUMENT")
 errNotMapped=errors.New("REPOSITORY_NOT_MAPPED")
 errConflict=errors.New("MAPPING_CONFLICT")
 errPending=errors.New("MAPPING_PENDING: reconcile before retrying")
 errProjectNotFound=errors.New("PROJECT_NOT_FOUND")
 errProjectAmbiguous=errors.New("PROJECT_NAME_AMBIGUOUS")
 errUpstream=errors.New("BACKEND_FAILED")
)
var repoPattern=regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$`)
var idPattern=regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

type Project struct {
 ID string `json:"project_id"`
 Name string `json:"project_name"`
}
type RepositoryMapping struct {
 Repository string `json:"repository"`
 ProjectID string `json:"project_id"`
 ProjectName string `json:"project_name"`
}
type AskRequest struct {
 Repository string `json:"repository"`
 IssueID int64 `json:"issue_id,omitempty"`
 PRID int64 `json:"pr_id,omitempty"`
 Message string `json:"message"`
 Model string `json:"model,omitempty"`
 ReasoningEffort string `json:"reasoning_effort,omitempty"`
}
type Mapping struct {
 ID int64 `json:"id"`
 Repository string `json:"repository"`
 IssueID int64 `json:"issue_id,omitempty"`
 PRID int64 `json:"pr_id,omitempty"`
 ConversationID string `json:"conversation_id"`
 ProjectID string `json:"project_id"`
 State string `json:"state"`
 binding string
}
type AskResult struct {
 Mapping
 Message string `json:"message"`
}

// Backend uses only the authorized service's public compatible contract.
type Backend interface {
 Projects(context.Context)([]Project,error)
 Create(context.Context,string,string)(string,error)
 Ask(context.Context,string,string,string,string,string,string)(string,error)
}
type Router struct{
 db *sql.DB
 backend Backend
 lease chan struct{}
}
func openRouter(path string,b Backend)(*Router,error){
 db,e:=sql.Open("sqlite",path);if e!=nil{return nil,e}
 db.SetMaxOpenConns(1)
 for _,q:=range []string{
  "PRAGMA busy_timeout=5000",
  "PRAGMA foreign_keys=ON",
  "CREATE TABLE IF NOT EXISTS projects(id TEXT PRIMARY KEY,name TEXT NOT NULL)",
  "CREATE TABLE IF NOT EXISTS repositories(repository TEXT PRIMARY KEY,project_id TEXT NOT NULL REFERENCES projects(id))",
  mappingTableSQL,
 }{if _,e=db.Exec(q);e!=nil{db.Close();return nil,e}}
 if e=migrateOptionalProject(db);e!=nil{db.Close();return nil,e}
 return &Router{db:db,backend:b,lease:make(chan struct{},1)},nil
}
const mappingTableSQL="CREATE TABLE IF NOT EXISTS mappings(id INTEGER PRIMARY KEY,repository TEXT NOT NULL,issue_id INTEGER,pr_id INTEGER,project_id TEXT REFERENCES projects(id),conversation_id TEXT NOT NULL DEFAULT '',binding TEXT NOT NULL UNIQUE,state TEXT NOT NULL CHECK(state IN ('pending','ready')),CHECK(issue_id IS NOT NULL OR pr_id IS NOT NULL))"

// Upgrade the original NOT NULL project column without discarding mappings.
// Rebuild and recreate indexes in one transaction; failure rolls everything back.
func migrateOptionalProject(db *sql.DB)error{
 tx,e:=db.Begin();if e!=nil{return e};defer tx.Rollback()
 rows,e:=tx.Query("PRAGMA table_info(mappings)");if e!=nil{return e}
 found,required:=false,false
 for rows.Next(){
  var cid,notnull,pk int;var name,typ string;var def sql.NullString
  if e=rows.Scan(&cid,&name,&typ,&notnull,&def,&pk);e!=nil{rows.Close();return e}
  if name=="project_id"{found=true;required=notnull!=0}
 }
 e=rows.Err();rows.Close();if e!=nil{return e}
 if !found{return errors.New("mapping project_id column missing")}
 if required{
  for _,q:=range []string{
   "ALTER TABLE mappings RENAME TO mappings_before_optional_project",
   mappingTableSQL,
   "INSERT INTO mappings(id,repository,issue_id,pr_id,project_id,conversation_id,binding,state) SELECT id,repository,issue_id,pr_id,project_id,conversation_id,binding,state FROM mappings_before_optional_project",
   "DROP TABLE mappings_before_optional_project",
  }{if _,e=tx.Exec(q);e!=nil{return e}}
 }
 for _,q:=range []string{
  "CREATE UNIQUE INDEX IF NOT EXISTS issue_mapping ON mappings(repository,issue_id) WHERE issue_id IS NOT NULL",
  "CREATE UNIQUE INDEX IF NOT EXISTS pr_mapping ON mappings(repository,pr_id) WHERE pr_id IS NOT NULL",
 }{if _,e=tx.Exec(q);e!=nil{return e}}
 return tx.Commit()
}
func normRepo(s string)string{return strings.ToLower(strings.TrimSpace(s))}
func (r *Router) lock(ctx context.Context)error{
 select{case r.lease<-struct{}{}:return nil;case <-ctx.Done():return ctx.Err()}
}
func (r *Router) unlock(){<-r.lease}
func (r *Router) putProject(ctx context.Context,p Project)(Project,error){
 p.Name=strings.TrimSpace(p.Name)
 if !idPattern.MatchString(p.ID)||p.Name==""||len(p.Name)>200{return p,errInvalid}
 if e:=r.lock(ctx);e!=nil{return p,e};defer r.unlock()
 _,e:=r.db.ExecContext(ctx,"INSERT INTO projects(id,name) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET name=excluded.name",p.ID,p.Name)
 return p,e
}
func (r *Router) projects(ctx context.Context)([]Project,error){
 return r.backend.Projects(ctx)
}
func (r *Router) putRepository(ctx context.Context,m RepositoryMapping)(RepositoryMapping,error){
 m.Repository=normRepo(m.Repository);m.ProjectName=strings.TrimSpace(m.ProjectName)
 if !repoPattern.MatchString(m.Repository)||(m.ProjectID==""&&m.ProjectName=="")||(m.ProjectID!=""&&!idPattern.MatchString(m.ProjectID)){return m,errInvalid}
 if e:=r.lock(ctx);e!=nil{return m,e};defer r.unlock()
 ps,e:=r.projects(ctx);if e!=nil{return m,e}
 var found []Project
 for _,p:=range ps{if (m.ProjectID!=""&&p.ID==m.ProjectID)||(m.ProjectID==""&&p.Name==m.ProjectName){found=append(found,p)}}
 if len(found)==0{return m,errProjectNotFound};if len(found)>1{return m,errProjectAmbiguous}
 p:=found[0]
 if m.ProjectName!=""&&m.ProjectName!=p.Name{return m,errConflict}
 m.ProjectID,m.ProjectName=p.ID,p.Name
 tx,e:=r.db.BeginTx(ctx,nil);if e!=nil{return m,e};defer tx.Rollback()
 if _,e=tx.ExecContext(ctx,"INSERT INTO projects(id,name) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET name=excluded.name",p.ID,p.Name);e!=nil{return m,e}
 if _,e=tx.ExecContext(ctx,"INSERT INTO repositories(repository,project_id) VALUES(?,?) ON CONFLICT(repository) DO UPDATE SET project_id=excluded.project_id",m.Repository,m.ProjectID);e!=nil{return m,e}
 return m,tx.Commit()
}
func (r *Router) repositories(ctx context.Context)([]RepositoryMapping,error){
 rows,e:=r.db.QueryContext(ctx,"SELECT r.repository,p.id,p.name FROM repositories r JOIN projects p ON r.project_id=p.id ORDER BY r.repository");if e!=nil{return nil,e};defer rows.Close()
 out:=[]RepositoryMapping{}
 for rows.Next(){var m RepositoryMapping;if e=rows.Scan(&m.Repository,&m.ProjectID,&m.ProjectName);e!=nil{return nil,e};out=append(out,m)}
 return out,rows.Err()
}
func (r *Router) deleteRepository(ctx context.Context,repo string)error{
 repo=normRepo(repo);if !repoPattern.MatchString(repo){return errInvalid}
 if e:=r.lock(ctx);e!=nil{return e};defer r.unlock()
 _,e:=r.db.ExecContext(ctx,"DELETE FROM repositories WHERE repository=?",repo);return e
}
const columns="id,repository,coalesce(issue_id,0),coalesce(pr_id,0),conversation_id,coalesce(project_id,''),state,binding"
func scanMapping(row interface{Scan(...any)error})(Mapping,error){
 var m Mapping;e:=row.Scan(&m.ID,&m.Repository,&m.IssueID,&m.PRID,&m.ConversationID,&m.ProjectID,&m.State,&m.binding);return m,e
}
func (r *Router) mappings(ctx context.Context)([]Mapping,error){
 rows,e:=r.db.QueryContext(ctx,"SELECT "+columns+" FROM mappings ORDER BY id");if e!=nil{return nil,e};defer rows.Close()
 out:=[]Mapping{};for rows.Next(){m,e:=scanMapping(rows);if e!=nil{return nil,e};out=append(out,m)}
 return out,rows.Err()
}
func nullable(v int64)any{if v==0{return nil};return v}
func validAsk(a AskRequest)bool{return repoPattern.MatchString(a.Repository)&&a.IssueID>=0&&a.PRID>=0&&(a.IssueID>0||a.PRID>0)&&strings.TrimSpace(a.Message)!=""&&len(a.Message)<=512<<10&&(a.Model==""||regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`).MatchString(a.Model))&&(a.ReasoningEffort==""||a.ReasoningEffort=="high")}

// Reserve a durable pending state before every external mutation. SQLite
// uniqueness and a conditional state update also prevent a second process
// from treating the same mapping as ready during the first process's call.
func (r *Router) reserve(ctx context.Context,a AskRequest)(Mapping,error){
 tx,e:=r.db.BeginTx(ctx,nil);if e!=nil{return Mapping{},e};defer tx.Rollback()
 rows,e:=tx.QueryContext(ctx,"SELECT "+columns+" FROM mappings WHERE repository=? AND ((? > 0 AND issue_id=?) OR (? > 0 AND pr_id=?))",a.Repository,a.IssueID,a.IssueID,a.PRID,a.PRID)
 if e!=nil{return Mapping{},e}
 var found []Mapping
 for rows.Next(){m,e:=scanMapping(rows);if e!=nil{rows.Close();return Mapping{},e};found=append(found,m)}
 e=rows.Err();rows.Close();if e!=nil{return Mapping{},e}
 if len(found)>1{return Mapping{},errConflict}
 var m Mapping
 if len(found)==0{
  m=Mapping{Repository:a.Repository,IssueID:a.IssueID,PRID:a.PRID,State:"pending"}
  // A missing repository/project mapping is valid for a new conversation.
  // Do not downgrade on database errors or change an existing conversation.
  e=tx.QueryRowContext(ctx,"SELECT p.id FROM repositories r JOIN projects p ON p.id=r.project_id WHERE r.repository=?",a.Repository).Scan(&m.ProjectID)
  if e!=nil&&!errors.Is(e,sql.ErrNoRows){return Mapping{},e}
  var project any
  if m.ProjectID!=""{project=m.ProjectID}
  var b [16]byte;if _,e=rand.Read(b[:]);e!=nil{return Mapping{},e};m.binding=hex.EncodeToString(b[:])
  result,e:=tx.ExecContext(ctx,"INSERT INTO mappings(repository,issue_id,pr_id,project_id,binding,state) VALUES(?,?,?,?,?,'pending')",m.Repository,nullable(m.IssueID),nullable(m.PRID),project,m.binding)
  if e!=nil{return Mapping{},e};m.ID,e=result.LastInsertId();if e!=nil{return Mapping{},e}
 }else{
  m=found[0]
  if m.State!="ready"||m.ConversationID==""{return Mapping{},errPending}
  if (a.IssueID!=0&&m.IssueID!=0&&a.IssueID!=m.IssueID)||(a.PRID!=0&&m.PRID!=0&&a.PRID!=m.PRID){return Mapping{},errConflict}
  if m.IssueID==0{m.IssueID=a.IssueID};if m.PRID==0{m.PRID=a.PRID}
  result,e:=tx.ExecContext(ctx,"UPDATE mappings SET issue_id=?,pr_id=?,state='pending' WHERE id=? AND state='ready'",nullable(m.IssueID),nullable(m.PRID),m.ID)
  if e!=nil{return Mapping{},e};n,e:=result.RowsAffected();if e!=nil||n!=1{return Mapping{},errPending}
  m.State="pending"
 }
 return m,tx.Commit()
}
func (r *Router) save(ctx context.Context,m Mapping,state string)error{
 result,e:=r.db.ExecContext(ctx,"UPDATE mappings SET conversation_id=?,state=? WHERE id=? AND binding=? AND state='pending'",m.ConversationID,state,m.ID,m.binding)
 if e!=nil{return e};n,e:=result.RowsAffected();if e!=nil||n!=1{return errPending};return nil
}
func (r *Router) Ask(ctx context.Context,a AskRequest)(AskResult,error){
 a.Repository=normRepo(a.Repository);if !validAsk(a){return AskResult{},errInvalid}
 if e:=r.lock(ctx);e!=nil{return AskResult{},e};defer r.unlock()
 m,e:=r.reserve(ctx,a);if e!=nil{return AskResult{},e}
 if m.ConversationID==""{
  m.ConversationID,e=r.backend.Create(ctx,m.ProjectID,m.binding)
  if e!=nil||!validConversation(m.ConversationID){return AskResult{},errPending}
  saveCtx,cancel:=context.WithTimeout(context.Background(),5*time.Second)
  e=r.save(saveCtx,m,"pending");cancel();if e!=nil{return AskResult{},errPending}
 }
 text,e:=r.backend.Ask(ctx,m.ConversationID,m.ProjectID,m.binding,a.Message,a.Model,a.ReasoningEffort)
 if e!=nil||strings.TrimSpace(text)==""{return AskResult{},errPending}
 saveCtx,cancel:=context.WithTimeout(context.Background(),5*time.Second);defer cancel()
 if e=r.save(saveCtx,m,"ready");e!=nil{return AskResult{},errPending}
 m.State="ready"
 return AskResult{Mapping:m,Message:text},nil
}

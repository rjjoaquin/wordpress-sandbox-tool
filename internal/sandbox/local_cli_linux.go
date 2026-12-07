//go:build linux

package sandbox

import (
 "bytes"
 "context"
 "crypto/sha256"
 "encoding/json"
 "errors"
 "fmt"
 "io"
 "io/fs"
 "os"
 "os/exec"
 "path/filepath"
 "regexp"
 "strings"
 "syscall"
 "time"
)

type localRecord struct {
 Source string
 Site Site
 Webroot string
}
type landoService struct{ Service, Type, Version, Webroot string }
var localVersion = regexp.MustCompile("^[0-9]+\\.[0-9]+(\\.[0-9]+)?$")
var safeWebroot = regexp.MustCompile("^[A-Za-z0-9_./-]+$")

func localWrite(path string, value any) error {
 b,err:=json.MarshalIndent(value,"","  "); if err!=nil{return err}
 f,err:=os.CreateTemp(filepath.Dir(path),".state-");if err!=nil{return err}
 defer os.Remove(f.Name())
 if _,err=f.Write(b);err!=nil{f.Close();return err}
 if err=f.Close();err!=nil{return err}
 return os.Rename(f.Name(),path)
}
func localSource(root string)(string,error){
 p,err:=filepath.Abs(root);if err!=nil{return "",err};return filepath.EvalSymlinks(p)
}
func localSafeRelative(rel string)bool{return !filepath.IsAbs(rel)&&rel!=".."&&!strings.HasPrefix(rel,".."+string(os.PathSeparator))}
func localInside(root,path string)bool{rel,err:=filepath.Rel(root,path);return err==nil&&localSafeRelative(rel)}
func localInfo(ctx context.Context,source string)(Versions,string,error){
 var output bytes.Buffer
 if _,err:=(Commands{}).Run(ctx,source,nil,&output,"lando","info","--format","json");err!=nil{return Versions{},"",fmt.Errorf("cannot read local Lando metadata; ensure the existing environment is available: %w",err)}
 var items []landoService
 if err:=json.Unmarshal(output.Bytes(),&items);err!=nil{return Versions{},"",fmt.Errorf("invalid local Lando metadata: %w",err)}
 v:=Versions{};web:="."
 for _,s:=range items{
  if s.Service=="appserver"{v.PHP=s.Version;if s.Webroot!=""{web=s.Webroot}}
  if s.Service=="appserver_nginx"&&s.Webroot!=""{web=s.Webroot}
  if s.Service=="database"{t:=strings.ToLower(s.Type);if strings.Contains(t,"mariadb"){v.Database="mariadb"}else if strings.Contains(t,"mysql"){v.Database="mysql"};v.DatabaseVersion=s.Version}
 }
 if !localVersion.MatchString(v.PHP)||!localVersion.MatchString(v.DatabaseVersion)||v.Database==""{return v,"",fmt.Errorf("cannot determine local PHP/database versions from Lando")}
 p:=strings.Split(v.PHP,".");v.PHP=p[0]+"."+p[1]
 if web=="/app"{web="."}else{web=strings.TrimPrefix(web,"/app/")}
 web=filepath.Clean(web)
 if !localSafeRelative(web)||!safeWebroot.MatchString(web){return v,"",fmt.Errorf("unsupported Lando webroot")}
 // Some Lando service metadata omits the webroot. Detect an unambiguous
 // existing WordPress layout without changing the source project.
 if web=="."&&!exists(filepath.Join(source,"wp-includes","version.php")){
  var found []string
  for _,candidate:=range []string{"web","web/wp","wordpress","public","public/wp","public_html","docroot","htdocs"}{
   if exists(filepath.Join(source,candidate,"wp-includes","version.php")){found=append(found,candidate)}
  }
  if len(found)==1{web=found[0]}else if len(found)>1{return v,"",fmt.Errorf("multiple possible local WordPress document roots")}
 }
 return v,web,nil
}
func localExcluded(name string)bool{
 return name==".git"||strings.HasPrefix(name,".lando")||strings.HasPrefix(name,".env")||name=="auth.json"||name==".npmrc"||name=="wp-config.php"||name=="debug.log"||strings.HasSuffix(name,".sql")||strings.HasSuffix(name,".sql.gz")
}
func localCopy(ctx context.Context,source,dest string)error{
 return filepath.WalkDir(source,func(p string,d fs.DirEntry,err error)error{
  if err!=nil{return err};if err=ctx.Err();err!=nil{return err}
  rel,err:=filepath.Rel(source,p);if err!=nil{return err}
  if rel!="."&&localExcluded(d.Name()){if d.IsDir(){return filepath.SkipDir};return nil}
  target:=filepath.Join(dest,rel)
  if d.IsDir(){return os.MkdirAll(target,0755)}
  if d.Type()&os.ModeSymlink!=0{
   link,err:=os.Readlink(p);if err!=nil{return err}
   absolute:=link;if !filepath.IsAbs(absolute){absolute=filepath.Join(filepath.Dir(p),link)};absolute=filepath.Clean(absolute)
   resolved,err:=filepath.EvalSymlinks(absolute);if err!=nil{return fmt.Errorf("unresolved symlink %s: %w",rel,err)}
   for _,path:=range []string{absolute,resolved}{
    if !localInside(source,path){return fmt.Errorf("symlink leaves project: %s",rel)}
    relative,_:=filepath.Rel(source,path);for _,part:=range strings.Split(relative,string(os.PathSeparator)){if localExcluded(part){return fmt.Errorf("symlink points to excluded file: %s",rel)}}
   }
   destRel,_:=filepath.Rel(source,absolute);link,err=filepath.Rel(filepath.Dir(target),filepath.Join(dest,destRel));if err!=nil{return err};return os.Symlink(link,target)
  }
  info,err:=d.Info();if err!=nil{return err};if !info.Mode().IsRegular(){return fmt.Errorf("unsupported source file: %s",rel)}
  in,err:=os.Open(p);if err!=nil{return err};defer in.Close()
  out,err:=os.OpenFile(target,os.O_CREATE|os.O_EXCL|os.O_WRONLY,info.Mode().Perm()|0600);if err!=nil{return err}
  _,err=io.Copy(out,cancelReader{ctx,in});return errors.Join(err,out.Close())
 })
}
func localWP(ctx context.Context,r Runtime,s Site,web string,args ...string)(string,error){return r.wp(ctx,s,append([]string{"--path=/var/www/html/"+web},args...)...)}
func localDocker(ctx context.Context)error{
 if host:=os.Getenv("DOCKER_HOST");host!=""&&!strings.HasPrefix(host,"unix://"){return fmt.Errorf("a local Unix Docker socket is required")}
 c:=exec.CommandContext(ctx,"docker","context","inspect","--format","{{.Endpoints.docker.Host}}");b,err:=c.Output()
 if err!=nil{return fmt.Errorf("cannot verify Docker context: %w",err)}
 if !strings.HasPrefix(strings.TrimSpace(string(b)),"unix://"){return fmt.Errorf("a local Unix Docker context is required")};return nil
}
func localPrepare(ctx context.Context,r Runtime,s *Site,source,web string,verbose bool)error{
 fmt.Println("Preparing isolated local project files...")
 if localInside(source,r.dir(*s)){return fmt.Errorf("project directory must not contain sandbox storage")}
 if err:=localCopy(ctx,source,r.web(*s));err!=nil{return err}
 fmt.Println("Exporting the existing local Lando database...")
 filename:="wps-local-"+token()+".sql";base:=filepath.Join(source,filename)
 defer os.Remove(base);defer os.Remove(base+".gz")
 if _,err:=r.exec.Run(ctx,source,nil,nil,"lando","db-export",filename);err!=nil{return err}
 dump:=base+".gz";if !exists(dump){dump=base}
 in,err:=os.Open(dump);if err!=nil{return err};defer in.Close()
 info,err:=in.Stat();if err!=nil||info.Size()==0{return fmt.Errorf("empty or unreadable local SQL export")}
 s.Dump=filepath.Join(r.dir(*s),filepath.Base(dump))
 out,err:=os.OpenFile(s.Dump,os.O_CREATE|os.O_EXCL|os.O_WRONLY,0600);if err!=nil{return err}
 _,err=io.Copy(out,cancelReader{ctx,in});if err=errors.Join(err,out.Close());err!=nil{return err}
 s.TablePrefix,err=importPrefix(ctx,filepath.Join(source,web,"wp-config.php"),s.Dump);if err!=nil{return err}
 return localStartRuntime(ctx,r,s,web,true,verbose)
}

// Project locks cover the entire foreground lifetime. The registry lock only
// covers port allocation and publishing records, allowing parallel provisioning.
func localLock(ctx context.Context,path string,wait bool)(*os.File,error){
 if err:=ctx.Err();err!=nil{return nil,err}
 f,err:=os.OpenFile(path,os.O_CREATE|os.O_RDWR,0600);if err!=nil{return nil,err}
 for{
  err=syscall.Flock(int(f.Fd()),syscall.LOCK_EX|syscall.LOCK_NB)
  if err==nil{return f,nil}
  if !errors.Is(err,syscall.EWOULDBLOCK)&&!errors.Is(err,syscall.EAGAIN){f.Close();return nil,err}
  if !wait{f.Close();return nil,err}
  select{case <-ctx.Done():f.Close();return nil,ctx.Err();case <-time.After(150*time.Millisecond):}
 }
}
func localReadRecord(path,source string)(localRecord,bool,error){
 var rec localRecord;b,err:=os.ReadFile(path)
 if os.IsNotExist(err){return rec,false,nil};if err!=nil{return rec,false,err}
 if err=json.Unmarshal(b,&rec);err!=nil{return rec,false,err}
 if !validID(rec.Site.ID)||rec.Site.Port<1||rec.Site.Port>65535||!filepath.IsAbs(rec.Source)||!localSafeRelative(rec.Webroot)||!safeWebroot.MatchString(rec.Webroot)||(source!=""&&rec.Source!=source){return rec,false,fmt.Errorf("invalid local instance record: %s",filepath.Base(path))}
 return rec,true,nil
}
func localRecords(root string,includePending bool)([]localRecord,error){
 patterns:=[]string{"record-*.json"};if includePending{patterns=append(patterns,"pending-*.json")}
 var records []localRecord
 for _,pattern:=range patterns{paths,err:=filepath.Glob(filepath.Join(root,pattern));if err!=nil{return nil,err};for _,path:=range paths{rec,found,err:=localReadRecord(path,"");if err!=nil{return nil,err};if found{records=append(records,rec)}}}
 return records,nil
}
func localReserve(ctx context.Context,r Runtime,source,web,pending string,v Versions)(localRecord,error){
 lock,err:=localLock(ctx,filepath.Join(r.root,"lock"),true);if err!=nil{return localRecord{},err};defer lock.Close()
 records,err:=localRecords(r.root,true);if err!=nil{return localRecord{},err}
 sites:=map[string]*Site{};for _,rec:=range records{copy:=rec.Site;sites[copy.ID]=&copy}
 port,err:=choosePort(sites);if err!=nil{return localRecord{},err}
 s:=Site{ID:"wps-"+token(),Name:filepath.Base(source),Port:port,Password:token(),Versions:v,SourceType:"folder",Source:source}
 rec:=localRecord{source,s,web}
 if err=os.MkdirAll(r.dir(s),0700);err!=nil{return localRecord{},err}
 if err=localWrite(pending,rec);err!=nil{return localRecord{},err};return rec,nil
}
func localRemove(path string)error{err:=os.Remove(path);if os.IsNotExist(err){return nil};return err}
func localCleanPending(r Runtime,path,source string)error{
 rec,found,err:=localReadRecord(path,source);if err!=nil||!found{return err}
 if x,ok:=r.exec.(*localExecutor);ok{x.addSecret(rec.Site.Password);x.addSecret(rec.Site.AdminPassword)}
 if err=r.cleanup(rec.Site);err!=nil{return fmt.Errorf("previous preparation could not be stopped: %w",err)}
 return localRemove(path)
}
func localRequestStop(ctx context.Context,r Runtime,lockPath,stopPath,record,pending,source string)error{
 for{
  lock,err:=localLock(ctx,lockPath,false)
  if err==nil{
   defer lock.Close();defer localRemove(stopPath)
   pendingErr:=localCleanPending(r,pending,source)
   rec,found,readErr:=localReadRecord(record,source);if readErr!=nil{return errors.Join(pendingErr,readErr)}
   if !found{if pendingErr!=nil{return pendingErr};fmt.Println("No active sandbox for this project.");return nil}
   if x,ok:=r.exec.(*localExecutor);ok{x.addSecret(rec.Site.Password);x.addSecret(rec.Site.AdminPassword)}
   if err=errors.Join(pendingErr,r.cleanup(rec.Site));err!=nil{return err};fmt.Println("Stopped:",rec.Site.Name);return nil
  }
  if !errors.Is(err,syscall.EWOULDBLOCK)&&!errors.Is(err,syscall.EAGAIN){return err}
  if err=os.WriteFile(stopPath,[]byte("stop\n"),0600);err!=nil{return err}
  select{case <-ctx.Done():return ctx.Err();case <-time.After(250*time.Millisecond):}
 }
}
func localWatchStop(ctx context.Context,cancel context.CancelFunc,path string){
 ticker:=time.NewTicker(200*time.Millisecond);defer ticker.Stop()
 for{select{case <-ctx.Done():return;case <-ticker.C:if exists(path){cancel();return}}}
}
func localForeground(ctx context.Context,r Runtime,s Site,verbose bool)error{
 fmt.Printf("\nHost: 127.0.0.1\nPort: %d\nURL: %s\nWorking copy: %s\nWordPress debug log: %s\nPress Ctrl+C to stop this instance.\n\n",s.Port,s.URL(),r.web(s),localDebugLog(r,s))
 child,cancel:=context.WithCancel(ctx);defer cancel()
 var logsDone []chan struct{}
 if verbose{
  stream:=func(fn func()error){done:=make(chan struct{});logsDone=append(logsDone,done);go func(){defer close(done);if err:=fn();err!=nil&&child.Err()==nil{fmt.Fprintln(os.Stderr,"Log stream:",redact(err.Error(),s))}}()}
  stream(func()error{_,err:=r.compose(child,s,nil,os.Stdout,"logs","--follow","--tail","50","web","db");return err})
  stream(func()error{_,err:=r.exec.Run(child,"",nil,os.Stdout,"tail","-n","50","-F","--",localDebugLog(r,s));return err})
 }
 defer func(){cancel();for _,done:=range logsDone{<-done}}()
 quiet:=Runtime{root:r.root,exec:Commands{}}
 ticker:=time.NewTicker(3*time.Second);defer ticker.Stop()
 for{select{case <-ctx.Done():return nil;case <-ticker.C:
  out,err:=quiet.compose(ctx,s,nil,nil,"ps","--status","running","--services");if ctx.Err()!=nil{return nil};if err!=nil{return err}
  fields:=strings.Fields(out);if !contains(fields,"web")||!contains(fields,"db"){return fmt.Errorf("a sandbox service stopped unexpectedly")}
 }}
}
type localOptions struct{action,source string;verbose bool}
func localParse(args []string)(localOptions,error){
 opt:=localOptions{action:"start",source:"."};actionSet,sourceSet:=false,false
 for _,arg:=range args{switch arg{
 case "-v","--verbose":opt.verbose=true
 case "--refresh","refresh","start","stop","list":action:=strings.TrimPrefix(arg,"--");if actionSet&&opt.action!=action{return opt,fmt.Errorf("choose one action")};opt.action,actionSet=action,true
 default:if strings.HasPrefix(arg,"-")||sourceSet{return opt,fmt.Errorf("usage: wp-sandbox [--verbose] [--refresh|stop|list] [project-directory]")};opt.source,sourceSet=arg,true
 }}
 return opt,nil
}

// LocalCLI owns the foreground lifetime of a single project, including cleanup.
// Desktop installations retain their existing independent state.
func LocalCLI(parent context.Context,args []string)(result error){
 opt,err:=localParse(args);if err!=nil{return err}
 home,err:=os.UserConfigDir();if err!=nil{return err}
 root:=filepath.Join(home,"wordpress-sandbox-cli");if err=os.MkdirAll(root,0700);err!=nil{return err}
 if err=localDocker(parent);err!=nil{return err}
 executor:=&localExecutor{verbose:opt.verbose};r:=Runtime{root:root,exec:executor}
 defer func(){if result!=nil{result=fmt.Errorf("%s",executor.redact(result.Error()))}}()
 if opt.action=="list"{
  records,err:=localRecords(root,false);if err!=nil{return err};quiet:=Runtime{root:root,exec:Commands{}}
  for _,rec:=range records{status:="stopped";out,err:=quiet.compose(parent,rec.Site,nil,nil,"ps","--status","running","--services");fields:=strings.Fields(out);if err!=nil{status="unknown"}else if contains(fields,"web")&&contains(fields,"db"){status="running"};fmt.Printf("%s\t%s\t%s\t%s\n",rec.Site.Name,status,rec.Site.URL(),rec.Source)};return nil
 }
 source,err:=localSource(opt.source);if err!=nil{return err}
 key:=fmt.Sprintf("%x",sha256.Sum256([]byte(source)))
 lockPath:=filepath.Join(root,"project-"+key+".lock");stopPath:=filepath.Join(root,"stop-"+key);record:=filepath.Join(root,"record-"+key+".json");pending:=filepath.Join(root,"pending-"+key+".json")
 if opt.action=="stop"{return localRequestStop(parent,r,lockPath,stopPath,record,pending,source)}
 lock,err:=localLock(parent,lockPath,false);if err!=nil{if errors.Is(err,syscall.EWOULDBLOCK)||errors.Is(err,syscall.EAGAIN){return fmt.Errorf("this project's sandbox is already running; stop it with Ctrl+C or wp-sandbox stop")};return err}
 defer lock.Close();if err=localRemove(stopPath);err!=nil{return err};defer localRemove(stopPath)
 ctx,cancel:=context.WithCancel(parent);defer cancel();go localWatchStop(ctx,cancel,stopPath)
 if err=localCleanPending(r,pending,source);err!=nil{return err}
 rec,found,err:=localReadRecord(record,source);if err!=nil{return err}
 if found{executor.addSecret(rec.Site.Password);executor.addSecret(rec.Site.AdminPassword);if err=r.cleanup(rec.Site);err!=nil{return err}}
 if ctx.Err()!=nil{return nil}
 var active Site;var ownsPending bool
 defer func(){
  if active.ID!=""{fmt.Println("Stopping sandbox services...");cleanupErr:=r.cleanup(active);if cleanupErr==nil&&ownsPending{cleanupErr=localRemove(pending)}
   if cleanupErr!=nil{result=errors.Join(result,fmt.Errorf("sandbox shutdown incomplete: %w",cleanupErr))}else{fmt.Println("Stopped. Local files and database retained.")}
  }
 }()
 if err=r.Check(ctx);err!=nil{if ctx.Err()!=nil{return nil};return err}
 if found&&opt.action=="start"{
  active=rec.Site;fmt.Println("Resuming existing local sandbox...")
  if err=localStartRuntime(ctx,r,&active,rec.Webroot,false,opt.verbose);err!=nil{if ctx.Err()!=nil{return nil};return err}
  rec.Site=active;if err=localWrite(record,rec);err!=nil{return err}
 }else{
  fmt.Println("Reading local Lando service configuration...")
  v,web,err:=localInfo(ctx,source);if err!=nil{if ctx.Err()!=nil{return nil};return err}
  newRec,err:=localReserve(ctx,r,source,web,pending,v);if err!=nil{if ctx.Err()!=nil{return nil};return err}
  active,ownsPending=newRec.Site,true;executor.addSecret(active.Password)
  if err=localPrepare(ctx,r,&active,source,web,opt.verbose);err!=nil{if ctx.Err()!=nil{return nil};return err}
  newRec.Site=active;registry,err:=localLock(ctx,filepath.Join(root,"lock"),true);if err!=nil{if ctx.Err()!=nil{return nil};return err}
  err=localWrite(record,newRec);if err==nil{err=localRemove(pending)};registry.Close();if err!=nil{return err};ownsPending=false
 }
 if ctx.Err()!=nil{return nil};return localForeground(ctx,r,active,opt.verbose)
}

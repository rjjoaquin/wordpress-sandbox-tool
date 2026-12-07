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
 "sort"
 "strconv"
 "strings"
 "sync"
 "time"
)

// Stream requested diagnostics without exposing database credentials or SQL.
type localExecutor struct{verbose bool;mu sync.Mutex;secrets []string}
func(x *localExecutor)addSecret(value string){if value==""{return};x.mu.Lock();defer x.mu.Unlock();x.secrets=append(x.secrets,value)}
func(x *localExecutor)redact(value string)string{x.mu.Lock();defer x.mu.Unlock();for _,secret:=range x.secrets{value=strings.ReplaceAll(value,secret,"[redacted]")};return value}
func(x *localExecutor)say(value string){x.mu.Lock();defer x.mu.Unlock();fmt.Fprintln(os.Stderr,value)}
type localLogWriter struct{x *localExecutor;mu sync.Mutex;line []byte;dropping bool;target io.Writer}
func(w *localLogWriter)flushLine(){if w.dropping{fmt.Fprintln(w.target,"[long diagnostic line omitted]")}else if len(w.line)>0{fmt.Fprint(w.target,w.x.redact(string(w.line)))};w.line=nil;w.dropping=false}
func(w *localLogWriter)Write(p []byte)(int,error){
 w.mu.Lock();defer w.mu.Unlock();n:=len(p)
 for len(p)>0{i:=bytes.IndexByte(p,'\n');end:=len(p);if i>=0{end=i+1};if !w.dropping{if len(w.line)+end>65536{w.line=nil;w.dropping=true}else{w.line=append(w.line,p[:end]...)}};p=p[end:];if i>=0{w.flushLine()}}
 return n,nil
}
func(w *localLogWriter)Close(){w.mu.Lock();defer w.mu.Unlock();w.flushLine()}
func localCommandLabel(name string,args []string)string{
 if name=="lando"&&len(args)>0{return name+" "+args[0]}
 if name=="docker"&&len(args)>0{if args[0]=="compose"&&len(args)>5{return "docker compose "+args[5]};if len(args)>1&&contains([]string{"buildx","image","context"},args[0]){return "docker "+args[0]+" "+args[1]};return "docker "+args[0]};return name
}
func(x *localExecutor)Run(ctx context.Context,dir string,input io.Reader,output io.Writer,name string,args ...string)(string,error){
 if err:=ctx.Err();err!=nil{return "",err}
 cmd:=exec.CommandContext(ctx,name,args...);cmd.Dir,cmd.Stdin=dir,input;cmd.Env=append(os.Environ(),"GIT_TERMINAL_PROMPT=0")
 var stdout,stderr tailBuffer;cmd.Stdout=&stdout;cmd.Stderr=&stderr;if output!=nil{cmd.Stdout=output}
 if x.verbose{
  x.say("[verbose] "+localCommandLabel(name,args))
  logErr:=&localLogWriter{x:x,target:os.Stderr};defer logErr.Close();cmd.Stderr=io.MultiWriter(&stderr,logErr)
  if output==nil||output==os.Stdout{logOut:=&localLogWriter{x:x,target:os.Stdout};defer logOut.Close();cmd.Stdout=io.MultiWriter(&stdout,logOut)}
 }
 prepareCommand(cmd);cmd.WaitDelay=3*time.Second
 if err:=cmd.Start();err!=nil{return "",fmt.Errorf("%s: %w",name,err)}
 cleanup,err:=containCommand(cmd);if err!=nil{_=cmd.Process.Kill();_=cmd.Wait();return "",err};defer cleanup()
 if err=cmd.Wait();err!=nil{if ctx.Err()!=nil{return "",ctx.Err()};return "",fmt.Errorf("%s failed: %s",localCommandLabel(name,args),x.redact(strings.TrimSpace(stderr.String()+"\n"+stdout.String())))}
 return strings.TrimSpace(stdout.String()),nil
}
type localPackage struct{Name string `json:"name"`;Version string `json:"version"`;Require map[string]string `json:"require"`;Provide map[string]string `json:"provide"`;Replace map[string]string `json:"replace"`}
type localManifest struct{Require map[string]string `json:"require"`;Dev map[string]string `json:"require-dev"`}
type localComposerLock struct{Packages []localPackage `json:"packages"`;Dev []localPackage `json:"packages-dev"`;Platform map[string]string `json:"platform"`;PlatformDev map[string]string `json:"platform-dev"`}
type localNodeManifest struct{Dependencies map[string]string `json:"dependencies"`;DevDependencies map[string]string `json:"devDependencies"`}
type localDependency struct{dir string;composer,node,blankLock bool;reason []string}
type localPlan struct{dirs []localDependency;extensions map[string]string}
func localReadJSON(path string,target any)(bool,error){
 b,err:=os.ReadFile(path);if os.IsNotExist(err){return false,nil};if err!=nil{return false,err}
 if len(bytes.TrimSpace(b))==0||bytes.Equal(bytes.TrimSpace(b),[]byte("null")){return false,nil}
 if err=json.Unmarshal(b,target);err!=nil{return false,fmt.Errorf("invalid %s: %w",filepath.Base(path),err)};return true,nil
}
func localInstalled(dir string)([]localPackage,bool,error){
 path:=filepath.Join(dir,"vendor","composer","installed.json");b,err:=os.ReadFile(path);if os.IsNotExist(err){return nil,false,nil};if err!=nil{return nil,false,err};b=bytes.TrimSpace(b);if len(b)==0{return nil,false,nil}
 var packages []localPackage
 if b[0]=='['{err=json.Unmarshal(b,&packages)}else{var installed struct{Packages []localPackage `json:"packages"`};err=json.Unmarshal(b,&installed);packages=installed.Packages}
 if err!=nil{return nil,false,fmt.Errorf("invalid vendor/composer/installed.json: %w",err)};return packages,true,nil
}
func localPlatform(name string)bool{return name=="php"||strings.HasPrefix(name,"php-")||strings.HasPrefix(name,"ext-")||strings.HasPrefix(name,"lib-")||strings.HasPrefix(name,"composer-")}
func localExtensions(dst map[string]string,requirements map[string]string){for name,value:=range requirements{if strings.HasPrefix(name,"ext-"){dst[name]=value}}}
func localVersionEqual(a,b string)bool{return strings.TrimPrefix(a,"v")==strings.TrimPrefix(b,"v")}
func localComposerPlan(dir string,plan *localPlan,d *localDependency)error{
 var manifest localManifest;hasManifest,err:=localReadJSON(filepath.Join(dir,"composer.json"),&manifest);if err!=nil{return err}
 var lock localComposerLock;lockPath:=filepath.Join(dir,"composer.lock");hasLock,err:=localReadJSON(lockPath,&lock);if err!=nil{return err}
 installed,hasInstalled,err:=localInstalled(dir);if err!=nil{return err};hasVendor:=exists(filepath.Join(dir,"vendor","autoload.php"))
 localExtensions(plan.extensions,manifest.Require);localExtensions(plan.extensions,manifest.Dev);localExtensions(plan.extensions,lock.Platform);localExtensions(plan.extensions,lock.PlatformDev)
 locked:=append(append([]localPackage{},lock.Packages...),lock.Dev...)
 for _,pkg:=range locked{localExtensions(plan.extensions,pkg.Require)};for _,pkg:=range installed{localExtensions(plan.extensions,pkg.Require)}
 declared:=map[string]bool{};for name:=range manifest.Require{if !localPlatform(name){declared[name]=true}};for name:=range manifest.Dev{if !localPlatform(name){declared[name]=true}}
 available:=map[string]string{};provided:=map[string]bool{}
 for _,pkg:=range installed{available[pkg.Name]=pkg.Version;for name:=range pkg.Provide{provided[name]=true};for name:=range pkg.Replace{provided[name]=true}}
 missing:=false;for name:=range declared{if _,ok:=available[name];!ok&&!provided[name]{missing=true}}
 for _,pkg:=range locked{if version,ok:=available[pkg.Name];!ok||!localVersionEqual(version,pkg.Version){missing=true}}
 if len(declared)==0&&len(locked)==0{
  if hasVendor||hasInstalled{d.reason=append(d.reason,"no declared Composer packages; using existing vendor files and installed metadata")}else{d.reason=append(d.reason,"no declared Composer packages; using existing WordPress files and database inventory")};return nil
 }
 if !hasManifest||len(declared)==0{
  d.reason=append(d.reason,"Composer manifest missing or empty; inspecting locked and installed metadata without guessing packages")
  if missing||!hasVendor{d.reason=append(d.reason,"warning: locked packages are not fully represented in existing vendor files")};return nil
 }
 if hasVendor&&!hasInstalled&&len(locked)==0{d.reason=append(d.reason,"existing vendor autoloader without installed metadata; retaining current files");return nil}
 if hasVendor&&!missing{d.reason=append(d.reason,"existing Composer packages satisfy the local inventory; retaining vendor files");return nil}
 d.composer=true;d.blankLock=exists(lockPath)&&(!hasLock||len(locked)==0)
 if d.blankLock{d.reason=append(d.reason,"empty local lock; resolving declared packages only in the working copy")}
 d.reason=append(d.reason,"installing missing declared Composer dependencies");return nil
}
func localNodePlan(dir string,d *localDependency)error{
 var manifest localNodeManifest;has,err:=localReadJSON(filepath.Join(dir,"package.json"),&manifest);if err!=nil{return err}
 if !has||len(manifest.Dependencies)+len(manifest.DevDependencies)==0{if exists(filepath.Join(dir,"node_modules")){d.reason=append(d.reason,"retaining existing Node modules")};return nil}
 if exists(filepath.Join(dir,".pnp.cjs"))||exists(filepath.Join(dir,".pnp.js")){d.reason=append(d.reason,"retaining existing Yarn PnP files");return nil}
 missing:=false;for _,requirements:=range []map[string]string{manifest.Dependencies,manifest.DevDependencies}{for name:=range requirements{if !localSafeRelative(name)||!exists(filepath.Join(dir,"node_modules",filepath.FromSlash(name),"package.json")){missing=true}}}
 d.node=missing;if missing{d.reason=append(d.reason,"installing missing declared Node dependencies without build scripts")}else{d.reason=append(d.reason,"retaining existing Node modules")};return nil
}
func localDependencyPlan(ctx context.Context,root string)(localPlan,error){
 plan:=localPlan{extensions:map[string]string{}}
 err:=filepath.WalkDir(root,func(path string,d fs.DirEntry,err error)error{
  if err!=nil{return err};if err=ctx.Err();err!=nil{return err};if !d.IsDir(){return nil}
  if path!=root&&contains([]string{"vendor","node_modules",".git","uploads","wp-admin","wp-includes",".yarn"},d.Name()){return filepath.SkipDir}
  hasFiles:=path==root;for _,name:=range []string{"composer.json","composer.lock","vendor","package.json","node_modules"}{if exists(filepath.Join(path,name)){hasFiles=true;break}}
  if !hasFiles{return nil};rel,err:=filepath.Rel(root,path);if err!=nil{return err};dep:=localDependency{dir:filepath.ToSlash(rel)}
  if err=localComposerPlan(path,&plan,&dep);err!=nil{return fmt.Errorf("%s: %w",rel,err)};if err=localNodePlan(path,&dep);err!=nil{return fmt.Errorf("%s: %w",rel,err)};plan.dirs=append(plan.dirs,dep);return nil
 });return plan,err
}
func localDebugLog(r Runtime,s Site)string{return filepath.Join(r.dir(s),"logs","debug.log")}
func localDebugFiles(r Runtime,s Site)(string,error){
 logPath:=localDebugLog(r,s);if err:=os.MkdirAll(filepath.Dir(logPath),0700);err!=nil{return "",err}
 f,err:=os.OpenFile(logPath,os.O_CREATE|os.O_APPEND|os.O_WRONLY,0600);if err!=nil{return "",err};if err=f.Close();err!=nil{return "",err};if err=os.Chmod(logPath,0600);err!=nil{return "",err}
 ini:=filepath.Join(r.dir(s),"sandbox-debug.ini");err=os.WriteFile(ini,[]byte("log_errors=On\nerror_log=/var/log/wp-sandbox/debug.log\ndisplay_errors=Off\ndisplay_startup_errors=Off\nerror_reporting=E_ALL\n"),0600);return ini,err
}
func localRuntimeFiles(r Runtime,s Site,web string,plan localPlan)error{
 // Reuse the existing PHP/Apache and database runtime definitions.
 base:=s;base.WorkDirs=nil;if err:=r.write(base);err!=nil{return err}
 p:=filepath.Join(r.dir(s),"compose.json");b,err:=os.ReadFile(p);if err!=nil{return err};var cfg map[string]any;if err=json.Unmarshal(b,&cfg);err!=nil{return err}
 services:=cfg["services"].(map[string]any);w:=services["web"].(map[string]any)
 tmp,err:=os.MkdirTemp(r.dir(s),".extensions-");if err!=nil{return err};defer os.RemoveAll(tmp)
 if err=localWrite(filepath.Join(tmp,"composer.json"),map[string]any{"require":plan.extensions});err!=nil{return err}
 extra,err:=projectExtensions(tmp,[]string{"."},s.Versions.PHP);if err!=nil{return err}
 dockerPath:=filepath.Join(r.dir(s),"Dockerfile");dockerfile,err:=os.ReadFile(dockerPath);if err!=nil{return err};dockerfile=append(dockerfile,[]byte(extra)...);if err=os.WriteFile(dockerPath,dockerfile,0600);err!=nil{return err}
 uid,gid:=os.Getuid(),os.Getgid();if uid<=0{uid=1000};if gid<=0{gid=1000}
 w["image"]=fmt.Sprintf("wpsandbox/%s:%x",s.ID,sha256.Sum256([]byte(string(dockerfile)+s.Versions.PHP+strconv.Itoa(uid)+":"+strconv.Itoa(gid))))
 doc:="/var/www/html/"+web;conf:=filepath.Join(r.dir(s),"apache-site.conf")
 vhost:=fmt.Sprintf("<VirtualHost *:80>\n DocumentRoot \"%s\"\n <Directory \"%s\">\n AllowOverride All\n Require all granted\n </Directory>\n <FilesMatch \"^(debug\\.log|\\.env.*|auth\\.json|\\.npmrc|.*\\.sql(\\.gz)?)$\">\n Require all denied\n </FilesMatch>\n</VirtualHost>\n",doc,doc)
 if err=os.WriteFile(conf,[]byte(vhost),0600);err!=nil{return err}
 ini,err:=localDebugFiles(r,s);if err!=nil{return err}
 volumes:=w["volumes"].([]any);sourceVolume:=volumes[0]
 w["volumes"]=append(volumes,map[string]any{"type":"bind","source":conf,"target":"/etc/apache2/sites-enabled/000-default.conf","read_only":true},map[string]any{"type":"bind","source":ini,"target":"/usr/local/etc/php/conf.d/zz-sandbox-debug.ini","read_only":true},map[string]any{"type":"bind","source":filepath.Dir(localDebugLog(r,s)),"target":"/var/log/wp-sandbox"})
 for i,dep:=range plan.dirs{if !dep.node{continue};services[fmt.Sprintf("node%d",i)]=map[string]any{"image":"node:"+nodeVersion(filepath.Join(r.web(s),filepath.FromSlash(dep.dir))),"labels":map[string]string{"io.wpsandbox.site":s.ID},"init":true,"restart":"no","profiles":[]string{"tools"},"user":fmt.Sprintf("%d:%d",uid,gid),"environment":map[string]string{"HOME":"/tmp","COREPACK_HOME":"/tmp/corepack"},"volumes":[]any{sourceVolume},"working_dir":"/var/www/html"}}
 return localWrite(p,cfg)
}
func localRuntimeImage(ctx context.Context,r Runtime,s Site)(result error){
 b,err:=os.ReadFile(filepath.Join(r.dir(s),"compose.json"));if err!=nil{return err}
 var cfg struct{Services map[string]struct{Image string `json:"image"`} `json:"services"`};if err=json.Unmarshal(b,&cfg);err!=nil{return err};image:=cfg.Services["web"].Image
 if _,err=r.exec.Run(ctx,"",nil,nil,"docker","image","inspect","--format","{{.Id}}",image);err==nil{return nil}
 fmt.Println("Preparing local PHP runtime image...")
 if _,err=r.exec.Run(ctx,"",nil,nil,"docker","buildx","create","--name",s.ID,"--driver","docker-container","--driver-opt","default-load=true");err!=nil{return err}
 defer func(){cleanupCtx,cancel:=context.WithTimeout(context.Background(),45*time.Second);defer cancel();result=errors.Join(result,r.cleanupBuilder(cleanupCtx,s))}()
 _,err=r.compose(ctx,s,nil,nil,"build","--builder",s.ID,"web");return err
}
func localInstallDependencies(ctx context.Context,r Runtime,s Site,plan localPlan,verbose bool)error{
 for i,dep:=range plan.dirs{
  dir:=filepath.Join(r.web(s),filepath.FromSlash(dep.dir));work:="/var/www/html/"+dep.dir
  for _,reason:=range dep.reason{if verbose||strings.HasPrefix(reason,"warning:"){fmt.Printf("Dependencies [%s]: %s\n",dep.dir,reason)}}
  if dep.composer{
   fmt.Printf("Installing Composer dependencies [%s]...\n",dep.dir)
   if dep.blankLock{if err:=localRemove(filepath.Join(dir,"composer.lock"));err!=nil{return err}}
   args:=[]string{"run","--rm","--no-deps","-T","--user","www-data","--workdir",work,"web","composer","install","--no-interaction","--prefer-dist","--no-scripts"}
   if _,err:=r.compose(ctx,s,nil,nil,args...);err!=nil{return err}
  }
  if dep.node{
   fmt.Printf("Installing Node dependencies [%s]...\n",dep.dir);args:=[]string{"run","--rm","--no-deps","-T","--workdir",work,fmt.Sprintf("node%d",i)}
   if exists(filepath.Join(dir,"pnpm-lock.yaml")){args=append(args,"corepack","pnpm","install","--frozen-lockfile","--ignore-scripts")}else if exists(filepath.Join(dir,"yarn.lock")){
    lock,err:=os.ReadFile(filepath.Join(dir,"yarn.lock"));if err!=nil{return err};if bytes.Contains(lock,[]byte("__metadata:")){args=append(args,"env","YARN_ENABLE_SCRIPTS=false","corepack","yarn","install","--immutable")}else{args=append(args,"corepack","yarn","install","--frozen-lockfile","--ignore-scripts")}
   }else if exists(filepath.Join(dir,"package-lock.json")){args=append(args,"npm","ci","--ignore-scripts","--no-audit","--no-fund")}else{args=append(args,"npm","install","--ignore-scripts","--no-audit","--no-fund")}
   if _,err:=r.compose(ctx,s,nil,nil,args...);err!=nil{return err}
  }
 };return nil
}
func localRestrict(ctx context.Context,r Runtime,s Site)error{
 p:=filepath.Join(r.dir(s),"compose.json");b,err:=os.ReadFile(p);if err!=nil{return err};var cfg map[string]any;if err=json.Unmarshal(b,&cfg);err!=nil{return err}
 if _,err=r.compose(ctx,s,nil,nil,"down","--remove-orphans");err!=nil{return err}
 cfg["networks"]=map[string]any{"default":map[string]any{"internal":true}};if err=localWrite(p,cfg);err!=nil{return err}
 _,err=r.compose(ctx,s,nil,nil,"up","--detach","--no-build","--wait","--wait-timeout","240","db","web");return err
}
func localConfigureWP(ctx context.Context,r Runtime,s Site,web string,fresh bool)error{
 root:=filepath.Join(r.web(s),web)
 if fresh||!exists(filepath.Join(root,"wp-config.php")){
  if _,err:=localWP(ctx,r,s,web,"config","create","--dbname=wordpress","--dbuser=wordpress","--dbpass="+s.Password,"--dbhost=db","--dbprefix="+s.TablePrefix,"--skip-check","--force");err!=nil{return err}
 }else{for _,pair:=range [][2]string{{"DB_NAME","wordpress"},{"DB_USER","wordpress"},{"DB_PASSWORD",s.Password},{"DB_HOST","db"}}{if _,err:=localWP(ctx,r,s,web,"config","set",pair[0],pair[1],"--type=constant");err!=nil{return err}}}
 for _,setting:=range []struct{name,value string;raw bool}{{"WP_DEBUG","true",true},{"WP_DEBUG_LOG","/var/log/wp-sandbox/debug.log",false},{"WP_DEBUG_DISPLAY","false",true},{"WP_ENVIRONMENT_TYPE","local",false}}{
  args:=[]string{"config","set",setting.name,setting.value,"--type=constant"};if setting.raw{args=append(args,"--raw")};if _,err:=localWP(ctx,r,s,web,args...);err!=nil{return err}
 };return nil
}
func localInventory(ctx context.Context,r Runtime,s Site,web string,verbose bool)error{
 root:=filepath.Join(r.web(s),web);version,err:=localWP(ctx,r,s,web,"core","version");if err!=nil{return err};fmt.Println("WordPress core:",version)
 if dbVersion,err:=localWP(ctx,r,s,web,"option","get","db_version");err==nil{if verbose{fmt.Println("Database schema version:",dbVersion)}}else if ctx.Err()!=nil{return ctx.Err()}
 raw,err:=localWP(ctx,r,s,web,"option","get","active_plugins","--format=json")
 if err!=nil{if ctx.Err()!=nil{return ctx.Err()};fmt.Println("Warning: could not read active plugin inventory from the local database.")}else{
  var plugins []string;if err=json.Unmarshal([]byte(raw),&plugins);err!=nil{fmt.Println("Warning: local active plugin inventory could not be decoded.")}else{sort.Strings(plugins);fmt.Printf("Active plugins in local database: %d\n",len(plugins));for _,plugin:=range plugins{path:=filepath.FromSlash(plugin);if !localSafeRelative(path)||!exists(filepath.Join(root,"wp-content","plugins",path)){fmt.Printf("Warning: active plugin missing from local files: %q\n",plugin)}else if verbose{fmt.Printf("Plugin present: %s\n",plugin)}}}
 }
 checked:=map[string]bool{};for _,option:=range []string{"stylesheet","template"}{theme,err:=localWP(ctx,r,s,web,"option","get",option);if err!=nil{if ctx.Err()!=nil{return ctx.Err()};fmt.Printf("Warning: could not read local theme %s.\n",option);continue};if checked[theme]{continue};checked[theme]=true;path:=filepath.FromSlash(theme);if !localSafeRelative(path)||!exists(filepath.Join(root,"wp-content","themes",path,"style.css")){fmt.Printf("Warning: active theme missing from local files: %q\n",theme)}else{fmt.Printf("Active theme: %s\n",theme)}}
 return nil
}
func localStartRuntime(ctx context.Context,r Runtime,s *Site,web string,fresh,verbose bool)error{
 fmt.Println("Inspecting local dependency manifests and installed files...")
 plan,err:=localDependencyPlan(ctx,r.web(*s));if err!=nil{return err};s.WorkDirs=nil;for _,dep:=range plan.dirs{s.WorkDirs=append(s.WorkDirs,dep.dir)}
 if verbose&&len(plan.extensions)>0{var names []string;for name:=range plan.extensions{names=append(names,name)};sort.Strings(names);fmt.Println("Detected PHP extensions:",strings.Join(names,", "))}
 if err=localRuntimeFiles(r,*s,web,plan);err!=nil{return err};if err=localRuntimeImage(ctx,r,*s);err!=nil{return err};if err=localInstallDependencies(ctx,r,*s,plan,verbose);err!=nil{return err}
 root:=filepath.Join(r.web(*s),web);if !exists(filepath.Join(root,"wp-includes","version.php")){return fmt.Errorf("WordPress core is missing from local files after dependency setup; the database cannot reconstruct missing core files")}
 fmt.Println("Starting local Apache, PHP and database...");if err=localRestrict(ctx,r,*s);err!=nil{return err};if err=localConfigureWP(ctx,r,*s,web,fresh);err!=nil{return err}
 if fresh{fmt.Println("Importing local database snapshot...");if err=r.importDB(ctx,*s,s.Dump);err!=nil{return err}}
 if _,err=localWP(ctx,r,*s,web,"core","is-installed");err!=nil{return fmt.Errorf("the local database is not a readable WordPress installation: %w",err)}
 if fresh{for _,option:=range []string{"home","siteurl"}{old,err:=localWP(ctx,r,*s,web,"option","get",option);if err!=nil{return err};if old!=s.URL()&&(strings.HasPrefix(old,"http://")||strings.HasPrefix(old,"https://")){if _,err=localWP(ctx,r,*s,web,"search-replace",old,s.URL(),"--all-tables-with-prefix","--skip-columns=guid");err!=nil{return err}};if _,err=localWP(ctx,r,*s,web,"option","update",option,s.URL());err!=nil{return err}}}
 if err=localInventory(ctx,r,*s,web,verbose);err!=nil{return err}
 actual,err:=localWP(ctx,r,*s,web,"core","version");if err!=nil{return err};s.Versions.WordPress=actual;s.Initialized=true;s.Prepared=true;return nil
}

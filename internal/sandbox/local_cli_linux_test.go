//go:build linux

package sandbox

import (
 "context"
 "encoding/json"
 "os"
 "path/filepath"
 "strings"
 "testing"
)

func TestLocalDependencyFallback(t *testing.T){
 root:=t.TempDir()
 if err:=os.MkdirAll(filepath.Join(root,"vendor","composer"),0755);err!=nil{t.Fatal(err)}
 if err:=os.WriteFile(filepath.Join(root,"composer.json"),[]byte("{}"),0600);err!=nil{t.Fatal(err)}
 if err:=os.WriteFile(filepath.Join(root,"vendor","autoload.php"),[]byte("<?php"),0600);err!=nil{t.Fatal(err)}
 if err:=os.WriteFile(filepath.Join(root,"vendor","composer","installed.json"),[]byte("[{\"name\":\"example/package\",\"version\":\"1.0\",\"require\":{\"ext-imagick\":\"*\"}}]"),0600);err!=nil{t.Fatal(err)}
 plan,err:=localDependencyPlan(context.Background(),root);if err!=nil{t.Fatal(err)}
 if len(plan.dirs)!=1||plan.dirs[0].composer||plan.extensions["ext-imagick"]!="*"{t.Fatalf("unexpected plan: %+v",plan)}
 if err=os.WriteFile(filepath.Join(root,"composer.json"),[]byte("{\"require\":{\"example/missing\":\"1.0\"}}"),0600);err!=nil{t.Fatal(err)}
 plan,err=localDependencyPlan(context.Background(),root);if err!=nil||!plan.dirs[0].composer{t.Fatalf("missing dependency not detected: %+v, %v",plan,err)}
}
func TestLocalProjectLocksAndPorts(t *testing.T){
 root:=t.TempDir();ctx:=context.Background();r:=Runtime{root:root,exec:Commands{}}
 a,err:=localLock(ctx,filepath.Join(root,"a.lock"),false);if err!=nil{t.Fatal(err)};defer a.Close()
 if dup,err:=localLock(ctx,filepath.Join(root,"a.lock"),false);err==nil{dup.Close();t.Fatal("duplicate lock acquired")}
 b,err:=localLock(ctx,filepath.Join(root,"b.lock"),false);if err!=nil{t.Fatal(err)};defer b.Close()
 v:=Versions{PHP:"8.2",Database:"mariadb",DatabaseVersion:"10.4"}
 first,err:=localReserve(ctx,r,filepath.Join(root,"a"),".",filepath.Join(root,"pending-a.json"),v);if err!=nil{t.Fatal(err)}
 second,err:=localReserve(ctx,r,filepath.Join(root,"b"),".",filepath.Join(root,"pending-b.json"),v);if err!=nil{t.Fatal(err)}
 if first.Site.Port==second.Site.Port||first.Site.ID==second.Site.ID{t.Fatal("instance collision")}
}
func TestLocalDebugRuntime(t *testing.T){
 r:=Runtime{root:t.TempDir(),exec:Commands{}}
 s:=Site{ID:"wps-"+token(),Port:8080,Password:token(),Versions:Versions{PHP:"8.2",Database:"mariadb",DatabaseVersion:"10.4"}}
 if err:=os.MkdirAll(r.web(s),0700);err!=nil{t.Fatal(err)}
 if err:=localRuntimeFiles(r,s,"web",localPlan{extensions:map[string]string{}});err!=nil{t.Fatal(err)}
 if !exists(localDebugLog(r,s)){t.Fatal("missing debug log")}
 if localInside(r.web(s),localDebugLog(r,s)){t.Fatal("debug log in public directory")}
 b,err:=os.ReadFile(filepath.Join(r.dir(s),"compose.json"));if err!=nil{t.Fatal(err)}
 var cfg map[string]any;if err=json.Unmarshal(b,&cfg);err!=nil{t.Fatal(err)}
 if !strings.Contains(string(b),"127.0.0.1:8080:80")||!strings.Contains(string(b),"/var/log/wp-sandbox"){t.Fatal("missing local bindings")}
}

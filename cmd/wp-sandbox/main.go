//go:build linux

package main

import (
 "context"
 "fmt"
 "os"
 "os/signal"
 "syscall"

 "github.com/rjjoaquin/wordpress-sandbox-tool/internal/sandbox"
)

func main(){
 ctx,cancel:=signal.NotifyContext(context.Background(),os.Interrupt,syscall.SIGTERM)
 defer cancel()
 if err:=sandbox.LocalCLI(ctx,os.Args[1:]);err!=nil{fmt.Fprintln(os.Stderr,err);os.Exit(1)}
}

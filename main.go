//go:build desktop

package main

import (
	"context"
	"embed"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"

	"github.com/rjjoaquin/wordpress-sandbox-tool/internal/sandbox"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

//go:embed frontend/*
var frontend embed.FS

type App struct {
	ctx          context.Context
	manager      *sandbox.Manager
	mu           sync.Mutex
	ready        bool
	runtimeError string
}

type State struct {
	Sites        []sandbox.Site `json:"sites"`
	Catalog      map[string]any `json:"catalog"`
	Ready        bool           `json:"ready"`
	RuntimeError string         `json:"runtimeError"`
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	go func() {
		err := a.manager.Recover()
		if err == nil {
			if message := a.manager.RuntimeStatus(); message != "" {
				err = fmt.Errorf("%s", message)
			}
		}
		a.mu.Lock()
		a.ready = true
		if err != nil {
			a.runtimeError = err.Error()
		}
		a.mu.Unlock()
	}()
}

func (a *App) GetState() State {
	a.mu.Lock()
	ready, runtimeError := a.ready, a.runtimeError
	a.mu.Unlock()
	sites := a.manager.List()
	for i := range sites {
		sites[i].Password, sites[i].AdminPassword = "", ""
	}
	return State{sites, sandbox.Catalog(), ready, runtimeError}
}

func (a *App) CheckRuntime() string {
	message := a.manager.RuntimeStatus()
	a.mu.Lock()
	a.runtimeError = message
	a.mu.Unlock()
	return message
}

func (a *App) Create(req sandbox.CreateRequest) (string, error) { return a.manager.Create(req) }
func (a *App) Start(id string) error                            { return a.manager.Start(id) }
func (a *App) Stop(id string) error                             { return a.manager.Stop(id) }
func (a *App) StopAll() error                                   { return a.manager.StopAll() }
func (a *App) ChangeVersions(id string, versions sandbox.Versions) error {
	return a.manager.ChangeVersions(id, versions)
}

func (a *App) ChooseSource(kind string) (string, error) {
	if kind == "folder" {
		return runtime.OpenDirectoryDialog(a.ctx, runtime.OpenDialogOptions{Title: "Select project folder"})
	}
	if kind == "zip" {
		return runtime.OpenFileDialog(a.ctx, runtime.OpenDialogOptions{Title: "Select project ZIP", Filters: []runtime.FileFilter{{DisplayName: "ZIP archives", Pattern: "*.zip"}}})
	}
	return "", fmt.Errorf("select ZIP or folder first")
}

func (a *App) OpenSite(id string) error {
	for _, site := range a.manager.List() {
		if site.ID == id {
			runtime.BrowserOpenURL(a.ctx, site.URL())
			return nil
		}
	}
	return fmt.Errorf("installation not found")
}

func (a *App) beforeClose(ctx context.Context) bool {
	if err := a.manager.Shutdown(); err != nil {
		_, _ = runtime.MessageDialog(ctx, runtime.MessageDialogOptions{Type: runtime.ErrorDialog, Title: "Shutdown incomplete", Message: err.Error() + "\n\nThe application will stay open so shutdown can be retried."})
		return true
	}
	return false
}

func main() {
	dir, err := os.UserConfigDir()
	if err != nil {
		log.Fatal(err)
	}
	manager, err := sandbox.New(filepath.Join(dir, "wordpress-sandbox-tool", "installations"), sandbox.Commands{})
	if err != nil {
		log.Fatal(err)
	}
	app := &App{manager: manager}
	err = wails.Run(&options.App{
		Title: "WordPress Sandbox", Width: 1080, Height: 760, MinWidth: 760, MinHeight: 600,
		AssetServer: &assetserver.Options{Assets: frontend},
		OnStartup:   app.startup, OnBeforeClose: app.beforeClose,
		Bind:               []interface{}{app},
		SingleInstanceLock: &options.SingleInstanceLock{UniqueId: "wordpress-sandbox-tool"},
		BackgroundColour:   &options.RGBA{R: 246, G: 247, B: 249, A: 255},
	})
	if err != nil {
		log.Fatal(err)
	}
}

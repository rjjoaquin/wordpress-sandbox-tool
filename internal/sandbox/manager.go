package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

type task struct {
	cancel context.CancelFunc
	done   chan struct{}
}

type Manager struct {
	mu          sync.Mutex
	root        string
	runtime     Runtime
	sites       map[string]*Site
	tasks       map[string]*task
	stopping    map[string]bool
	stopDone    map[string]chan struct{}
	allStopping bool
	closing     bool
}

func New(root string, executor Executor) (*Manager, error) {
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	m := &Manager{root: root, runtime: Runtime{root, executor}, sites: map[string]*Site{}, tasks: map[string]*task{}, stopping: map[string]bool{}, stopDone: map[string]chan struct{}{}}
	files, err := filepath.Glob(filepath.Join(root, "wps-*", "site.json"))
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		var s Site
		if err := json.Unmarshal(b, &s); err != nil {
			return nil, fmt.Errorf("read %s: %w", file, err)
		}
		if !validID(s.ID) || filepath.Base(filepath.Dir(file)) != s.ID {
			return nil, fmt.Errorf("invalid installation ID in %s", file)
		}
		s.Status, s.Message = "unknown", "Checking previous shutdown"
		m.sites[s.ID] = &s
	}
	return m, nil
}

func validID(id string) bool {
	if !strings.HasPrefix(id, "wps-") || len(id) != 36 {
		return false
	}
	for _, c := range id[4:] {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

func (m *Manager) List() []Site {
	m.mu.Lock()
	defer m.mu.Unlock()
	sites := make([]Site, 0, len(m.sites))
	for _, s := range m.sites {
		sites = append(sites, *s)
	}
	sort.Slice(sites, func(i, j int) bool { return sites[i].Name < sites[j].Name })
	return sites
}

func (m *Manager) RuntimeStatus() string {
	if err := m.runtime.Check(context.Background()); err != nil {
		return err.Error()
	}
	return ""
}

func (m *Manager) progress(id, message string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.sites[id]; s != nil && !m.stopping[id] {
		s.Message = message
	}
}

func (m *Manager) Create(req CreateRequest) (string, error) {
	if err := validateRequest(req); err != nil {
		return "", err
	}
	m.mu.Lock()
	if m.closing || m.allStopping {
		m.mu.Unlock()
		return "", fmt.Errorf("shutdown is in progress")
	}
	port, err := choosePort(m.sites)
	if err != nil {
		m.mu.Unlock()
		return "", err
	}
	s := Site{ID: "wps-" + token(), Name: strings.TrimSpace(req.Name), Versions: req.Versions, Port: port, Password: token(), AdminUser: req.AdminUser, AdminPassword: req.AdminPassword, AdminEmail: req.AdminEmail, SourceType: req.SourceType, Source: req.Source, Status: "stopped"}
	if err := saveSite(m.root, s); err != nil {
		m.mu.Unlock()
		return "", err
	}
	m.sites[s.ID] = &s
	m.mu.Unlock()
	return s.ID, m.Start(s.ID)
}

func (m *Manager) launch(id string, fn func(context.Context, *Site) error) error {
	m.mu.Lock()
	s := m.sites[id]
	if s == nil {
		m.mu.Unlock()
		return fmt.Errorf("installation not found")
	}
	if m.closing || m.allStopping || m.stopping[id] {
		m.mu.Unlock()
		return fmt.Errorf("shutdown is in progress")
	}
	if m.tasks[id] != nil {
		m.mu.Unlock()
		return fmt.Errorf("an operation is already running for this installation")
	}
	ctx, cancel := context.WithCancel(context.Background())
	t := &task{cancel: cancel, done: make(chan struct{})}
	m.tasks[id] = t
	s.Status, s.Message = "working", "Preparing environment"
	copy := *s
	m.mu.Unlock()
	go func() {
		defer cancel()
		err := fn(ctx, &copy)
		if err != nil && !errors.Is(err, context.Canceled) {
			if cleanupErr := m.runtime.cleanup(copy); cleanupErr != nil {
				err = errors.Join(err, cleanupErr)
			}
		}
		m.mu.Lock()
		current := m.sites[id]
		if err == nil {
			status, message := "running", "Ready"
			if m.stopping[id] {
				status, message = "stopping", "Stopping environment"
			}
			copy.Status, copy.Message = status, message
			*current = copy
			if saveErr := saveSite(m.root, *current); saveErr != nil {
				current.Status, current.Message = "error", saveErr.Error()
			}
		} else if !m.stopping[id] {
			current.Status, current.Message = "error", redact(err.Error(), copy)
		}
		delete(m.tasks, id)
		close(t.done)
		m.mu.Unlock()
	}()
	return nil
}

func redact(message string, s Site) string {
	for _, secret := range []string{s.Password, s.AdminPassword} {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "[redacted]")
		}
	}
	return message
}

func (m *Manager) Start(id string) error {
	return m.launch(id, func(ctx context.Context, s *Site) error {
		if err := m.runtime.Check(ctx); err != nil {
			return err
		}
		if !s.Prepared {
			m.progress(id, "Importing project files")
			if err := m.prepare(ctx, s); err != nil {
				return err
			}
			// Persist completed imports so a cancelled download can resume safely.
			m.mu.Lock()
			m.sites[id].Prepared, m.sites[id].WorkDirs, m.sites[id].Dump = s.Prepared, s.WorkDirs, s.Dump
			m.sites[id].TablePrefix = s.TablePrefix
			err := saveSite(m.root, *m.sites[id])
			m.mu.Unlock()
			if err != nil {
				return err
			}
		}
		m.progress(id, "Downloading dependencies and starting PHP and database")
		if err := m.runtime.up(ctx, *s); err != nil {
			return err
		}
		m.progress(id, "Setting up WordPress and project dependencies")
		return m.runtime.provision(ctx, s, false)
	})
}

func (m *Manager) Stop(id string) error {
	m.mu.Lock()
	if m.sites[id] == nil {
		m.mu.Unlock()
		return fmt.Errorf("installation not found")
	}
	if m.stopping[id] {
		done := m.stopDone[id]
		m.mu.Unlock()
		<-done
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.sites[id].Status != "stopped" {
			return fmt.Errorf("%s", m.sites[id].Message)
		}
		return nil
	}
	m.stopping[id] = true
	m.stopDone[id] = make(chan struct{})
	m.sites[id].Status, m.sites[id].Message = "stopping", "Cancelling tasks and stopping all project processes"
	t := m.tasks[id]
	if t != nil {
		t.cancel()
	}
	m.mu.Unlock()
	if t != nil {
		<-t.done
	}
	m.mu.Lock()
	s := *m.sites[id]
	m.mu.Unlock()
	err := m.runtime.cleanup(s)
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.stopping, id)
	close(m.stopDone[id])
	delete(m.stopDone, id)
	if err != nil {
		m.sites[id].Status, m.sites[id].Message = "error", redact(err.Error(), s)
		return err
	}
	m.sites[id].Status, m.sites[id].Message = "stopped", "Stopped"
	return saveSite(m.root, *m.sites[id])
}

func (m *Manager) StopAll() error {
	m.mu.Lock()
	if m.allStopping {
		m.mu.Unlock()
		return fmt.Errorf("shutdown is already in progress")
	}
	m.allStopping = true
	ids := make([]string, 0, len(m.sites))
	for id := range m.sites {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	var wg sync.WaitGroup
	var errMu sync.Mutex
	var result error
	for _, id := range ids {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			if err := m.Stop(id); err != nil {
				errMu.Lock()
				result = errors.Join(result, err)
				errMu.Unlock()
			}
		}(id)
	}
	wg.Wait()
	m.mu.Lock()
	m.allStopping = false
	m.mu.Unlock()
	return result
}

func (m *Manager) Shutdown() error {
	m.mu.Lock()
	m.closing = true
	m.mu.Unlock()
	err := m.StopAll()
	if err != nil {
		m.mu.Lock()
		m.closing = false
		m.mu.Unlock()
	}
	return err
}

// Recover containers owned by previously saved installations before enabling UI actions.
func (m *Manager) Recover() error {
	if len(m.List()) == 0 {
		return nil
	}
	return m.StopAll()
}

func (m *Manager) prepare(ctx context.Context, s *Site) error {
	source := filepath.Join(m.runtime.dir(*s), "source")
	if err := os.RemoveAll(source); err != nil {
		return err
	}
	if err := os.RemoveAll(m.runtime.web(*s)); err != nil {
		return err
	}
	req := CreateRequest{SourceType: s.SourceType, Source: s.Source}
	if err := importSource(ctx, m.runtime.exec, req, source); err != nil {
		return err
	}
	web := m.runtime.web(*s)
	if s.SourceType == "fresh" {
		if err := os.MkdirAll(web, 0755); err != nil {
			return err
		}
		s.WorkDirs = []string{"."}
	} else {
		l, err := detectLayout(source)
		if err != nil {
			return err
		}
		dest := web
		if l.kind != "site" {
			kind := "plugins"
			if l.kind == "theme" {
				kind = "themes"
			}
			// A folder import keeps the original directory name; ZIP wrapper names remain useful slugs.
			slug := l.slug
			if l.root == source && s.SourceType == "folder" {
				slug = filepath.Base(filepath.Clean(s.Source))
			}
			if l.root == source && s.SourceType == "github" {
				slug = strings.TrimSuffix(filepath.Base(s.Source), ".git")
			}
			dest = filepath.Join(web, "wp-content", kind, slug)
		}
		if err := copyTree(ctx, l.root, dest); err != nil {
			return err
		}
		rel, _ := filepath.Rel(web, dest)
		s.WorkDirs = []string{filepath.ToSlash(rel)}
		var dumps []string
		dumpDirs := []string{source}
		if l.root != source {
			dumpDirs = append(dumpDirs, l.root)
		}
		for _, dir := range dumpDirs {
			entries, err := os.ReadDir(dir)
			if err != nil {
				return err
			}
			for _, entry := range entries {
				if !entry.IsDir() && (strings.HasSuffix(entry.Name(), ".sql") || strings.HasSuffix(entry.Name(), ".sql.gz")) {
					path := filepath.Join(dir, entry.Name())
					if !contains(dumps, path) {
						dumps = append(dumps, path)
					}
					if dir == l.root {
						if err := os.Remove(filepath.Join(dest, entry.Name())); err != nil {
							return err
						}
					}
				}
			}
		}
		if len(dumps) > 1 {
			return fmt.Errorf("include only one SQL database dump in the import root")
		}
		if len(dumps) == 1 {
			s.Dump = dumps[0]
		}
		prefix, err := importPrefix(ctx, filepath.Join(l.root, "wp-config.php"), s.Dump)
		if err != nil {
			return err
		}
		s.TablePrefix = prefix
		if l.kind == "site" {
			// Remove imported server credentials from the public document root; the original remains in source.
			_ = os.Remove(filepath.Join(web, "wp-config.php"))
		}
	}
	// Include dependency manifests in nested themes/plugins, without traversing installed packages.
	err := filepath.WalkDir(web, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() && contains([]string{"vendor", "node_modules", ".git"}, d.Name()) {
			return filepath.SkipDir
		}
		if d.IsDir() {
			return nil
		}
		if d.Name() == "composer.json" || d.Name() == "package.json" {
			rel, _ := filepath.Rel(web, filepath.Dir(path))
			rel = filepath.ToSlash(rel)
			if !contains(s.WorkDirs, rel) {
				s.WorkDirs = append(s.WorkDirs, rel)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if s.TablePrefix == "" {
		s.TablePrefix = "wp_"
	}
	s.Prepared = true
	return nil
}

func (m *Manager) ChangeVersions(id string, versions Versions) error {
	if err := validateVersions(versions); err != nil {
		return err
	}
	return m.launch(id, func(ctx context.Context, s *Site) (result error) {
		if !s.Initialized {
			return fmt.Errorf("start the installation successfully before changing versions")
		}
		old := *s
		m.progress(id, "Saving the existing database before changing versions")
		if err := m.runtime.up(ctx, old); err != nil {
			return err
		}
		dump := filepath.Join(m.runtime.dir(old), "migration-"+token()+".sql")
		if err := m.runtime.exportDB(ctx, old, dump); err != nil {
			return err
		}
		defer os.Remove(dump)
		if err := m.runtime.cleanup(old); err != nil {
			return err
		}
		next := old
		next.Revision++
		next.Versions = versions
		next.Dump = dump
		defer func() {
			if result == nil {
				return
			}
			cleanupErr := m.runtime.cleanup(next)
			writeErr := m.runtime.write(old)
			// Cancellation leaves the previous environment stopped and available for the next Start.
			*s = old
			result = errors.Join(result, cleanupErr, writeErr)
		}()
		m.progress(id, "Preparing the selected versions; original files and database are preserved")
		if err := os.RemoveAll(m.runtime.web(next)); err != nil {
			return err
		}
		if err := copyTree(ctx, m.runtime.web(old), m.runtime.web(next)); err != nil {
			return err
		}
		if err := m.runtime.up(ctx, next); err != nil {
			return err
		}
		if err := m.runtime.provision(ctx, &next, true); err != nil {
			return fmt.Errorf("version change failed; previous installation is preserved: %w", err)
		}
		next.Dump = ""
		// Commit configuration only after WordPress is readable on the new runtime.
		if err := saveSite(m.root, next); err != nil {
			return err
		}
		*s = next
		return nil
	})
}

package sandbox

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeExecutor struct {
	mu            sync.Mutex
	commands      []string
	alive         map[string]bool
	builders      map[string]bool
	installed     map[string]bool
	blockUp       chan struct{}
	upStarted     chan struct{}
	failVersion   string
	failDown      bool
	failPS        bool
	failBuilderRM bool
	blockBuild    chan struct{}
	buildStarted  chan struct{}
}

func fake() *fakeExecutor {
	return &fakeExecutor{alive: map[string]bool{}, installed: map[string]bool{}, builders: map[string]bool{}}
}

func (f *fakeExecutor) Run(ctx context.Context, dir string, input io.Reader, output io.Writer, name string, args ...string) (string, error) {
	f.mu.Lock()
	command := strings.Join(append([]string{name}, args...), " ")
	f.commands = append(f.commands, command)
	id := ""
	for i, arg := range args {
		if arg == "--project-name" {
			id = args[i+1]
		}
	}
	if strings.HasPrefix(command, "docker buildx create ") {
		for i, arg := range args {
			if arg == "--name" {
				f.builders[args[i+1]] = true
			}
		}
		f.mu.Unlock()
		return "", nil
	}
	if strings.HasPrefix(command, "docker buildx rm ") {
		if f.failBuilderRM {
			f.mu.Unlock()
			return "", errors.New("builder metadata failed")
		}
		delete(f.builders, args[len(args)-1])
		f.mu.Unlock()
		return "", nil
	}
	if contains(args, "build") {
		block, started := f.blockBuild, f.buildStarted
		if started != nil {
			select {
			case <-started:
			default:
				close(started)
			}
		}
		f.mu.Unlock()
		if block != nil {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-block:
			}
		}
		return "", nil
	}
	if strings.HasPrefix(command, "docker ps ") {
		if f.failPS {
			f.mu.Unlock()
			return "", errors.New("daemon unavailable")
		}
		for _, arg := range args {
			if strings.HasPrefix(arg, "name=^/buildx_buildkit_") {
				owner := strings.TrimSuffix(strings.TrimPrefix(arg, "name=^/buildx_buildkit_"), "0$")
				alive := f.builders[owner]
				f.mu.Unlock()
				if alive {
					return "buildx_buildkit_" + owner + "0", nil
				}
				return "", nil
			}
			if strings.HasPrefix(arg, "label=io.wpsandbox.site=") {
				id = strings.TrimPrefix(arg, "label=io.wpsandbox.site=")
			}
		}
		alive := f.alive[id]
		f.mu.Unlock()
		if alive {
			return id + "-web", nil
		}
		return "", nil
	}
	if strings.HasPrefix(command, "docker rm --force ") {
		for _, arg := range args[2:] {
			if strings.HasPrefix(arg, "buildx_buildkit_") {
				delete(f.builders, strings.TrimSuffix(strings.TrimPrefix(arg, "buildx_buildkit_"), "0"))
			}
			delete(f.alive, strings.TrimSuffix(arg, "-web"))
		}
		f.mu.Unlock()
		return "", nil
	}
	if contains(args, "up") {
		f.alive[id] = true
		block, started := f.blockUp, f.upStarted
		if started != nil {
			select {
			case <-started:
			default:
				close(started)
			}
		}
		f.mu.Unlock()
		if block != nil {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-block:
			}
		}
		return "", nil
	}
	if contains(args, "down") {
		if f.failDown {
			f.mu.Unlock()
			return "", errors.New("compose teardown failed")
		}
		delete(f.alive, id)
		f.mu.Unlock()
		return "", nil
	}
	if strings.Contains(command, "core download") && f.failVersion != "" && contains(args, "--version="+f.failVersion) {
		f.mu.Unlock()
		return "", errors.New("requested version unavailable")
	}
	if strings.Contains(command, "core is-installed") {
		installed := f.installed[id]
		f.mu.Unlock()
		if !installed {
			return "", errors.New("not installed")
		}
		return "", nil
	}
	if strings.Contains(command, "core install ") {
		f.installed[id] = true
	}
	f.mu.Unlock()
	if output != nil {
		_, err := io.WriteString(output, "CREATE TABLE `wp_options` (id int);\n")
		return "", err
	}
	if input != nil {
		_, err := io.Copy(io.Discard, input)
		f.mu.Lock()
		f.installed[id] = true
		f.mu.Unlock()
		return "", err
	}
	if strings.Contains(command, "core version") {
		return "6.8.3", nil
	}
	if strings.Contains(command, "option get home") {
		return "http://localhost:8080", nil
	}
	return "", nil
}

func TestRootDatabaseDumpImportsOnceWithCustomPrefix(t *testing.T) {
	source := t.TempDir()
	_ = os.MkdirAll(filepath.Join(source, "wp-content"), 0755)
	_ = os.WriteFile(filepath.Join(source, "wp-config.php"), []byte("<?php $table_prefix='custom_';"), 0600)
	_ = os.WriteFile(filepath.Join(source, "database.sql"), []byte("CREATE TABLE `custom_options` (id int);\n"), 0600)
	f := fake()
	m, _ := New(t.TempDir(), f)
	req := request("Imported database")
	req.SourceType, req.Source = "folder", source
	id, err := m.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	site := waitSite(t, m, id)
	if site.Status != "running" || site.TablePrefix != "custom_" {
		t.Fatalf("import failed: %+v", site)
	}
	if exists(filepath.Join(m.runtime.web(site), "database.sql")) {
		t.Fatal("database dump was left in public document root")
	}
	if err := m.Stop(id); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	before := len(f.commands)
	f.mu.Unlock()
	if err := m.Start(id); err != nil {
		t.Fatal(err)
	}
	site = waitSite(t, m, id)
	if site.Status != "running" {
		t.Fatal(site.Message)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, command := range f.commands[before:] {
		if strings.Contains(command, "db mariadb -uroot") {
			t.Fatal("restart reimported the database")
		}
	}
}

func TestZIPWrapperPluginImport(t *testing.T) {
	archive := filepath.Join(t.TempDir(), "plugin.zip")
	file, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(file)
	entry, err := z.Create("plugin-main/demo.php")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = entry.Write([]byte("<?php /* Plugin Name: Fixture Plugin */"))
	_ = z.Close()
	_ = file.Close()
	f := fake()
	m, _ := New(t.TempDir(), f)
	req := request("ZIP plugin")
	req.SourceType, req.Source = "zip", archive
	id, err := m.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	site := waitSite(t, m, id)
	if site.Status != "running" {
		t.Fatal(site.Message)
	}
	if !exists(filepath.Join(m.runtime.web(site), "wp-content", "plugins", "plugin-main", "demo.php")) {
		t.Fatal("ZIP plugin was not placed correctly")
	}
}

func TestStopCancelsPHPBuildAndRemovesBuildWorker(t *testing.T) {
	f := fake()
	f.blockBuild, f.buildStarted = make(chan struct{}), make(chan struct{})
	f.failBuilderRM = true
	m, _ := New(t.TempDir(), f)
	id, err := m.Create(request("Build cancellation"))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-f.buildStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("build did not start")
	}
	if err := m.Stop(id); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.builders[id] || f.alive[id] {
		t.Fatal("project build worker survived shutdown")
	}
}

func TestDeclaredPHPExtensions(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "composer.json"), []byte(`{"require":{"ext-imagick":"*","ext-opcache":"*","ext-redis":"*"}}`), 0644)
	script, err := projectExtensions(dir, []string{"."}, "8.3")
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"docker-php-ext-install -j2 opcache", "pecl install imagick-3.8.0", "pecl install redis-6.0.2"} {
		if !strings.Contains(script, expected) {
			t.Fatalf("missing dependency: %s", expected)
		}
	}
}

func request(name string) CreateRequest {
	return CreateRequest{Name: name, SourceType: "fresh", Versions: Versions{"8.3", "6.8.3", "mariadb", "10.11"}, AdminUser: "admin", AdminPassword: "fixture-password", AdminEmail: "fixture@example.test"}
}

func waitSite(t *testing.T, m *Manager, id string) Site {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		m.mu.Lock()
		task := m.tasks[id]
		site := *m.sites[id]
		m.mu.Unlock()
		if task == nil {
			return site
		}
		select {
		case <-task.done:
		case <-deadline:
			t.Fatal("operation did not finish")
		}
	}
}

func createReady(t *testing.T, m *Manager, name string) Site {
	t.Helper()
	id, err := m.Create(request(name))
	if err != nil {
		t.Fatal(err)
	}
	site := waitSite(t, m, id)
	if site.Status != "running" {
		t.Fatalf("site failed: %s", site.Message)
	}
	return site
}

func TestIndependentInstallationsAndRestartWithoutReseeding(t *testing.T) {
	f := fake()
	m, err := New(t.TempDir(), f)
	if err != nil {
		t.Fatal(err)
	}
	one := createReady(t, m, "One")
	req := request("Two")
	req.Versions = Versions{"7.4", "6.8.3", "mysql", "5.7"}
	id, err := m.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	two := waitSite(t, m, id)
	if one.Port == two.Port || one.ID == two.ID {
		t.Fatal("installations share identifiers or ports")
	}
	if err := m.Stop(one.ID); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	otherRunning := f.alive[two.ID]
	before := len(f.commands)
	f.mu.Unlock()
	if !otherRunning {
		t.Fatal("stopping one installation stopped another")
	}
	if err := m.Start(one.ID); err != nil {
		t.Fatal(err)
	}
	restarted := waitSite(t, m, one.ID)
	if restarted.Status != "running" {
		t.Fatal(restarted.Message)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, command := range f.commands[before:] {
		if strings.Contains(command, "core install ") || strings.Contains(command, "core download") {
			t.Fatalf("restart reseeded installation: %s", command)
		}
	}
}

func TestStopCancelsSetupAndVerifiesContainers(t *testing.T) {
	f := fake()
	f.blockUp, f.upStarted = make(chan struct{}), make(chan struct{})
	m, _ := New(t.TempDir(), f)
	id, err := m.Create(request("Cancelled"))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-f.upStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("setup never reached runtime")
	}
	if err := m.Stop(id); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	site, pending := *m.sites[id], m.tasks[id]
	m.mu.Unlock()
	f.mu.Lock()
	alive := f.alive[id]
	f.mu.Unlock()
	if alive || pending != nil || site.Status != "stopped" {
		t.Fatalf("incomplete stop: %+v", site)
	}
	if !exists(m.runtime.web(site)) {
		t.Fatal("stop removed project files")
	}
}

func TestCleanupRemovesOrphansWithoutTrustingComposeExit(t *testing.T) {
	f := fake()
	f.failDown = true
	s := Site{ID: "wps-" + strings.Repeat("a", 32)}
	f.alive[s.ID], f.alive["unrelated"] = true, true
	r := Runtime{t.TempDir(), f}
	if err := r.cleanup(s); err != nil {
		t.Fatal(err)
	}
	if f.alive[s.ID] || !f.alive["unrelated"] {
		t.Fatal("cleanup ownership boundary failed")
	}
	f.failPS = true
	if err := r.cleanup(s); err == nil {
		t.Fatal("reported successful shutdown without verification")
	}
}

func TestShutdownFailureAllowsRetry(t *testing.T) {
	f := fake()
	m, _ := New(t.TempDir(), f)
	site := createReady(t, m, "Retry")
	f.mu.Lock()
	f.failPS = true
	f.mu.Unlock()
	if err := m.Shutdown(); err == nil {
		t.Fatal("expected verification failure")
	}
	m.mu.Lock()
	closing := m.closing
	m.mu.Unlock()
	if closing {
		t.Fatal("failed shutdown permanently locked the application")
	}
	f.mu.Lock()
	f.failPS = false
	f.mu.Unlock()
	if err := m.Stop(site.ID); err != nil {
		t.Fatal(err)
	}
}

func TestFailedVersionChangePreservesOriginal(t *testing.T) {
	f := fake()
	m, _ := New(t.TempDir(), f)
	old := createReady(t, m, "Preserved")
	original := filepath.Join(m.runtime.web(old), "custom.txt")
	if err := os.WriteFile(original, []byte("original project"), 0644); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.failVersion = "6.7.2"
	f.mu.Unlock()
	v := old.Versions
	v.WordPress, v.Database, v.DatabaseVersion = "6.7.2", "mysql", "8.0"
	if err := m.ChangeVersions(old.ID, v); err != nil {
		t.Fatal(err)
	}
	result := waitSite(t, m, old.ID)
	if result.Status != "error" || result.Versions != old.Versions || result.Revision != old.Revision {
		t.Fatalf("original config changed: %+v", result)
	}
	b, err := os.ReadFile(original)
	if err != nil || string(b) != "original project" {
		t.Fatal("original project was damaged")
	}
	loaded, err := New(m.root, f)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.List()[0].Versions != old.Versions {
		t.Fatal("failed migration changed saved versions")
	}
}

func TestVersionChangeMovesToSeparateDataStorage(t *testing.T) {
	f := fake()
	m, _ := New(t.TempDir(), f)
	old := createReady(t, m, "Change")
	v := old.Versions
	v.PHP, v.Database, v.DatabaseVersion = "8.4", "mysql", "8.4"
	if err := m.ChangeVersions(old.ID, v); err != nil {
		t.Fatal(err)
	}
	next := waitSite(t, m, old.ID)
	if next.Status != "running" || next.Revision != old.Revision+1 || next.Versions != v {
		t.Fatalf("migration failed: %+v", next)
	}
	if m.runtime.web(old) == m.runtime.web(next) {
		t.Fatal("migration overwrote original project")
	}
	b, err := os.ReadFile(filepath.Join(m.runtime.dir(next), "compose.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), next.ID+"-db-1") {
		t.Fatal("migration reused the original database storage")
	}
}

func TestRecoverStopsSavedInstallations(t *testing.T) {
	f := fake()
	m, _ := New(t.TempDir(), f)
	site := createReady(t, m, "Recovery")
	loaded, err := New(m.root, f)
	if err != nil {
		t.Fatal(err)
	}
	if err := loaded.Recover(); err != nil {
		t.Fatal(err)
	}
	if loaded.List()[0].Status != "stopped" || f.alive[site.ID] {
		t.Fatal("previous containers were not cleaned up")
	}
}

func TestZipImportRejectsTraversalAndSymlinks(t *testing.T) {
	for _, name := range []string{"../outside", "/absolute", `C:\outside`, `..\outside`, "link"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "project.zip")
			file, _ := os.Create(path)
			z := zip.NewWriter(file)
			header := &zip.FileHeader{Name: name}
			if name == "link" {
				header.SetMode(os.ModeSymlink | 0777)
			}
			w, err := z.CreateHeader(header)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = w.Write([]byte("payload"))
			_ = z.Close()
			_ = file.Close()
			if err := extractZip(context.Background(), path, t.TempDir()); err == nil {
				t.Fatal("unsafe ZIP was accepted")
			}
		})
	}
}

func TestImportThemeAndDependencyManifests(t *testing.T) {
	source := filepath.Join(t.TempDir(), "my-theme")
	_ = os.MkdirAll(source, 0755)
	_ = os.WriteFile(filepath.Join(source, "style.css"), []byte("/* Theme Name: Fixture */"), 0644)
	_ = os.WriteFile(filepath.Join(source, "package.json"), []byte(`{"engines":{"node":"^20"},"scripts":{"build":"fixture-build"}}`), 0644)
	_ = os.WriteFile(filepath.Join(source, "package-lock.json"), []byte(`{}`), 0644)
	_ = os.WriteFile(filepath.Join(source, "build.sh"), []byte("#!/bin/sh\nexit 0\n"), 0755)
	_ = os.MkdirAll(filepath.Join(source, "packages", "fixture"), 0755)
	_ = os.WriteFile(filepath.Join(source, "packages", "fixture", "composer.json"), []byte(`{"require":{}}`), 0644)
	f := fake()
	m, _ := New(t.TempDir(), f)
	req := request("Theme")
	req.SourceType, req.Source = "folder", source
	id, err := m.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	s := waitSite(t, m, id)
	if s.Status != "running" {
		t.Fatal(s.Message)
	}
	if !exists(filepath.Join(m.runtime.web(s), "wp-content", "themes", "my-theme", "style.css")) {
		t.Fatal("theme was not placed correctly")
	}
	if !exists(filepath.Join(source, "style.css")) {
		t.Fatal("original import was modified")
	}
	if info, err := os.Stat(filepath.Join(m.runtime.web(s), "wp-content", "themes", "my-theme", "build.sh")); err != nil || info.Mode().Perm()&0111 == 0 {
		t.Fatal("import lost script execution permissions")
	}
	b, _ := os.ReadFile(filepath.Join(m.runtime.dir(s), "compose.json"))
	var config map[string]any
	if err := json.Unmarshal(b, &config); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "node:20") {
		t.Fatal("declared Node version was not selected")
	}
	f.mu.Lock()
	commands := strings.Join(f.commands, "\n")
	f.mu.Unlock()
	if !strings.Contains(commands, "npm ci") || !strings.Contains(commands, "npm run build") || !strings.Contains(commands, "theme activate my-theme") {
		t.Fatal("theme dependencies or activation were skipped")
	}
}

func TestImportPrefix(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "wp-config.php")
	dump := filepath.Join(dir, "db.sql")
	_ = os.WriteFile(config, []byte("<?php $table_prefix = 'custom_';"), 0600)
	prefix, err := importPrefix(context.Background(), config, "")
	if err != nil || prefix != "custom_" {
		t.Fatalf("config prefix: %q %v", prefix, err)
	}
	_ = os.WriteFile(dump, []byte("CREATE TABLE `another_options` (id int);\n"), 0600)
	prefix, err = importPrefix(context.Background(), "missing", dump)
	if err != nil || prefix != "another_" {
		t.Fatalf("dump prefix: %q %v", prefix, err)
	}
}

func TestInvalidVersionsAndGitURLsNeverReachCommands(t *testing.T) {
	f := fake()
	m, _ := New(t.TempDir(), f)
	req := request("Invalid")
	req.Versions.PHP = "8.3; malicious"
	if _, err := m.Create(req); err == nil {
		t.Fatal("invalid version accepted")
	}
	for _, source := range []string{"https://evil.test/owner/repo", "https://github.com/owner/repo?token=secret", "https://token@github.com/owner/repo", "--upload-pack=anything"} {
		if err := importSource(context.Background(), f, CreateRequest{SourceType: "github", Source: source}, filepath.Join(t.TempDir(), "source")); err == nil {
			t.Fatal("invalid Git source accepted")
		}
	}
	if len(f.commands) != 0 {
		t.Fatal("invalid inputs reached a command")
	}
}

func TestCancelledCopy(t *testing.T) {
	source := t.TempDir()
	_ = os.WriteFile(filepath.Join(source, "fixture"), []byte("fixture"), 0644)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := copyTree(ctx, source, t.TempDir()); !errors.Is(err, context.Canceled) {
		t.Fatalf("copy ignored cancellation: %v", err)
	}
}

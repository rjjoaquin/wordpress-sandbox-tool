package sandbox

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Runtime struct {
	root string
	exec Executor
}

func (r Runtime) dir(s Site) string { return filepath.Join(r.root, s.ID) }
func (r Runtime) web(s Site) string {
	return filepath.Join(r.dir(s), fmt.Sprintf("site-%d", s.Revision))
}
func (r Runtime) compose(ctx context.Context, s Site, input io.Reader, output io.Writer, args ...string) (string, error) {
	all := []string{"compose", "--project-name", s.ID, "--file", filepath.Join(r.dir(s), "compose.json")}
	return r.exec.Run(ctx, r.dir(s), input, output, "docker", append(all, args...)...)
}
func (r Runtime) Check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := r.exec.Run(ctx, "", nil, nil, "docker", "compose", "version"); err != nil {
		return fmt.Errorf("run the initial setup to install Docker Compose: %w", err)
	}
	if _, err := r.exec.Run(ctx, "", nil, nil, "docker", "buildx", "version"); err != nil {
		return fmt.Errorf("run initial setup to install Docker Buildx: %w", err)
	}
	if _, err := r.exec.Run(ctx, "", nil, nil, "docker", "info", "--format", "{{.ServerVersion}}"); err != nil {
		return fmt.Errorf("Docker is not ready. Start Docker Desktop on Windows, or run setup again on Linux: %w", err)
	}
	return nil
}

func (r Runtime) write(s Site) error {
	uid, gid := os.Getuid(), os.Getgid()
	if uid <= 0 {
		uid = 1000
	}
	if gid <= 0 {
		gid = 1000
	}
	dockerfile := `ARG PHP_VERSION
FROM composer:2.2 AS composer
FROM php:${PHP_VERSION}-apache
RUN apt-get update && apt-get install -y --no-install-recommends curl git unzip libzip-dev libpng-dev libjpeg62-turbo-dev libfreetype6-dev libicu-dev libonig-dev libxml2-dev \
 && docker-php-ext-configure gd --with-freetype --with-jpeg \
 && docker-php-ext-install -j2 mysqli pdo_mysql gd intl zip exif mbstring bcmath soap sockets \
 && a2enmod rewrite && rm -rf /var/lib/apt/lists/*
COPY --from=composer /usr/bin/composer /usr/local/bin/composer
RUN curl -fSL https://github.com/wp-cli/wp-cli/releases/download/v2.12.0/wp-cli-2.12.0.phar -o /usr/local/bin/wp && chmod +x /usr/local/bin/wp
ARG HOST_UID=1000
ARG HOST_GID=1000
RUN groupmod -o -g "$HOST_GID" www-data && usermod -o -u "$HOST_UID" -g "$HOST_GID" www-data \
 && printf '<Directory /var/www/html>\nAllowOverride All\nRequire all granted\n</Directory>\n' > /etc/apache2/conf-enabled/sandbox.conf
ENV HOME=/tmp
WORKDIR /var/www/html
`
	extra, err := projectExtensions(r.web(s), s.WorkDirs, s.Versions.PHP)
	if err != nil {
		return err
	}
	dockerfile += extra
	if err := os.WriteFile(filepath.Join(r.dir(s), "Dockerfile"), []byte(dockerfile), 0600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(r.dir(s), ".dockerignore"), []byte("*\n!Dockerfile\n"), 0600); err != nil {
		return err
	}
	labels := map[string]string{"io.wpsandbox.site": s.ID}
	image := fmt.Sprintf("wpsandbox/%s:%x", s.ID, sha256.Sum256([]byte(dockerfile+s.Versions.PHP+strconv.Itoa(uid)+":"+strconv.Itoa(gid))))
	volume := map[string]any{"type": "bind", "source": r.web(s), "target": "/var/www/html"}
	admin := "mysqladmin"
	if s.Versions.Database == "mariadb" {
		admin = "mariadb-admin"
	}
	config := map[string]any{
		"services": map[string]any{
			"web": map[string]any{
				"image":  image,
				"build":  map[string]any{"context": r.dir(s), "args": map[string]string{"PHP_VERSION": s.Versions.PHP, "HOST_UID": strconv.Itoa(uid), "HOST_GID": strconv.Itoa(gid)}},
				"labels": labels, "init": true, "restart": "no",
				"ports": []string{fmt.Sprintf("127.0.0.1:%d:80", s.Port)}, "volumes": []any{volume},
				"depends_on":  map[string]any{"db": map[string]any{"condition": "service_healthy"}},
				"healthcheck": map[string]any{"test": []string{"CMD", "php", "-r", "exit(@fsockopen('127.0.0.1',80)?0:1);"}, "interval": "2s", "timeout": "5s", "retries": 30},
			},
			"db": map[string]any{
				"image": s.Versions.Database + ":" + s.Versions.DatabaseVersion, "labels": labels, "restart": "no",
				"environment": map[string]string{"MYSQL_ROOT_PASSWORD": s.Password, "MYSQL_DATABASE": "wordpress", "MYSQL_USER": "wordpress", "MYSQL_PASSWORD": s.Password},
				"volumes":     []string{"data:/var/lib/mysql"},
				"healthcheck": map[string]any{"test": []string{"CMD-SHELL", admin + ` ping -h127.0.0.1 -uroot -p"$$MYSQL_ROOT_PASSWORD" --silent`}, "interval": "2s", "timeout": "5s", "retries": 90, "start_period": "10s"},
			},
		},
		"volumes": map[string]any{"data": map[string]string{"name": fmt.Sprintf("%s-db-%d", s.ID, s.Revision)}},
	}
	services := config["services"].(map[string]any)
	for i, rel := range s.WorkDirs {
		dir := filepath.Join(r.web(s), filepath.FromSlash(rel))
		if !exists(filepath.Join(dir, "package.json")) {
			continue
		}
		services[fmt.Sprintf("node%d", i)] = map[string]any{
			"image": "node:" + nodeVersion(dir), "labels": labels, "init": true, "restart": "no", "profiles": []string{"tools"},
			"user": fmt.Sprintf("%d:%d", uid, gid), "environment": map[string]string{"HOME": "/tmp", "COREPACK_HOME": "/tmp/corepack"}, "volumes": []any{volume}, "working_dir": "/var/www/html",
		}
	}
	b, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(r.dir(s), "compose.json"), b, 0600)
}

func (r Runtime) up(ctx context.Context, s Site) error {
	if err := r.write(s); err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(r.dir(s), "compose.json"))
	if err != nil {
		return err
	}
	var config struct {
		Services map[string]struct {
			Image string `json:"image"`
		} `json:"services"`
	}
	if err := json.Unmarshal(b, &config); err != nil {
		return err
	}
	image := config.Services["web"].Image
	id, inspectErr := r.exec.Run(ctx, "", nil, nil, "docker", "image", "inspect", "--format", "{{.Id}}", image)
	if inspectErr != nil || id == "" {
		// A dedicated builder makes in-progress PHP builds part of this site's kill switch.
		if _, err = r.exec.Run(ctx, "", nil, nil, "docker", "buildx", "create", "--name", s.ID, "--driver", "docker-container", "--driver-opt", "default-load=true"); err != nil {
			return err
		}
		_, buildErr := r.compose(ctx, s, nil, nil, "build", "--builder", s.ID, "web")
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		cleanupErr := r.cleanupBuilder(cleanupCtx, s)
		cancel()
		if buildErr != nil {
			return buildErr
		}
		if cleanupErr != nil {
			return cleanupErr
		}
	}
	_, err = r.compose(ctx, s, nil, nil, "up", "--detach", "--no-build", "--wait", "--wait-timeout", "240", "db", "web")
	return err
}

func (r Runtime) wp(ctx context.Context, s Site, args ...string) (string, error) {
	base := []string{"exec", "-T", "--user", "www-data", "web", "wp", "--skip-plugins", "--skip-themes"}
	return r.compose(ctx, s, nil, nil, append(base, args...)...)
}

func (r Runtime) configure(ctx context.Context, s Site) error {
	prefix := s.TablePrefix
	if prefix == "" {
		prefix = "wp_"
	}
	_, err := r.wp(ctx, s, "config", "create", "--dbname=wordpress", "--dbuser=wordpress", "--dbpass="+s.Password, "--dbhost=db", "--dbprefix="+prefix, "--skip-check", "--force")
	return err
}

func (r Runtime) provision(ctx context.Context, s *Site, migration bool) error {
	if !s.Initialized || migration {
		args := []string{"core", "download", "--version=" + s.Versions.WordPress, "--force"}
		if migration {
			args = append(args, "--skip-content")
		}
		if _, err := r.wp(ctx, *s, args...); err != nil {
			return err
		}
		if err := r.configure(ctx, *s); err != nil {
			return err
		}
		if s.Dump != "" {
			if err := r.importDB(ctx, *s, s.Dump); err != nil {
				return err
			}
		}
		if _, err := r.wp(ctx, *s, "core", "is-installed"); err != nil {
			if s.Dump != "" {
				return fmt.Errorf("the database dump does not contain a readable WordPress installation: %w", err)
			}
			if _, err := r.wp(ctx, *s, "core", "install", "--url="+s.URL(), "--title="+s.Name, "--admin_user="+s.AdminUser, "--admin_password="+s.AdminPassword, "--admin_email="+s.AdminEmail, "--skip-email"); err != nil {
				return err
			}
		}
		if _, err := r.wp(ctx, *s, "core", "update-db"); err != nil {
			return err
		}
		if err := r.dependencies(ctx, *s); err != nil {
			return err
		}
		// One imported theme/plugin can be activated without changing a complete site's configuration.
		if !migration && len(s.WorkDirs) == 1 {
			parts := strings.Split(filepath.ToSlash(s.WorkDirs[0]), "/")
			if len(parts) == 3 && parts[0] == "wp-content" {
				kind := "plugin"
				if parts[1] == "themes" {
					kind = "theme"
				}
				if _, err := r.wp(ctx, *s, kind, "activate", parts[2]); err != nil {
					return err
				}
			}
		}
	}
	oldURL, err := r.wp(ctx, *s, "option", "get", "home")
	if err != nil {
		return err
	}
	if oldURL != s.URL() && strings.HasPrefix(oldURL, "http") {
		if _, err := r.wp(ctx, *s, "search-replace", oldURL, s.URL(), "--all-tables-with-prefix", "--skip-columns=guid", "--skip-plugins", "--skip-themes"); err != nil {
			return err
		}
	}
	actual, err := r.wp(ctx, *s, "core", "version")
	if err != nil {
		return err
	}
	if !versionPattern.MatchString(actual) {
		return fmt.Errorf("could not determine installed WordPress version")
	}
	s.Versions.WordPress, s.Initialized = actual, true
	return nil
}

func (r Runtime) dependencies(ctx context.Context, s Site) error {
	for i, rel := range s.WorkDirs {
		dir := filepath.Join(r.web(s), filepath.FromSlash(rel))
		work := "/var/www/html"
		if rel != "." {
			work += "/" + filepath.ToSlash(rel)
		}
		if exists(filepath.Join(dir, "composer.json")) {
			if _, err := r.compose(ctx, s, nil, nil, "exec", "-T", "--user", "www-data", "--workdir", work, "web", "composer", "install", "--no-interaction", "--prefer-dist"); err != nil {
				return err
			}
		}
		if exists(filepath.Join(dir, "package.json")) {
			args := []string{"run", "--rm", "--no-deps", "-T", "--workdir", work, fmt.Sprintf("node%d", i)}
			if exists(filepath.Join(dir, "pnpm-lock.yaml")) {
				args = append(args, "corepack", "pnpm", "install", "--frozen-lockfile")
			} else if exists(filepath.Join(dir, "yarn.lock")) {
				args = append(args, "corepack", "yarn", "install", "--frozen-lockfile")
			} else if exists(filepath.Join(dir, "package-lock.json")) {
				args = append(args, "npm", "ci")
			} else {
				args = append(args, "npm", "install")
			}
			if _, err := r.compose(ctx, s, nil, nil, args...); err != nil {
				return err
			}
			var pkg struct {
				Scripts map[string]string `json:"scripts"`
			}
			manifest, err := os.ReadFile(filepath.Join(dir, "package.json"))
			if err != nil {
				return err
			}
			if err := json.Unmarshal(manifest, &pkg); err != nil {
				return err
			}
			if pkg.Scripts["build"] != "" {
				build := []string{"run", "--rm", "--no-deps", "-T", "--workdir", work, fmt.Sprintf("node%d", i)}
				if exists(filepath.Join(dir, "pnpm-lock.yaml")) {
					build = append(build, "corepack", "pnpm", "run", "build")
				} else if exists(filepath.Join(dir, "yarn.lock")) {
					build = append(build, "corepack", "yarn", "run", "build")
				} else {
					build = append(build, "npm", "run", "build")
				}
				if _, err := r.compose(ctx, s, nil, nil, build...); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (r Runtime) exportDB(ctx context.Context, s Site, path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	cmd := "mysqldump"
	args := []string{"--single-transaction", "--skip-lock-tables", "--no-tablespaces", "-uroot", "wordpress"}
	if s.Versions.Database == "mariadb" {
		cmd = "mariadb-dump"
	} else {
		args = append([]string{"--set-gtid-purged=OFF"}, args...)
	}
	base := []string{"exec", "-T", "--env", "MYSQL_PWD=" + s.Password, "db", cmd}
	_, err = r.compose(ctx, s, nil, f, append(base, args...)...)
	closeErr := f.Close()
	if err != nil {
		os.Remove(path)
		return err
	}
	return closeErr
}

func (r Runtime) importDB(ctx context.Context, s Site, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var input io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return err
		}
		defer gz.Close()
		input = gz
	}
	buffered := bufio.NewReader(input)
	// New MariaDB dumps include a client-only sandbox directive that MySQL cannot read.
	if first, _ := buffered.Peek(128); strings.HasPrefix(string(first), "/*M!") && strings.Contains(string(first), "enable the sandbox mode") {
		if _, err := buffered.ReadString('\n'); err != nil && err != io.EOF {
			return err
		}
	}
	input = buffered
	cmd := "mysql"
	if s.Versions.Database == "mariadb" {
		cmd = "mariadb"
	}
	_, err = r.compose(ctx, s, input, nil, "exec", "-T", "--env", "MYSQL_PWD="+s.Password, "db", cmd, "-uroot", "wordpress")
	return err
}

// Query the ownership label independently of the current Compose file. This also
// catches one-off dependency jobs and containers from an interrupted version change.
func (r Runtime) cleanup(s Site) error {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	_, downErr := r.compose(ctx, s, nil, nil, "down", "--remove-orphans", "--timeout", "8")
	if err := r.cleanupBuilder(ctx, s); err != nil {
		return err
	}
	ids, err := r.exec.Run(ctx, "", nil, nil, "docker", "ps", "-aq", "--filter", "label=io.wpsandbox.site="+s.ID)
	if err != nil {
		return fmt.Errorf("could not verify shutdown: %w", err)
	}
	if fields := strings.Fields(ids); len(fields) > 0 {
		if _, err = r.exec.Run(ctx, "", nil, nil, "docker", append([]string{"rm", "--force"}, fields...)...); err != nil {
			return fmt.Errorf("could not remove remaining project containers: %w", err)
		}
	}
	ids, err = r.exec.Run(ctx, "", nil, nil, "docker", "ps", "-aq", "--filter", "label=io.wpsandbox.site="+s.ID)
	if err != nil {
		return fmt.Errorf("could not verify shutdown: %w", err)
	}
	if strings.TrimSpace(ids) != "" {
		return fmt.Errorf("project containers remain; shutdown is incomplete")
	}
	// A failed Compose invocation is harmless only after the independent query
	// confirms every project container was removed.
	_ = downErr
	return nil
}

func (r Runtime) cleanupBuilder(ctx context.Context, s Site) error {
	_, _ = r.exec.Run(ctx, "", nil, nil, "docker", "buildx", "rm", "--force", s.ID)
	filter := "name=^/buildx_buildkit_" + s.ID + "0$"
	ids, err := r.exec.Run(ctx, "", nil, nil, "docker", "ps", "-aq", "--filter", filter)
	if err != nil {
		return fmt.Errorf("could not verify PHP build shutdown: %w", err)
	}
	if fields := strings.Fields(ids); len(fields) > 0 {
		if _, err := r.exec.Run(ctx, "", nil, nil, "docker", append([]string{"rm", "--force"}, fields...)...); err != nil {
			return err
		}
	}
	ids, err = r.exec.Run(ctx, "", nil, nil, "docker", "ps", "-aq", "--filter", filter)
	if err != nil {
		return err
	}
	if strings.TrimSpace(ids) != "" {
		return fmt.Errorf("PHP build processes remain")
	}
	return nil
}

var nodeNumber = regexp.MustCompile(`^v?([0-9]+(?:\.[0-9]+(?:\.[0-9]+)?)?)$`)
var engineNumber = regexp.MustCompile(`[0-9]+`)

func nodeVersion(dir string) string {
	for _, file := range []string{".nvmrc", ".node-version"} {
		if b, err := os.ReadFile(filepath.Join(dir, file)); err == nil {
			if match := nodeNumber.FindStringSubmatch(strings.TrimSpace(string(b))); len(match) == 2 {
				return match[1]
			}
		}
	}
	var pkg struct {
		Engines struct {
			Node string `json:"node"`
		} `json:"engines"`
	}
	if b, err := os.ReadFile(filepath.Join(dir, "package.json")); err == nil && json.Unmarshal(b, &pkg) == nil {
		if version := engineNumber.FindString(pkg.Engines.Node); version != "" {
			if strings.HasPrefix(strings.TrimSpace(pkg.Engines.Node), ">=") && !strings.Contains(pkg.Engines.Node, "<") {
				if major, _ := strconv.Atoi(version); major < 22 {
					return "22"
				}
			}
			return version
		}
	}
	return "22"
}

func projectExtensions(web string, dirs []string, php string) (string, error) {
	builtIn := strings.Fields("bcmath ctype curl date dom exif fileinfo filter gd hash iconv intl json libxml mbstring mysqli mysqlnd openssl pcre pdo pdo_mysql phar posix random readline reflection session simplexml soap sockets sodium spl standard tokenizer xml xmlreader xmlwriter zip zlib")
	var extra []string
	var pecl []string
	for _, rel := range dirs {
		b, err := os.ReadFile(filepath.Join(web, filepath.FromSlash(rel), "composer.json"))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		var pkg struct {
			Require map[string]string `json:"require"`
			Dev     map[string]string `json:"require-dev"`
		}
		if err := json.Unmarshal(b, &pkg); err != nil {
			return "", fmt.Errorf("invalid composer.json: %w", err)
		}
		for name := range pkg.Dev {
			if _, ok := pkg.Require[name]; !ok {
				if pkg.Require == nil {
					pkg.Require = map[string]string{}
				}
				pkg.Require[name] = pkg.Dev[name]
			}
		}
		for name := range pkg.Require {
			if !strings.HasPrefix(name, "ext-") {
				continue
			}
			ext := strings.ReplaceAll(strings.TrimPrefix(name, "ext-"), "-", "_")
			if contains(builtIn, ext) || contains(extra, ext) {
				continue
			}
			switch ext {
			case "calendar", "ftp", "gettext", "opcache", "pcntl", "shmop", "sysvmsg", "sysvsem", "sysvshm":
				extra = append(extra, ext)
			case "imagick":
				if !contains(pecl, "imagick-3.8.0") {
					pecl = append(pecl, "imagick-3.8.0")
				}
			case "redis":
				if !contains(pecl, "redis-6.0.2") {
					pecl = append(pecl, "redis-6.0.2")
				}
			case "xdebug":
				version := "3.4.2"
				if php == "7.4" || php == "8.0" {
					version = "3.1.6"
				}
				if !contains(pecl, "xdebug-"+version) {
					pecl = append(pecl, "xdebug-"+version)
				}
			default:
				return "", fmt.Errorf("project declares PHP extension %s, which this runtime does not support", ext)
			}
		}
	}
	sort.Strings(extra)
	sort.Strings(pecl)
	var script string
	if len(extra) > 0 {
		script += "RUN docker-php-ext-install -j2 " + strings.Join(extra, " ") + "\n"
	}
	if len(pecl) > 0 {
		script += "RUN apt-get update && apt-get install -y --no-install-recommends libmagickwand-dev && rm -rf /var/lib/apt/lists/*\n"
		for _, extension := range pecl {
			name := strings.Split(extension, "-")[0]
			script += "RUN pecl install " + extension + " && docker-php-ext-enable " + name + "\n"
		}
	}
	return script, nil
}

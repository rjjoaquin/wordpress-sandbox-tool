package sandbox

import (
	"archive/zip"
	"bufio"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const maxImportBytes int64 = 2 << 30

var repoPath = regexp.MustCompile(`^/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/?$`)

func importSource(ctx context.Context, runner Executor, req CreateRequest, dst string) error {
	if err := os.MkdirAll(dst, 0700); err != nil {
		return err
	}
	switch req.SourceType {
	case "fresh":
		return nil
	case "github":
		u, err := url.Parse(req.Source)
		if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !repoPath.MatchString(u.Path) {
			return fmt.Errorf("use a GitHub repository URL: https://github.com/owner/repository")
		}
		_, err = runner.Run(ctx, "", nil, nil, "git", "clone", "--depth", "1", "--", req.Source, dst)
		return err
	case "zip":
		return extractZip(ctx, req.Source, dst)
	case "folder":
		source, err := filepath.Abs(req.Source)
		if err != nil {
			return err
		}
		dest, err := filepath.Abs(dst)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, dest)
		if err != nil {
			return err
		}
		if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))) {
			return fmt.Errorf("the source folder cannot contain the application's installation folder")
		}
		return copyTree(ctx, source, dst)
	}
	return fmt.Errorf("unknown source type")
}

func extractZip(ctx context.Context, source, dst string) error {
	z, err := zip.OpenReader(source)
	if err != nil {
		return err
	}
	defer z.Close()
	var total int64
	if len(z.File) > 100000 {
		return fmt.Errorf("ZIP contains too many files")
	}
	for _, f := range z.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := strings.ReplaceAll(f.Name, "\\", "/")
		if strings.Contains(name, ":") || strings.HasPrefix(name, "/") || !fs.ValidPath(strings.TrimSuffix(name, "/")) {
			return fmt.Errorf("unsafe ZIP path: %s", f.Name)
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("ZIP symlinks are not supported")
		}
		target := filepath.Join(dst, filepath.FromSlash(name))
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0755); err != nil {
				return err
			}
			continue
		}
		if f.UncompressedSize64 > uint64(maxImportBytes-total) {
			return fmt.Errorf("import exceeds 2 GiB")
		}
		total += int64(f.UncompressedSize64)
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return err
		}
		in, err := f.Open()
		if err != nil {
			return err
		}
		err = copyFile(ctx, in, target, maxImportBytes)
		in.Close()
		if err != nil {
			return err
		}
		if f.Mode().Perm()&0111 != 0 {
			if err := os.Chmod(target, 0755); err != nil {
				return err
			}
		}
	}
	return nil
}

type cancelReader struct {
	ctx context.Context
	io.Reader
}

func (r cancelReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func copyFile(ctx context.Context, in io.Reader, dst string, limit int64) error {
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(cancelReader{ctx, in}, limit+1))
	closeErr := out.Close()
	if err != nil {
		return err
	}
	if n > limit {
		return fmt.Errorf("import exceeds 2 GiB")
	}
	return closeErr
}

func copyTree(ctx context.Context, src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("select a folder")
	}
	var total int64
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if d.IsDir() && contains([]string{".git", "node_modules"}, d.Name()) {
			return filepath.SkipDir
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("import symlinks are not supported: %s", rel)
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported file: %s", rel)
		}
		total += info.Size()
		if total > maxImportBytes {
			return fmt.Errorf("import exceeds 2 GiB")
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		if err := copyFile(ctx, in, target, maxImportBytes); err != nil {
			return err
		}
		if info.Mode().Perm()&0111 != 0 {
			return os.Chmod(target, 0755)
		}
		return nil
	})
}

type layout struct{ root, kind, slug string }

func detectLayout(src string) (layout, error) {
	var matches []layout
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(src, path)
		if rel != "." && strings.Count(filepath.ToSlash(rel), "/") > 2 {
			return filepath.SkipDir
		}
		if contains([]string{".git", "vendor", "node_modules", "wp-content", "wp-includes", "wp-admin"}, d.Name()) {
			return filepath.SkipDir
		}
		kind := ""
		if exists(filepath.Join(path, "wp-includes", "version.php")) || exists(filepath.Join(path, "wp-content")) {
			kind = "site"
		}
		if kind == "" {
			style, _ := os.ReadFile(filepath.Join(path, "style.css"))
			if strings.Contains(strings.ToLower(string(style)), "theme name:") {
				kind = "theme"
			}
		}
		if kind == "" {
			files, _ := filepath.Glob(filepath.Join(path, "*.php"))
			for _, file := range files {
				f, err := os.Open(file)
				if err != nil {
					continue
				}
				b, _ := io.ReadAll(io.LimitReader(f, 8192))
				f.Close()
				if strings.Contains(strings.ToLower(string(b)), "plugin name:") {
					kind = "plugin"
					break
				}
			}
		}
		if kind != "" {
			matches = append(matches, layout{path, kind, filepath.Base(path)})
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil {
		return layout{}, err
	}
	if len(matches) != 1 {
		return layout{}, fmt.Errorf("source must contain one WordPress site, theme, or plugin (found %d)", len(matches))
	}
	return matches[0], nil
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

var configPrefix = regexp.MustCompile(`\$table_prefix\s*=\s*['"]([A-Za-z0-9_]+)['"]`)
var sqlPrefix = regexp.MustCompile("(?i)CREATE TABLE(?: IF NOT EXISTS)? [`\"]?([A-Za-z0-9_]+)options[`\"]?[ (]")

func importPrefix(ctx context.Context, config, dump string) (string, error) {
	if b, err := os.ReadFile(config); err == nil {
		if match := configPrefix.FindSubmatch(b); len(match) == 2 {
			return string(match[1]), nil
		}
	}
	if dump == "" {
		return "wp_", nil
	}
	f, err := os.Open(dump)
	if err != nil {
		return "", err
	}
	defer f.Close()
	var input io.Reader = f
	if strings.HasSuffix(dump, ".gz") {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return "", err
		}
		defer gz.Close()
		input = gz
	}
	scanner := bufio.NewScanner(cancelReader{ctx, input})
	scanner.Buffer(make([]byte, 4096), 8<<20)
	for scanner.Scan() {
		if match := sqlPrefix.FindStringSubmatch(scanner.Text()); len(match) == 2 {
			return match[1], nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("read database table prefix: %w", err)
	}
	return "wp_", nil
}

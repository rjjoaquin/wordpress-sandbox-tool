package sandbox

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type Versions struct {
	PHP             string `json:"php"`
	WordPress       string `json:"wordpress"`
	Database        string `json:"database"`
	DatabaseVersion string `json:"databaseVersion"`
}

type Site struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Versions      Versions `json:"versions"`
	Port          int      `json:"port"`
	Revision      int      `json:"revision"`
	Initialized   bool     `json:"initialized"`
	Prepared      bool     `json:"prepared"`
	SourceType    string   `json:"sourceType"`
	Source        string   `json:"source"`
	Password      string   `json:"password"`
	AdminUser     string   `json:"adminUser"`
	AdminPassword string   `json:"adminPassword"`
	AdminEmail    string   `json:"adminEmail"`
	WorkDirs      []string `json:"workDirs"`
	Dump          string   `json:"dump,omitempty"`
	TablePrefix   string   `json:"tablePrefix"`
	Status        string   `json:"status"`
	Message       string   `json:"message"`
}

func (s Site) URL() string { return fmt.Sprintf("http://localhost:%d", s.Port) }

type CreateRequest struct {
	Name          string   `json:"name"`
	SourceType    string   `json:"sourceType"`
	Source        string   `json:"source"`
	Versions      Versions `json:"versions"`
	AdminUser     string   `json:"adminUser"`
	AdminPassword string   `json:"adminPassword"`
	AdminEmail    string   `json:"adminEmail"`
}

var phpVersions = []string{"8.4", "8.3", "8.2", "8.1", "8.0", "7.4"}
var databaseVersions = map[string][]string{"mysql": {"8.4", "8.0", "5.7"}, "mariadb": {"11.4", "10.11", "10.6"}}
var versionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+(\.[0-9]+)?$`)

func Catalog() map[string]any {
	return map[string]any{"php": phpVersions, "databases": databaseVersions, "defaults": Versions{"8.3", "latest", "mariadb", "10.11"}}
}

func validateVersions(v Versions) error {
	if !contains(phpVersions, v.PHP) {
		return fmt.Errorf("select a supported PHP version")
	}
	if v.WordPress != "latest" && !versionPattern.MatchString(v.WordPress) {
		return fmt.Errorf("enter a WordPress version such as 6.8.3, or latest")
	}
	if !contains(databaseVersions[v.Database], v.DatabaseVersion) {
		return fmt.Errorf("select a supported database and version")
	}
	return nil
}

func contains(a []string, s string) bool {
	for _, x := range a {
		if x == s {
			return true
		}
	}
	return false
}
func token() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func saveSite(root string, s Site) error {
	dir := filepath.Join(root, s.ID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".site-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, "site.json"))
}

func choosePort(sites map[string]*Site) (int, error) {
	for port := 8080; port < 65000; port++ {
		used := false
		for _, s := range sites {
			if s.Port == port {
				used = true
				break
			}
		}
		if used {
			continue
		}
		l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			continue
		}
		l.Close()
		return port, nil
	}
	return 0, fmt.Errorf("no available local port")
}

func validateRequest(r CreateRequest) error {
	if strings.TrimSpace(r.Name) == "" || len(r.Name) > 100 {
		return fmt.Errorf("enter an installation name (up to 100 characters)")
	}
	if err := validateVersions(r.Versions); err != nil {
		return err
	}
	if !contains([]string{"fresh", "github", "zip", "folder"}, r.SourceType) {
		return fmt.Errorf("select an import source")
	}
	if r.SourceType != "fresh" && strings.TrimSpace(r.Source) == "" {
		return fmt.Errorf("select a source to import")
	}
	if r.AdminUser == "" || strings.ContainsAny(r.AdminUser, "\r\n") || r.AdminPassword == "" || !strings.Contains(r.AdminEmail, "@") {
		return fmt.Errorf("enter the WordPress administrator username, password, and email")
	}
	return nil
}

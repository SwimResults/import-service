package importer

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckRemoteSource(t *testing.T) {
	for source, ok := range map[string]bool{
		"https://download.swimresults.de/IESC26/a.pdf": true,
		"http://results.example.org/list.dsv7":         true,
		"/IESC26/a.pdf":                                false,
		"assets/files/IESC26/a.pdf":                    false,
		"../config/live_meeting.json":                  false,
		"file:///etc/hostname":                         false,
		"/tmp/http":                                    false,
		"https://":                                     false,
		"":                                             false,
	} {
		if err := CheckRemoteSource(source); (err == nil) != ok {
			t.Errorf("%q: %v, want allowed=%v", source, err, ok)
		}
	}
}

func TestAllowPublicOnly(t *testing.T) {
	for address, ok := range map[string]bool{
		"93.184.216.34:443":     true,
		"[2606:4700::1111]:443": true,
		"127.0.0.1:80":          false,
		"[::1]:80":              false,
		"[::ffff:127.0.0.1]:80": false,
		"10.0.1.5:8080":         false,
		"172.18.0.4:8080":       false,
		"192.168.1.1:80":        false,
		"169.254.169.254:80":    false,
		"100.64.0.1:80":         false,
		"0.0.0.0:80":            false,
		"[fd00::1]:80":          false,
		"[fe80::1%eth0]:80":     false,
	} {
		if err := allowPublicOnly("tcp", address, nil); (err == nil) != ok {
			t.Errorf("%s: %v, want allowed=%v", address, err, ok)
		}
	}
}

func TestGetFileReader(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/list.dsv7" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, "from the web")
	}))
	defer server.Close()

	if _, err := getFileReader(server.URL + "/list.dsv7"); !errors.Is(err, ErrSourceNotAllowed) {
		t.Errorf("local server: %v, want ErrSourceNotAllowed", err)
	}

	t.Setenv("SR_IMPORT_ALLOW_PRIVATE_URLS", "true")
	r, err := getFileReader(server.URL + "/list.dsv7")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(r); string(b) != "from the web" {
		t.Errorf("got %q", b)
	}
	if _, err := getFileReader(server.URL + "/missing"); err == nil {
		t.Error("a missing file has to be an error, not an empty import")
	}

	// uploaded files are read from disk, also if their name contains "http"
	path := filepath.Join(t.TempDir(), "http-list.dsv7")
	if err := os.WriteFile(path, []byte("from disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err = getFileReader(path)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(r); string(b) != "from disk" {
		t.Errorf("got %q", b)
	}
}
